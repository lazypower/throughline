// Package mirror holds what throughline knows: the registered hosts and their
// token hashes, each host's mirror of live memories with one vector per
// memory, and the transcripts hosts uploaded. It enforces the authorization
// rules that depend on stored state: a host writes only its own mirror, and a
// transcript belongs to its first uploader.
package mirror

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/lazypower/continuity/embed"
	_ "modernc.org/sqlite"
)

var (
	// ErrUnauthorized means a token matched no registered, unrevoked host.
	ErrUnauthorized = errors.New("unauthorized")
	// ErrNotFound means the named host, memory, or transcript does not exist.
	ErrNotFound = errors.New("not found")
	// ErrNotOwner means another host uploaded this transcript first.
	ErrNotOwner = errors.New("transcript belongs to another host")
)

const schema = `
CREATE TABLE IF NOT EXISTS hosts (
	host_id       TEXT PRIMARY KEY,
	hostname      TEXT NOT NULL,
	token_hash    TEXT UNIQUE,
	registered_at TEXT NOT NULL,
	last_seen     TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS memories (
	host_id        TEXT NOT NULL,
	uri            TEXT NOT NULL,
	category       TEXT NOT NULL,
	l0             TEXT NOT NULL,
	l1             TEXT NOT NULL,
	l2             TEXT NOT NULL,
	source_session TEXT NOT NULL,
	updated_at     TEXT NOT NULL,
	hash           TEXT NOT NULL,
	vector         BLOB,
	PRIMARY KEY (host_id, uri)
);
CREATE TABLE IF NOT EXISTS transcripts (
	session_id  TEXT PRIMARY KEY,
	owner       TEXT NOT NULL,
	size        INTEGER NOT NULL,
	uploaded_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`

// Mirror is throughline's state. It is safe for concurrent use.
type Mirror struct {
	db             *sql.DB
	transcriptsDir string
	embedder       embed.Embedder
	now            func() time.Time
	removeFile     func(string) error // os.Remove; replaced in tests

	// transcriptCommit serializes the ownership check and rename that end an
	// upload, so two hosts racing on a new session_id cannot both win.
	transcriptCommit sync.Mutex
}

// Open opens the database at dbPath, creating it 0600 if absent, and stores
// transcripts under transcriptsDir. If the embedder's identity differs from
// the one the stored vectors were made with, Open re-embeds every memory from
// its stored text before returning, so vectors from two models never mix.
func Open(ctx context.Context, dbPath, transcriptsDir string, embedder embed.Embedder) (*Mirror, error) {
	f, err := os.OpenFile(dbPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create database: %w", err)
	}
	f.Close()

	db, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	// One connection: writes serialize without SQLITE_BUSY inside the process,
	// and at one person's scale reads don't need more.
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("create schema: %w", err)
	}

	m := &Mirror{db: db, transcriptsDir: transcriptsDir, embedder: embedder, now: time.Now, removeFile: os.Remove}
	if embedder != nil {
		if err := m.ensureEmbedderIdentity(ctx); err != nil {
			db.Close()
			return nil, err
		}
	}
	return m, nil
}

// Close closes the database.
func (m *Mirror) Close() error { return m.db.Close() }

func (m *Mirror) timestamp() string { return formatTime(m.now()) }

func formatTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}
