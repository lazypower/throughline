package mirror

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"

	"github.com/lazypower/continuity/throughline"
)

const (
	defaultSearchLimit = 10
	maxSearchLimit     = 50
)

// Reconcile makes hostID's mirror match its manifest: it drops every memory
// the manifest lacks and names the URIs whose bodies it needs, those missing
// from the mirror or stored with a different hash.
func (m *Mirror) Reconcile(ctx context.Context, hostID string, manifest throughline.Manifest) (throughline.ManifestResponse, error) {
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return throughline.ManifestResponse{}, fmt.Errorf("reconcile: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // no-op after Commit

	rows, err := tx.QueryContext(ctx, `SELECT uri, hash FROM memories WHERE host_id = ?`, hostID)
	if err != nil {
		return throughline.ManifestResponse{}, fmt.Errorf("reconcile: %w", err)
	}
	stored := map[string]string{}
	for rows.Next() {
		var uri, hash string
		if err := rows.Scan(&uri, &hash); err != nil {
			rows.Close()
			return throughline.ManifestResponse{}, fmt.Errorf("reconcile: %w", err)
		}
		stored[uri] = hash
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return throughline.ManifestResponse{}, fmt.Errorf("reconcile: %w", err)
	}

	resp := throughline.ManifestResponse{Need: []string{}, Dropped: []string{}}
	for uri := range stored {
		if _, ok := manifest[uri]; !ok {
			if _, err := tx.ExecContext(ctx, `DELETE FROM memories WHERE host_id = ? AND uri = ?`, hostID, uri); err != nil {
				return throughline.ManifestResponse{}, fmt.Errorf("reconcile: %w", err)
			}
			resp.Dropped = append(resp.Dropped, uri)
		}
	}
	for uri, hash := range manifest {
		if stored[uri] != hash {
			resp.Need = append(resp.Need, uri)
		}
	}
	if err := tx.Commit(); err != nil {
		return throughline.ManifestResponse{}, fmt.Errorf("reconcile: %w", err)
	}
	sort.Strings(resp.Need)
	sort.Strings(resp.Dropped)
	return resp, nil
}

// Put stores memories in hostID's mirror, replacing any with the same URI,
// and embeds each one's L0.
func (m *Mirror) Put(ctx context.Context, hostID string, memories []throughline.Memory) error {
	vectors := make([][]byte, len(memories))
	for i, mem := range memories {
		v, err := m.embedText(ctx, mem.L0)
		if err != nil {
			return fmt.Errorf("embed %s: %w", mem.URI, err)
		}
		vectors[i] = v
	}

	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("put memories: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // no-op after Commit
	for i, mem := range memories {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO memories (host_id, uri, category, l0, l1, l2, source_session, updated_at, hash, vector)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (host_id, uri) DO UPDATE SET
				category = excluded.category, l0 = excluded.l0, l1 = excluded.l1, l2 = excluded.l2,
				source_session = excluded.source_session, updated_at = excluded.updated_at,
				hash = excluded.hash, vector = excluded.vector`,
			hostID, mem.URI, mem.Category, mem.L0, mem.L1, mem.L2, mem.SourceSession,
			formatTime(mem.UpdatedAt), mem.ContentHash(), vectors[i])
		if err != nil {
			return fmt.Errorf("put %s: %w", mem.URI, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("put memories: %w", err)
	}
	return nil
}

// Search ranks every mirror except the caller's against query by cosine
// similarity and returns the best hits with host-qualified URIs, plus the
// hosts it searched.
func (m *Mirror) Search(ctx context.Context, callerID, query string, limit int) (throughline.SearchResponse, error) {
	if m.embedder == nil {
		return throughline.SearchResponse{}, errors.New("no embedder")
	}
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	limit = min(limit, maxSearchLimit)

	q, err := m.embedder.Embed(ctx, query)
	if err != nil {
		return throughline.SearchResponse{}, fmt.Errorf("embed query: %w", err)
	}

	hosts, err := m.Hosts(ctx)
	if err != nil {
		return throughline.SearchResponse{}, err
	}
	resp := throughline.SearchResponse{Hosts: []throughline.Host{}, Hits: []throughline.Hit{}}
	byID := map[string]Host{}
	for _, h := range hosts {
		if h.HostID == callerID {
			continue
		}
		byID[h.HostID] = h
		resp.Hosts = append(resp.Hosts, throughline.Host{Hostname: h.Hostname, LastSeen: h.LastSeen})
	}

	rows, err := m.db.QueryContext(ctx, `
		SELECT host_id, uri, category, l0, source_session, vector
		FROM memories WHERE host_id != ? AND vector IS NOT NULL`, callerID)
	if err != nil {
		return throughline.SearchResponse{}, fmt.Errorf("search: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var hit throughline.Hit
		var vec []byte
		if err := rows.Scan(&hit.HostID, &hit.URI, &hit.Category, &hit.L0, &hit.SourceSession, &vec); err != nil {
			return throughline.SearchResponse{}, fmt.Errorf("search: %w", err)
		}
		h, ok := byID[hit.HostID]
		if !ok {
			continue
		}
		score := cosine(q, decodeVector(vec))
		if score <= 0 {
			continue
		}
		qualified, err := throughline.QualifyURI(h.Label, hit.URI)
		if err != nil {
			continue
		}
		hit.URI, hit.Hostname, hit.LastSeen, hit.Score = qualified, h.Hostname, h.LastSeen, score
		resp.Hits = append(resp.Hits, hit)
	}
	if err := rows.Err(); err != nil {
		return throughline.SearchResponse{}, fmt.Errorf("search: %w", err)
	}

	sort.SliceStable(resp.Hits, func(i, j int) bool { return resp.Hits[i].Score > resp.Hits[j].Score })
	if len(resp.Hits) > limit {
		resp.Hits = resp.Hits[:limit]
	}
	return resp, nil
}

// Show returns one memory by host-qualified URI.
func (m *Mirror) Show(ctx context.Context, qualifiedURI string) (throughline.RemoteMemory, error) {
	label, local, err := throughline.ParseQualifiedURI(qualifiedURI)
	if err != nil {
		return throughline.RemoteMemory{}, err
	}
	hosts, err := m.Hosts(ctx)
	if err != nil {
		return throughline.RemoteMemory{}, err
	}
	var host *Host
	for i := range hosts {
		if hosts[i].Label == label {
			host = &hosts[i]
			break
		}
	}
	if host == nil {
		return throughline.RemoteMemory{}, fmt.Errorf("%w: host %s", ErrNotFound, label)
	}

	out := throughline.RemoteMemory{
		Host:   throughline.Host{Hostname: host.Hostname, LastSeen: host.LastSeen},
		HostID: host.HostID,
	}
	var updated string
	err = m.db.QueryRowContext(ctx, `
		SELECT category, l0, l1, l2, source_session, updated_at
		FROM memories WHERE host_id = ? AND uri = ?`, host.HostID, local).
		Scan(&out.Category, &out.L0, &out.L1, &out.L2, &out.SourceSession, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return throughline.RemoteMemory{}, fmt.Errorf("%w: %s", ErrNotFound, qualifiedURI)
	}
	if err != nil {
		return throughline.RemoteMemory{}, fmt.Errorf("show: %w", err)
	}
	out.URI = qualifiedURI
	out.UpdatedAt = parseTime(updated)
	return out, nil
}

// embedText returns the encoded vector for text, or nil for empty text or
// when no embedder is configured.
func (m *Mirror) embedText(ctx context.Context, text string) ([]byte, error) {
	if m.embedder == nil || text == "" {
		return nil, nil
	}
	v, err := m.embedder.Embed(ctx, text)
	if err != nil {
		return nil, err
	}
	return encodeVector(v), nil
}

// embedderIdentity names the vector space: model plus dimensions.
func (m *Mirror) embedderIdentity() string {
	return m.embedder.Model() + ":" + strconv.Itoa(m.embedder.Dimensions())
}

// ensureEmbedderIdentity re-embeds every memory when the embedder changed
// since the stored vectors were made, then records the new identity.
func (m *Mirror) ensureEmbedderIdentity(ctx context.Context) error {
	want := m.embedderIdentity()
	var have string
	err := m.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'embedder'`).Scan(&have)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read embedder identity: %w", err)
	}
	if have == want {
		return nil
	}

	type row struct{ hostID, uri, l0 string }
	rows, err := m.db.QueryContext(ctx, `SELECT host_id, uri, l0 FROM memories`)
	if err != nil {
		return fmt.Errorf("re-embed: %w", err)
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.hostID, &r.uri, &r.l0); err != nil {
			rows.Close()
			return fmt.Errorf("re-embed: %w", err)
		}
		all = append(all, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("re-embed: %w", err)
	}

	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("re-embed: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // no-op after Commit
	for _, r := range all {
		v, err := m.embedText(ctx, r.l0)
		if err != nil {
			return fmt.Errorf("re-embed %s: %w", r.uri, err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE memories SET vector = ? WHERE host_id = ? AND uri = ?`, v, r.hostID, r.uri); err != nil {
			return fmt.Errorf("re-embed %s: %w", r.uri, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO meta (key, value) VALUES ('embedder', ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value`, want); err != nil {
		return fmt.Errorf("record embedder identity: %w", err)
	}
	return tx.Commit()
}

// encodeVector stores a vector as little-endian float32, half the size of
// float64 with no measurable effect on cosine ranking.
func encodeVector(v []float64) []byte {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(float32(x)))
	}
	return b
}

func decodeVector(b []byte) []float64 {
	v := make([]float64, len(b)/4)
	for i := range v {
		v[i] = float64(math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:])))
	}
	return v
}

func cosine(a, b []float64) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += a[i] * b[i]
		na += a[i] * a[i]
		nb += b[i] * b[i]
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}
