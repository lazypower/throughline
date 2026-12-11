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
	if err := os.Rename(tmp.Name(), m.transcriptPath(sessionID)); err != nil {
		return fmt.Errorf("store transcript: %w", err)
	}
	_, err = m.db.ExecContext(ctx, `
		INSERT INTO transcripts (session_id, owner, size, uploaded_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (session_id) DO UPDATE SET size = excluded.size, uploaded_at = excluded.uploaded_at`,
		sessionID, hostID, size, m.timestamp())
	if err != nil {
		return fmt.Errorf("record transcript: %w", err)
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

// OpenTranscript opens sessionID's transcript for reading.
func (m *Mirror) OpenTranscript(sessionID string) (*os.File, error) {
	if !throughline.ValidSessionID(sessionID) {
		return nil, fmt.Errorf("invalid session_id %q", sessionID)
	}
	f, err := os.Open(m.transcriptPath(sessionID))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: transcript %s", ErrNotFound, sessionID)
	}
	return f, err
}

// transcriptPath must only see a session_id that passed ValidSessionID.
func (m *Mirror) transcriptPath(sessionID string) string {
	return filepath.Join(m.transcriptsDir, sessionID+".jsonl")
}
