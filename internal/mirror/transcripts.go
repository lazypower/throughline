package mirror

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/lazypower/continuity/throughline"
)

// TranscriptsNeeded names the transcripts hostID should upload: those
// throughline lacks, and those hostID uploaded first whose size changed.
func (m *Mirror) TranscriptsNeeded(ctx context.Context, hostID string, manifest throughline.TranscriptManifest) ([]string, error) {
	rows, err := m.db.QueryContext(ctx, `SELECT session_id, owner, size FROM transcripts`)
	if err != nil {
		return nil, fmt.Errorf("transcript manifest: %w", err)
	}
	type held struct {
		owner string
		size  int64
	}
	stored := map[string]held{}
	for rows.Next() {
		var id string
		var h held
		if err := rows.Scan(&id, &h.owner, &h.size); err != nil {
			rows.Close()
			return nil, fmt.Errorf("transcript manifest: %w", err)
		}
		stored[id] = h
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("transcript manifest: %w", err)
	}

	need := []string{}
	for id, size := range manifest {
		h, ok := stored[id]
		if !ok || (h.owner == hostID && h.size != size) {
			need = append(need, id)
		}
	}
	sort.Strings(need)
	return need, nil
}

// PutTranscript stores body as sessionID's transcript. It succeeds only when
// the session is new or hostID uploaded it first; the caller bounds body.
func (m *Mirror) PutTranscript(ctx context.Context, hostID, sessionID string, body io.Reader) error {
	if !throughline.ValidSessionID(sessionID) {
		return fmt.Errorf("invalid session_id %q", sessionID)
	}
	if err := m.checkOwner(ctx, hostID, sessionID); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(m.transcriptsDir, ".upload-*")
	if err != nil {
		return fmt.Errorf("create upload file: %w", err)
	}
	defer os.Remove(tmp.Name())
	size, copyErr := io.Copy(tmp, body)
	closeErr := tmp.Close()
	if copyErr != nil {
		return fmt.Errorf("receive transcript: %w", copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("receive transcript: %w", closeErr)
	}

	m.transcriptCommit.Lock()
	defer m.transcriptCommit.Unlock()
	// Check again: another host may have claimed a new session while this
	// body was arriving.
	if err := m.checkOwner(ctx, hostID, sessionID); err != nil {
		return err
	}
	path := m.transcriptPath(sessionID)
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("store transcript: %w", err)
	}
	// Commit only for a host that still exists: forget runs in another
	// process and may land while this body was arriving.
	res, err := m.db.ExecContext(ctx, `
		INSERT INTO transcripts (session_id, owner, size, uploaded_at)
		SELECT ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM hosts WHERE host_id = ?)
		ON CONFLICT (session_id) DO UPDATE SET size = excluded.size, uploaded_at = excluded.uploaded_at`,
		sessionID, hostID, size, m.timestamp(), hostID)
	if err != nil {
		return fmt.Errorf("record transcript: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("record transcript: %w", err)
	} else if n == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove refused transcript: %w", err)
		}
		return ErrUnauthorized
	}
	return nil
}

func (m *Mirror) checkOwner(ctx context.Context, hostID, sessionID string) error {
	var owner string
	err := m.db.QueryRowContext(ctx, `SELECT owner FROM transcripts WHERE session_id = ?`, sessionID).Scan(&owner)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("check transcript owner: %w", err)
	case owner != hostID:
		return ErrNotOwner
	}
	return nil
}

// OpenTranscript opens sessionID's transcript for reading. The index decides
// what exists: a session with no row is not found even if a file is on disk,
// and a row whose file is gone is dropped, so its owner uploads it again.
func (m *Mirror) OpenTranscript(ctx context.Context, sessionID string) (*os.File, error) {
	if !throughline.ValidSessionID(sessionID) {
		return nil, fmt.Errorf("invalid session_id %q", sessionID)
	}
	var owner string
	err := m.db.QueryRowContext(ctx, `SELECT owner FROM transcripts WHERE session_id = ?`, sessionID).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: transcript %s", ErrNotFound, sessionID)
	}
	if err != nil {
		return nil, fmt.Errorf("find transcript: %w", err)
	}
	f, err := os.Open(m.transcriptPath(sessionID))
	if errors.Is(err, fs.ErrNotExist) {
		if _, err := m.db.ExecContext(ctx, `DELETE FROM transcripts WHERE session_id = ?`, sessionID); err != nil {
			return nil, fmt.Errorf("drop transcript row: %w", err)
		}
		return nil, fmt.Errorf("%w: transcript %s", ErrNotFound, sessionID)
	}
	return f, err
}

// SweepReport counts what Sweep removed.
type SweepReport struct {
	Files   int // files in the transcripts directory with no row
	Rows    int // rows whose file is missing
	Foreign int // rows and files owned by a host that is not registered
}

// ErrUnlink marks a Sweep error from a file that could not be removed. The
// sweep still did everything else; the stray file stays until the next one.
var ErrUnlink = errors.New("remove transcript file")

// Sweep makes the transcripts directory and the index agree: it removes files
// that have no row (crash orphans, stale upload temps), rows that have no
// file, and transcripts owned by hosts that are not registered. Only serve
// calls it, at start, before it listens. A file that cannot be removed does
// not stop the sweep: the report is complete and the error wraps ErrUnlink.
// Any other error means the sweep did not finish.
func (m *Mirror) Sweep(ctx context.Context) (SweepReport, error) {
	var rep SweepReport
	// Take the commit lock so an in-flight upload's renamed file is not seen
	// without its row.
	m.transcriptCommit.Lock()
	defer m.transcriptCommit.Unlock()

	entries, err := os.ReadDir(m.transcriptsDir)
	if err != nil {
		return rep, fmt.Errorf("sweep transcripts: %w", err)
	}
	onDisk := map[string]bool{} // file names, regular files only
	for _, e := range entries {
		if e.Type().IsRegular() {
			onDisk[e.Name()] = true
		}
	}

	owners := map[string]string{} // session_id -> owner
	rows, err := m.db.QueryContext(ctx, `SELECT session_id, owner FROM transcripts`)
	if err != nil {
		return rep, fmt.Errorf("sweep transcripts: %w", err)
	}
	for rows.Next() {
		var id, owner string
		if err := rows.Scan(&id, &owner); err != nil {
			rows.Close()
			return rep, fmt.Errorf("sweep transcripts: %w", err)
		}
		owners[id] = owner
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return rep, fmt.Errorf("sweep transcripts: %w", err)
	}

	hosts := map[string]bool{}
	rows, err = m.db.QueryContext(ctx, `SELECT host_id FROM hosts`)
	if err != nil {
		return rep, fmt.Errorf("sweep transcripts: %w", err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return rep, fmt.Errorf("sweep transcripts: %w", err)
		}
		hosts[id] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return rep, fmt.Errorf("sweep transcripts: %w", err)
	}

	var dropRows, unlink []string // session_ids; file names
	keep := map[string]bool{}
	for id, owner := range owners {
		name := id + ".jsonl"
		switch {
		case !hosts[owner]:
			rep.Foreign++
			dropRows = append(dropRows, id)
			if onDisk[name] {
				unlink = append(unlink, name)
			}
		case !onDisk[name]:
			rep.Rows++
			dropRows = append(dropRows, id)
		default:
			keep[name] = true
		}
	}
	foreign := map[string]bool{}
	for _, n := range unlink {
		foreign[n] = true
	}
	for name := range onDisk {
		if !keep[name] && !foreign[name] {
			rep.Files++
			unlink = append(unlink, name)
		}
	}

	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return SweepReport{}, fmt.Errorf("sweep transcripts: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // no-op after Commit
	for _, id := range dropRows {
		if _, err := tx.ExecContext(ctx, `DELETE FROM transcripts WHERE session_id = ?`, id); err != nil {
			return SweepReport{}, fmt.Errorf("sweep transcripts: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return SweepReport{}, fmt.Errorf("sweep transcripts: %w", err)
	}
	var unlinkErrs []error
	for _, name := range unlink {
		// name came from ReadDir, so it has no separators.
		if err := m.removeFile(filepath.Join(m.transcriptsDir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			unlinkErrs = append(unlinkErrs, fmt.Errorf("sweep transcripts: %w %s: %w", ErrUnlink, name, err))
		}
	}
	return rep, errors.Join(unlinkErrs...)
}

// transcriptPath must only see a session_id that passed ValidSessionID.
func (m *Mirror) transcriptPath(sessionID string) string {
	return filepath.Join(m.transcriptsDir, sessionID+".jsonl")
}
