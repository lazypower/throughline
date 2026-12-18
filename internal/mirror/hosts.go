package mirror

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"time"

	"github.com/lazypower/continuity/throughline"
	"github.com/lazypower/throughline/internal/datadir"
)

// Host is a registered host.
type Host struct {
	HostID   string
	Hostname string
	// Label is how other hosts address this one in URIs: the hostname for the
	// most recently seen host with that name, hostname~<first 8 of host_id>
	// for older ones.
	Label        string
	RegisteredAt time.Time
	LastSeen     time.Time
	Revoked      bool
	Memories     int
	Transcripts  int // transcripts this host uploaded first
}

// Register issues a new API token for hostID, replacing any earlier one, and
// records the hostname. A host that registers again keeps its mirror.
func (m *Mirror) Register(ctx context.Context, hostID, hostname string) (string, error) {
	token, err := datadir.NewToken("tlh_")
	if err != nil {
		return "", err
	}
	now := m.timestamp()
	_, err = m.db.ExecContext(ctx, `
		INSERT INTO hosts (host_id, hostname, token_hash, registered_at, last_seen)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (host_id) DO UPDATE SET
			hostname = excluded.hostname,
			token_hash = excluded.token_hash,
			last_seen = excluded.last_seen`,
		hostID, hostname, hashToken(token), now, now)
	if err != nil {
		return "", fmt.Errorf("register host: %w", err)
	}
	return token, nil
}

// Authenticate returns the host_id a host API token belongs to and records
// that the host was seen.
func (m *Mirror) Authenticate(ctx context.Context, token string) (string, error) {
	if token == "" {
		return "", ErrUnauthorized
	}
	want := hashToken(token)
	var hostID, stored string
	err := m.db.QueryRowContext(ctx,
		`SELECT host_id, token_hash FROM hosts WHERE token_hash = ?`, want).Scan(&hostID, &stored)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrUnauthorized
	}
	if err != nil {
		return "", fmt.Errorf("authenticate: %w", err)
	}
	if !TokensEqual(stored, want) {
		return "", ErrUnauthorized
	}
	if _, err := m.db.ExecContext(ctx,
		`UPDATE hosts SET last_seen = ? WHERE host_id = ?`, m.timestamp(), hostID); err != nil {
		return "", fmt.Errorf("record last seen: %w", err)
	}
	return hostID, nil
}

// TokensEqual compares two token strings in constant time. Every token
// comparison in throughline goes through it.
func TokensEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// hashToken is how host tokens are stored: SHA-256 in hex. Tokens are 32
// random bytes, so they need no slow hash.
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Hosts lists every registered host, most recently seen first.
func (m *Mirror) Hosts(ctx context.Context) ([]Host, error) {
	rows, err := m.db.QueryContext(ctx, `
		SELECT h.host_id, h.hostname, h.registered_at, h.last_seen, h.token_hash IS NULL,
			(SELECT COUNT(*) FROM memories WHERE memories.host_id = h.host_id),
			(SELECT COUNT(*) FROM transcripts WHERE transcripts.owner = h.host_id)
		FROM hosts h`)
	if err != nil {
		return nil, fmt.Errorf("list hosts: %w", err)
	}
	defer rows.Close()

	var hosts []Host
	for rows.Next() {
		var h Host
		var registered, seen string
		if err := rows.Scan(&h.HostID, &h.Hostname, &registered, &seen, &h.Revoked, &h.Memories, &h.Transcripts); err != nil {
			return nil, fmt.Errorf("scan host: %w", err)
		}
		h.RegisteredAt, h.LastSeen = parseTime(registered), parseTime(seen)
		hosts = append(hosts, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list hosts: %w", err)
	}
	assignLabels(hosts)
	return hosts, nil
}

// assignLabels sorts hosts most recently seen first and labels them: the
// first host with each hostname gets the bare name, later ones get the name
// plus the first 8 characters of their host_id.
func assignLabels(hosts []Host) {
	sort.SliceStable(hosts, func(i, j int) bool {
		if !hosts[i].LastSeen.Equal(hosts[j].LastSeen) {
			return hosts[i].LastSeen.After(hosts[j].LastSeen)
		}
		return hosts[i].HostID < hosts[j].HostID
	})
	taken := map[string]bool{}
	for i := range hosts {
		h := &hosts[i]
		if taken[h.Hostname] {
			h.Label = h.Hostname + "~" + h.HostID[:8]
		} else {
			h.Label = h.Hostname
			taken[h.Hostname] = true
		}
	}
}

// FindHost resolves a selector to one host: a host_id or a label. A bare
// hostname is the label of the most recently seen host with that name.
func (m *Mirror) FindHost(ctx context.Context, selector string) (Host, error) {
	hosts, err := m.Hosts(ctx)
	if err != nil {
		return Host{}, err
	}
	for _, h := range hosts {
		if h.HostID == selector || h.Label == selector {
			return h, nil
		}
	}
	return Host{}, fmt.Errorf("%w: %s", ErrNotFound, selector)
}

// Revoke invalidates a host's API token. Its mirror stays searchable.
func (m *Mirror) Revoke(ctx context.Context, selector string) (Host, error) {
	h, err := m.FindHost(ctx, selector)
	if err != nil {
		return Host{}, err
	}
	if _, err := m.db.ExecContext(ctx, `UPDATE hosts SET token_hash = NULL WHERE host_id = ?`, h.HostID); err != nil {
		return Host{}, fmt.Errorf("revoke host: %w", err)
	}
	h.Revoked = true
	return h, nil
}

// Forget deletes a host, its token, its mirror, and every transcript it
// uploaded. Rows go first, in one transaction; files are unlinked after it
// commits. A file that cannot be unlinked is reported, and the next serve
// start sweeps it.
func (m *Mirror) Forget(ctx context.Context, selector string) (Host, error) {
	h, err := m.FindHost(ctx, selector)
	if err != nil {
		return Host{}, err
	}
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return Host{}, fmt.Errorf("forget host: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // no-op after Commit

	rows, err := tx.QueryContext(ctx, `SELECT session_id FROM transcripts WHERE owner = ?`, h.HostID)
	if err != nil {
		return Host{}, fmt.Errorf("forget host: %w", err)
	}
	var sessions []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return Host{}, fmt.Errorf("forget host: %w", err)
		}
		sessions = append(sessions, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Host{}, fmt.Errorf("forget host: %w", err)
	}

	for _, stmt := range []string{
		`DELETE FROM memories WHERE host_id = ?`,
		`DELETE FROM transcripts WHERE owner = ?`,
		`DELETE FROM hosts WHERE host_id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, stmt, h.HostID); err != nil {
			return Host{}, fmt.Errorf("forget host: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return Host{}, fmt.Errorf("forget host: %w", err)
	}

	h.Transcripts = len(sessions)
	var firstErr error
	for _, id := range sessions {
		// Session IDs come from rows PutTranscript wrote after ValidSessionID.
		if err := os.Remove(m.transcriptPath(id)); err != nil && !errors.Is(err, fs.ErrNotExist) && firstErr == nil {
			firstErr = fmt.Errorf("host forgotten; remove transcript %s: %w", id, err)
		}
	}
	return h, firstErr
}

// HostDetail is what the admin console shows for one host beyond its row in
// Hosts.
type HostDetail struct {
	Categories      []CategoryCount // most memories first
	Transcripts     int             // transcripts this host uploaded first
	TranscriptBytes int64
	Recent          []throughline.Memory // most recently updated first
}

// CategoryCount is the number of a host's memories in one category.
type CategoryCount struct {
	Category string
	Count    int
}

// HostDetail returns hostID's memories by category, the transcripts it owns,
// and its recent most recently updated memories.
func (m *Mirror) HostDetail(ctx context.Context, hostID string, recent int) (HostDetail, error) {
	var d HostDetail
	rows, err := m.db.QueryContext(ctx, `
		SELECT category, COUNT(*) FROM memories WHERE host_id = ?
		GROUP BY category ORDER BY COUNT(*) DESC, category`, hostID)
	if err != nil {
		return d, fmt.Errorf("host detail: %w", err)
	}
	for rows.Next() {
		var c CategoryCount
		if err := rows.Scan(&c.Category, &c.Count); err != nil {
			rows.Close()
			return d, fmt.Errorf("host detail: %w", err)
		}
		d.Categories = append(d.Categories, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return d, fmt.Errorf("host detail: %w", err)
	}

	if err := m.db.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(SUM(size), 0) FROM transcripts WHERE owner = ?`, hostID).
		Scan(&d.Transcripts, &d.TranscriptBytes); err != nil {
		return d, fmt.Errorf("host detail: %w", err)
	}

	rows, err = m.db.QueryContext(ctx, `
		SELECT uri, category, l0, source_session, updated_at FROM memories
		WHERE host_id = ? ORDER BY updated_at DESC, uri LIMIT ?`, hostID, recent)
	if err != nil {
		return d, fmt.Errorf("host detail: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var mem throughline.Memory
		var updated string
		if err := rows.Scan(&mem.URI, &mem.Category, &mem.L0, &mem.SourceSession, &updated); err != nil {
			return d, fmt.Errorf("host detail: %w", err)
		}
		mem.UpdatedAt = parseTime(updated)
		d.Recent = append(d.Recent, mem)
	}
	return d, rows.Err()
}
