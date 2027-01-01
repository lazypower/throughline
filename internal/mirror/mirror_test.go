package mirror

import (
	"bytes"
	"context"
	"errors"
	"hash/fnv"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lazypower/continuity/throughline"
)

// wordEmbedder hashes each word into one of 64 buckets: texts that share
// words score high, texts that share none score zero.
type wordEmbedder struct{ model string }

func (e wordEmbedder) Embed(_ context.Context, text string) ([]float64, error) {
	v := make([]float64, 64)
	for _, w := range strings.Fields(strings.ToLower(text)) {
		h := fnv.New32a()
		h.Write([]byte(w))
		v[h.Sum32()%64]++
	}
	return v, nil
}
func (e wordEmbedder) Model() string   { return e.model }
func (e wordEmbedder) Dimensions() int { return 64 }

const (
	hostA = "3f2b8c1e-9a4d-4e6f-8b21-7c5d0e9f1a23"
	hostB = "a71c04d2-5e8b-4f39-9c62-1d8e7b3a5f40"
	hostC = "c0ffee00-1111-4222-8333-444455556666"
	sess1 = "0d9e6f2a-4b7c-4c1e-a8f3-62b5d9e1c047"
)

type fixture struct {
	m     *Mirror
	db    string
	trans string
	clock time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	f := &fixture{db: filepath.Join(dir, "throughline.db"), trans: filepath.Join(dir, "transcripts"),
		clock: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	if err := os.Mkdir(f.trans, 0o700); err != nil {
		t.Fatal(err)
	}
	f.open(t, wordEmbedder{model: "words"})
	return f
}

func (f *fixture) open(t *testing.T, emb wordEmbedder) {
	t.Helper()
	if f.m != nil {
		f.m.Close()
	}
	m, err := Open(context.Background(), f.db, f.trans, emb)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	m.now = func() time.Time { return f.clock }
	f.m = m
	t.Cleanup(func() { m.Close() })
}

// register registers a host and advances the clock, so later registrations
// are seen more recently.
func (f *fixture) register(t *testing.T, hostID, hostname string) string {
	t.Helper()
	f.clock = f.clock.Add(time.Minute)
	token, err := f.m.Register(context.Background(), hostID, hostname)
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	return token
}

func mem(uri, l0 string) throughline.Memory {
	return throughline.Memory{URI: uri, Category: "patterns", L0: l0, L1: "body of " + l0,
		UpdatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
}

func manifestOf(mems ...throughline.Memory) throughline.Manifest {
	out := throughline.Manifest{}
	for _, m := range mems {
		out[m.URI] = m.ContentHash()
	}
	return out
}

// sync runs one full reconcile for hostID and returns what the first
// manifest exchange reported.
func (f *fixture) sync(t *testing.T, hostID string, mems ...throughline.Memory) throughline.ManifestResponse {
	t.Helper()
	ctx := context.Background()
	resp, err := f.m.Reconcile(ctx, hostID, manifestOf(mems...))
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	byURI := map[string]throughline.Memory{}
	for _, m := range mems {
		byURI[m.URI] = m
	}
	var bodies []throughline.Memory
	for _, uri := range resp.Need {
		bodies = append(bodies, byURI[uri])
	}
	if err := f.m.Put(ctx, hostID, bodies); err != nil {
		t.Fatalf("Put: %v", err)
	}
	return resp
}

func TestReconcileConverges(t *testing.T) {
	f := newFixture(t)
	f.register(t, hostA, "workstation")
	a, b, c := mem("mem://user/a", "alpha"), mem("mem://user/b", "bravo"), mem("mem://user/c", "charlie")

	first := f.sync(t, hostA, a, b, c)
	if len(first.Need) != 3 || len(first.Dropped) != 0 {
		t.Fatalf("first reconcile = %+v, want all three needed", first)
	}

	b2 := b
	b2.L1 = "changed"
	second := f.sync(t, hostA, a, b2)
	if strings.Join(second.Need, ",") != b.URI || strings.Join(second.Dropped, ",") != c.URI {
		t.Fatalf("second reconcile = %+v, want need [b] dropped [c]", second)
	}

	settled, err := f.m.Reconcile(context.Background(), hostA, manifestOf(a, b2))
	if err != nil {
		t.Fatal(err)
	}
	if len(settled.Need) != 0 || len(settled.Dropped) != 0 {
		t.Fatalf("mirror does not equal manifest afterward: %+v", settled)
	}

	touched := a
	touched.UpdatedAt = touched.UpdatedAt.Add(time.Hour)
	if r, _ := f.m.Reconcile(context.Background(), hostA, manifestOf(touched, b2)); len(r.Need) != 0 {
		t.Errorf("updated_at alone triggered a resend: %+v", r)
	}
}

func TestReconcileTouchesOnlyCallerMirror(t *testing.T) {
	f := newFixture(t)
	f.register(t, hostA, "workstation")
	f.register(t, hostB, "laptop")
	f.sync(t, hostA, mem("mem://user/a", "alpha"))

	// B's empty manifest must not drop A's memory, even at the same URI.
	f.sync(t, hostB)
	f.sync(t, hostB, mem("mem://user/a", "bravo"))

	got, err := f.m.Show(context.Background(), "mem://@workstation/user/a")
	if err != nil {
		t.Fatal(err)
	}
	if got.L0 != "alpha" {
		t.Errorf("A's memory = %q, want alpha", got.L0)
	}
}

func TestAuthenticate(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	old := f.register(t, hostA, "workstation")
	if id, err := f.m.Authenticate(ctx, old); err != nil || id != hostA {
		t.Fatalf("Authenticate = %q, %v", id, err)
	}

	fresh := f.register(t, hostA, "workstation")
	if _, err := f.m.Authenticate(ctx, old); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("old token after re-register: %v, want ErrUnauthorized", err)
	}
	if _, err := f.m.Authenticate(ctx, fresh); err != nil {
		t.Errorf("new token: %v", err)
	}
	for _, bad := range []string{"", "tlh_nope", fresh + "x"} {
		if _, err := f.m.Authenticate(ctx, bad); !errors.Is(err, ErrUnauthorized) {
			t.Errorf("Authenticate(%q) = %v, want ErrUnauthorized", bad, err)
		}
	}

	if _, err := f.m.Revoke(ctx, "workstation"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.Authenticate(ctx, fresh); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("revoked token: %v, want ErrUnauthorized", err)
	}
}

func TestTokensStoredOnlyAsHashes(t *testing.T) {
	f := newFixture(t)
	token := f.register(t, hostA, "workstation")
	f.m.Close()
	f.m = nil

	entries, err := filepath.Glob(f.db + "*")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range entries {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte(token)) || bytes.Contains(b, []byte(strings.TrimPrefix(token, "tlh_"))) {
			t.Errorf("%s contains the host token in plain text", path)
		}
	}
}

func TestTokensEqual(t *testing.T) {
	if !TokensEqual("abc", "abc") || TokensEqual("abc", "abd") || TokensEqual("abc", "ab") || TokensEqual("", "x") {
		t.Error("TokensEqual compared wrong")
	}
}

func TestSearchExcludesCaller(t *testing.T) {
	f := newFixture(t)
	f.register(t, hostA, "workstation")
	f.register(t, hostB, "laptop")
	f.sync(t, hostA, mem("mem://user/a", "devbox pins toolchains"), mem("mem://user/x", "unrelated words"))
	f.sync(t, hostB, mem("mem://user/b", "devbox pins toolchains too"))

	resp, err := f.m.Search(context.Background(), hostB, "devbox toolchains", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Hits) != 1 || resp.Hits[0].URI != "mem://@workstation/user/a" || resp.Hits[0].Hostname != "workstation" {
		t.Fatalf("hits = %+v, want only A's matching memory", resp.Hits)
	}
	if len(resp.Hosts) != 1 || resp.Hosts[0].Hostname != "workstation" {
		t.Errorf("hosts searched = %+v, want only workstation", resp.Hosts)
	}
	if err := resp.Validate(); err != nil {
		t.Errorf("response fails the contract: %v", err)
	}
}

func TestLabelsForRepeatedHostname(t *testing.T) {
	f := newFixture(t)
	f.register(t, hostA, "laptop")
	f.sync(t, hostA, mem("mem://user/a", "old laptop memory"))
	f.register(t, hostB, "laptop") // wiped and re-registered under a new host_id
	f.sync(t, hostB, mem("mem://user/b", "new laptop memory"))
	f.register(t, hostC, "workstation")

	resp, err := f.m.Search(context.Background(), hostC, "laptop memory", 0)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, h := range resp.Hits {
		got[h.URI] = true
	}
	for _, want := range []string{"mem://@laptop/user/b", "mem://@laptop~3f2b8c1e/user/a"} {
		if !got[want] {
			t.Errorf("missing %s in %v", want, got)
		}
	}
	if m, err := f.m.Show(context.Background(), "mem://@laptop~3f2b8c1e/user/a"); err != nil || m.L0 != "old laptop memory" {
		t.Errorf("Show(older host) = %+v, %v", m, err)
	}
	// "laptop" is the newer host's label, so it resolves without ambiguity.
	if h, err := f.m.FindHost(context.Background(), "laptop"); err != nil || h.HostID != hostB {
		t.Errorf("FindHost(laptop) = %+v, %v; want the newer host", h, err)
	}
}

func TestShowNotFound(t *testing.T) {
	f := newFixture(t)
	f.register(t, hostA, "workstation")
	for _, uri := range []string{"mem://@workstation/user/missing", "mem://@nobody/user/a"} {
		if _, err := f.m.Show(context.Background(), uri); !errors.Is(err, ErrNotFound) {
			t.Errorf("Show(%s) = %v, want ErrNotFound", uri, err)
		}
	}
}

func TestForgetAndRevoke(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.register(t, hostA, "workstation")
	f.register(t, hostB, "laptop")
	f.sync(t, hostA, mem("mem://user/a", "alpha"))

	if _, err := f.m.Revoke(ctx, "workstation"); err != nil {
		t.Fatal(err)
	}
	if resp, _ := f.m.Search(ctx, hostB, "alpha", 0); len(resp.Hits) != 1 {
		t.Errorf("revoked host's mirror not searchable: %+v", resp.Hits)
	}

	h, err := f.m.Forget(ctx, hostA)
	if err != nil || h.Memories != 1 {
		t.Fatalf("Forget = %+v, %v", h, err)
	}
	if resp, _ := f.m.Search(ctx, hostB, "alpha", 0); len(resp.Hits) != 0 {
		t.Errorf("forgotten host still searchable: %+v", resp.Hits)
	}
	if _, err := f.m.FindHost(ctx, hostA); !errors.Is(err, ErrNotFound) {
		t.Errorf("forgotten host still listed: %v", err)
	}
}

func TestFindHostSelectors(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.register(t, hostA, "laptop")
	f.register(t, hostB, "laptop")
	for selector, want := range map[string]string{"laptop": hostB, "laptop~3f2b8c1e": hostA, hostA: hostA} {
		if h, err := f.m.FindHost(ctx, selector); err != nil || h.HostID != want {
			t.Errorf("FindHost(%s) = %+v, %v; want %s", selector, h, err, want)
		}
	}
	if _, err := f.m.FindHost(ctx, "desktop"); !errors.Is(err, ErrNotFound) {
		t.Errorf("FindHost(unknown) = %v, want ErrNotFound", err)
	}
}

func TestTranscriptOwnership(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.register(t, hostA, "workstation")
	f.register(t, hostB, "laptop")

	need, err := f.m.TranscriptsNeeded(ctx, hostA, throughline.TranscriptManifest{sess1: 5})
	if err != nil || len(need) != 1 {
		t.Fatalf("TranscriptsNeeded = %v, %v", need, err)
	}
	if err := f.m.PutTranscript(ctx, hostA, sess1, strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	if need, _ := f.m.TranscriptsNeeded(ctx, hostA, throughline.TranscriptManifest{sess1: 5}); len(need) != 0 {
		t.Errorf("same size re-requested: %v", need)
	}
	if need, _ := f.m.TranscriptsNeeded(ctx, hostA, throughline.TranscriptManifest{sess1: 9}); len(need) != 1 {
		t.Errorf("owner's grown transcript not requested: %v", need)
	}
	if need, _ := f.m.TranscriptsNeeded(ctx, hostB, throughline.TranscriptManifest{sess1: 9}); len(need) != 0 {
		t.Errorf("non-owner asked to upload: %v", need)
	}

	if err := f.m.PutTranscript(ctx, hostB, sess1, strings.NewReader("evil")); !errors.Is(err, ErrNotOwner) {
		t.Errorf("second uploader: %v, want ErrNotOwner", err)
	}
	if err := f.m.PutTranscript(ctx, hostA, sess1, strings.NewReader("hello, longer")); err != nil {
		t.Errorf("owner re-upload: %v", err)
	}

	file, err := f.m.OpenTranscript(ctx, sess1)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	info, _ := file.Stat()
	if info.Mode().Perm() != 0o600 {
		t.Errorf("transcript mode = %04o, want 0600", info.Mode().Perm())
	}
	b, _ := os.ReadFile(file.Name())
	if string(b) != "hello, longer" {
		t.Errorf("transcript = %q", b)
	}

	if _, err := f.m.OpenTranscript(ctx, "../../etc/passwd"); err == nil {
		t.Error("OpenTranscript accepted a path")
	}
	if err := f.m.PutTranscript(ctx, hostA, "../x", strings.NewReader("x")); err == nil {
		t.Error("PutTranscript accepted a path")
	}
}

func TestEmbedderChangeReembeds(t *testing.T) {
	f := newFixture(t)
	f.register(t, hostA, "workstation")
	f.register(t, hostB, "laptop")
	f.sync(t, hostA, mem("mem://user/a", "alpha"))

	if _, err := f.m.db.Exec(`UPDATE memories SET vector = NULL`); err != nil {
		t.Fatal(err)
	}
	f.open(t, wordEmbedder{model: "words"})
	if resp, _ := f.m.Search(context.Background(), hostB, "alpha", 0); len(resp.Hits) != 0 {
		t.Fatal("same identity re-embedded")
	}

	f.open(t, wordEmbedder{model: "words-v2"})
	if resp, _ := f.m.Search(context.Background(), hostB, "alpha", 0); len(resp.Hits) != 1 {
		t.Errorf("new identity did not re-embed: %+v", resp.Hits)
	}
}

func TestDatabaseCreatedPrivate(t *testing.T) {
	f := newFixture(t)
	f.register(t, hostA, "workstation")
	matches, _ := filepath.Glob(f.db + "*")
	for _, path := range matches {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s mode = %04o, want no group or other access", path, info.Mode().Perm())
		}
	}
}

func TestHostDetail(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.register(t, hostA, "workstation")
	f.register(t, hostB, "laptop")
	older, newer, other := mem("mem://user/a", "alpha"), mem("mem://user/b", "bravo"), mem("mem://user/c", "charlie")
	newer.UpdatedAt = older.UpdatedAt.Add(time.Hour)
	other.Category = "events"
	f.sync(t, hostA, older, newer, other)
	f.sync(t, hostB, mem("mem://user/z", "zulu"))
	if err := f.m.PutTranscript(ctx, hostA, sess1, strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}

	d, err := f.m.HostDetail(ctx, hostA, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Categories) != 2 || d.Categories[0] != (CategoryCount{"patterns", 2}) || d.Categories[1] != (CategoryCount{"events", 1}) {
		t.Errorf("categories = %+v", d.Categories)
	}
	if d.Transcripts != 1 || d.TranscriptBytes != 5 {
		t.Errorf("transcripts = %d, %d bytes", d.Transcripts, d.TranscriptBytes)
	}
	if len(d.Recent) != 2 || d.Recent[0].URI != "mem://user/b" || !d.Recent[0].UpdatedAt.Equal(newer.UpdatedAt) {
		t.Errorf("recent = %+v", d.Recent)
	}

	if d, err := f.m.HostDetail(ctx, hostC, 5); err != nil || len(d.Categories) != 0 || d.Transcripts != 0 {
		t.Errorf("unknown host = %+v, %v", d, err)
	}
}

const (
	sess2 = "7b1f3c8d-2e4a-4d5b-9c6e-0a1b2c3d4e5f"
	sess3 = "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"
)

func (f *fixture) put(t *testing.T, hostID, sessionID, body string) {
	t.Helper()
	if err := f.m.PutTranscript(context.Background(), hostID, sessionID, strings.NewReader(body)); err != nil {
		t.Fatalf("PutTranscript(%s): %v", sessionID, err)
	}
}

func (f *fixture) transcriptFiles(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(f.trans)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func (f *fixture) transcriptRows(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.m.db.QueryRow(`SELECT COUNT(*) FROM transcripts`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestForgetDeletesOwnedTranscripts(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.register(t, hostA, "workstation")
	f.register(t, hostB, "laptop")
	f.put(t, hostA, sess1, "one")
	f.put(t, hostA, sess2, "two")
	f.put(t, hostB, sess3, "three")

	h, err := f.m.Forget(ctx, hostA)
	if err != nil {
		t.Fatal(err)
	}
	if h.Transcripts != 2 {
		t.Errorf("Forget reported %d transcripts, want 2", h.Transcripts)
	}
	if got := f.transcriptFiles(t); len(got) != 1 || got[0] != sess3+".jsonl" {
		t.Errorf("files after forget = %v, want only B's", got)
	}
	if n := f.transcriptRows(t); n != 1 {
		t.Errorf("rows after forget = %d, want 1", n)
	}
	if _, err := f.m.OpenTranscript(ctx, sess1); !errors.Is(err, ErrNotFound) {
		t.Errorf("OpenTranscript after forget = %v, want ErrNotFound", err)
	}
}

func TestForgetSkipsInvalidSessionID(t *testing.T) {
	f := newFixture(t)
	f.register(t, hostA, "workstation")
	bad := "../victim"
	victim := filepath.Join(f.trans, bad+".jsonl")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.db.Exec(`INSERT INTO transcripts (session_id, owner, size, uploaded_at) VALUES (?, ?, 4, ?)`,
		bad, hostA, f.m.timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.Forget(context.Background(), hostA); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(victim); err != nil {
		t.Errorf("file outside the transcripts dir was removed: %v", err)
	}
}

func TestForgetToleratesMissingFile(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.register(t, hostA, "workstation")
	f.put(t, hostA, sess1, "one")
	if err := os.Remove(f.m.transcriptPath(sess1)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.Forget(ctx, hostA); err != nil {
		t.Fatalf("Forget with a missing file: %v", err)
	}
	if n := f.transcriptRows(t); n != 0 {
		t.Errorf("rows after forget = %d", n)
	}
}

func TestOpenTranscriptRequiresRow(t *testing.T) {
	f := newFixture(t)
	if err := os.WriteFile(f.m.transcriptPath(sess1), []byte("orphan"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.OpenTranscript(context.Background(), sess1); !errors.Is(err, ErrNotFound) {
		t.Errorf("OpenTranscript of an orphan file = %v, want ErrNotFound", err)
	}
}

func TestOpenTranscriptDropsRowForMissingFile(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.register(t, hostA, "workstation")
	f.put(t, hostA, sess1, "one")
	manifest := throughline.TranscriptManifest{sess1: 3}
	if need, _ := f.m.TranscriptsNeeded(ctx, hostA, manifest); len(need) != 0 {
		t.Fatalf("before: need = %v", need)
	}
	if err := os.Remove(f.m.transcriptPath(sess1)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.OpenTranscript(ctx, sess1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("OpenTranscript = %v, want ErrNotFound", err)
	}
	if n := f.transcriptRows(t); n != 0 {
		t.Errorf("row survived a missing file: %d", n)
	}
	if need, _ := f.m.TranscriptsNeeded(ctx, hostA, manifest); len(need) != 1 || need[0] != sess1 {
		t.Errorf("after: need = %v, want [%s]", need, sess1)
	}
}

// forgetOnRead calls forget the first time it is read, as a separate
// `throughline forget` process would while an upload is arriving.
type forgetOnRead struct {
	forget func()
	r      io.Reader
	done   bool
}

func (r *forgetOnRead) Read(p []byte) (int, error) {
	if !r.done {
		r.done = true
		r.forget()
	}
	return r.r.Read(p)
}

func TestUploadRefusedForForgottenHost(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.register(t, hostA, "workstation")
	body := &forgetOnRead{r: strings.NewReader("late"), forget: func() {
		if _, err := f.m.Forget(ctx, hostA); err != nil {
			t.Error(err)
		}
	}}
	if err := f.m.PutTranscript(ctx, hostA, sess1, body); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("PutTranscript = %v, want ErrUnauthorized", err)
	}
	if n := f.transcriptRows(t); n != 0 {
		t.Errorf("rows = %d, want 0", n)
	}
	if got := f.transcriptFiles(t); len(got) != 0 {
		t.Errorf("files left behind: %v", got)
	}
}

func TestSweep(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.register(t, hostA, "workstation")
	f.put(t, hostA, sess1, "valid")  // valid pair
	f.put(t, hostA, sess2, "nofile") // row with no file
	if err := os.Remove(f.m.transcriptPath(sess2)); err != nil {
		t.Fatal(err)
	}
	// Row plus file owned by a host that is not registered.
	if _, err := f.m.db.Exec(`INSERT INTO transcripts (session_id, owner, size, uploaded_at) VALUES (?, ?, 5, ?)`,
		sess3, hostC, f.m.timestamp()); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		sess3 + ".jsonl": "ghost",
		"orphan.jsonl":   "orphan",
		".upload-x":      "temp",
	} {
		if err := os.WriteFile(filepath.Join(f.trans, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	rep, err := f.m.Sweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := (SweepReport{Files: 2, Rows: 1, Foreign: 1}); rep != want {
		t.Errorf("Sweep = %+v, want %+v", rep, want)
	}
	if got := f.transcriptFiles(t); len(got) != 1 || got[0] != sess1+".jsonl" {
		t.Errorf("files after sweep = %v", got)
	}
	if n := f.transcriptRows(t); n != 1 {
		t.Errorf("rows after sweep = %d, want 1", n)
	}
	rep, err = f.m.Sweep(ctx)
	if err != nil || rep != (SweepReport{}) {
		t.Errorf("second Sweep = %+v, %v; want zero", rep, err)
	}
}

func TestSweepReportsUnlinkFailureAndContinues(t *testing.T) {
	f := newFixture(t)
	for _, name := range []string{"a.jsonl", "stuck.jsonl", "z.jsonl"} {
		if err := os.WriteFile(filepath.Join(f.trans, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	errStuck := errors.New("stuck")
	f.m.removeFile = func(path string) error {
		if filepath.Base(path) == "stuck.jsonl" {
			return errStuck
		}
		return os.Remove(path)
	}

	rep, err := f.m.Sweep(context.Background())
	if !errors.Is(err, ErrUnlink) || !errors.Is(err, errStuck) {
		t.Fatalf("Sweep error = %v, want ErrUnlink wrapping the cause", err)
	}
	if rep.Files != 3 {
		t.Errorf("report = %+v, want 3 files counted", rep)
	}
	if got := f.transcriptFiles(t); len(got) != 1 || got[0] != "stuck.jsonl" {
		t.Errorf("files after sweep = %v, want only stuck.jsonl", got)
	}
}

func TestHostsCountTranscripts(t *testing.T) {
	f := newFixture(t)
	f.register(t, hostA, "workstation")
	f.register(t, hostB, "laptop")
	f.put(t, hostA, sess1, "one")
	f.put(t, hostA, sess2, "two")
	hosts, err := f.m.Hosts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, h := range hosts {
		got[h.HostID] = h.Transcripts
	}
	if got[hostA] != 2 || got[hostB] != 0 {
		t.Errorf("transcript counts = %v", got)
	}
}
