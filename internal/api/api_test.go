package api

import (
	"bytes"
	"context"
	"hash/fnv"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/lazypower/continuity/throughline"
	"github.com/lazypower/continuity/throughline/golden"
	"github.com/lazypower/throughline/internal/datadir"
	"github.com/lazypower/throughline/internal/mirror"
)

type wordEmbedder struct{}

func (wordEmbedder) Embed(_ context.Context, text string) ([]float64, error) {
	v := make([]float64, 64)
	for _, w := range strings.Fields(strings.ToLower(text)) {
		h := fnv.New32a()
		h.Write([]byte(w))
		v[h.Sum32()%64]++
	}
	return v, nil
}
func (wordEmbedder) Model() string   { return "words" }
func (wordEmbedder) Dimensions() int { return 64 }

const (
	hostA = "3f2b8c1e-9a4d-4e6f-8b21-7c5d0e9f1a23"
	hostB = "a71c04d2-5e8b-4f39-9c62-1d8e7b3a5f40"
	sess1 = "0d9e6f2a-4b7c-4c1e-a8f3-62b5d9e1c047"
)

// syncBuffer is a log sink safe for the server's goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type harness struct {
	t          *testing.T
	srv        *httptest.Server
	dataDir    string
	dir        *datadir.Dir
	enrollment string
	logs       *syncBuffer
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	dataDir := filepath.Join(t.TempDir(), "data")
	dir, _, err := datadir.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	m, err := mirror.Open(context.Background(), dir.DatabasePath(), dir.TranscriptsPath(), wordEmbedder{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	logs := &syncBuffer{}
	srv := httptest.NewServer(Handler(m, dir, slog.New(slog.NewTextHandler(logs, nil))))
	t.Cleanup(srv.Close)
	enrollment, err := dir.EnrollmentToken()
	if err != nil {
		t.Fatal(err)
	}
	return &harness{t: t, srv: srv, dataDir: dataDir, dir: dir, enrollment: enrollment, logs: logs}
}

// do sends body to path with token and returns the status and response body.
func (h *harness) do(method, path, token string, body io.Reader) (int, []byte) {
	h.t.Helper()
	req, err := http.NewRequest(method, h.srv.URL+path, body)
	if err != nil {
		h.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// call encodes req, sends it, and decodes a 200 response into resp.
func (h *harness) call(method, path, token string, req, resp throughline.Message) {
	h.t.Helper()
	var buf bytes.Buffer
	if req != nil {
		if err := throughline.Encode(&buf, req); err != nil {
			h.t.Fatal(err)
		}
	}
	status, body := h.do(method, path, token, &buf)
	if status/100 != 2 {
		h.t.Fatalf("%s %s = %d: %s", method, path, status, body)
	}
	if resp != nil {
		if err := throughline.Decode(bytes.NewReader(body), resp); err != nil {
			h.t.Fatalf("decode %s response: %v", path, err)
		}
	}
}

func (h *harness) register(hostID, hostname string) string {
	h.t.Helper()
	var resp throughline.RegisterResponse
	h.call("POST", throughline.PathRegister, h.enrollment,
		throughline.RegisterRequest{HostID: hostID, Hostname: hostname}, &resp)
	return resp.APIToken
}

func readGolden(t *testing.T, name string) []byte {
	t.Helper()
	b, err := golden.FS.ReadFile(name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestGoldenReplay sends continuity's golden requests through the handlers
// and checks each response decodes under the contract.
func TestGoldenReplay(t *testing.T) {
	h := newHarness(t)

	status, body := h.do("POST", throughline.PathRegister, h.enrollment, bytes.NewReader(readGolden(t, "register_request")))
	if status != http.StatusOK {
		t.Fatalf("register = %d: %s", status, body)
	}
	var reg throughline.RegisterResponse
	if err := throughline.Decode(bytes.NewReader(body), &reg); err != nil {
		t.Fatal(err)
	}
	token := reg.APIToken

	status, body = h.do("POST", throughline.PathManifest, token, bytes.NewReader(readGolden(t, "manifest")))
	var man throughline.ManifestResponse
	if status != http.StatusOK || throughline.Decode(bytes.NewReader(body), &man) != nil || len(man.Need) != 3 {
		t.Fatalf("manifest = %d %s", status, body)
	}

	if status, body := h.do("PUT", throughline.PathMemories, token, bytes.NewReader(readGolden(t, "memory_batch"))); status != http.StatusNoContent {
		t.Fatalf("memories = %d %s", status, body)
	}
	status, body = h.do("POST", throughline.PathManifest, token, bytes.NewReader(readGolden(t, "manifest")))
	if err := throughline.Decode(bytes.NewReader(body), &man); err != nil || status != http.StatusOK {
		t.Fatalf("second manifest = %d %s", status, body)
	}
	// The golden batch carries two of the manifest's three memories.
	if strings.Join(man.Need, ",") != "mem://user/feedback/no-em-dashes" {
		t.Errorf("after golden batch, need = %v", man.Need)
	}

	status, body = h.do("POST", throughline.PathTranscriptManifest, token, bytes.NewReader(readGolden(t, "transcript_manifest")))
	var tm throughline.TranscriptManifestResponse
	if status != http.StatusOK || throughline.Decode(bytes.NewReader(body), &tm) != nil || len(tm.Need) != 2 {
		t.Fatalf("transcript manifest = %d %s", status, body)
	}

	other := h.register(hostB, "laptop")
	status, body = h.do("POST", throughline.PathSearch, other, bytes.NewReader(readGolden(t, "search_request")))
	var sr throughline.SearchResponse
	if status != http.StatusOK || throughline.Decode(bytes.NewReader(body), &sr) != nil || len(sr.Hits) == 0 {
		t.Fatalf("search = %d %s", status, body)
	}
	if sr.Hits[0].URI != "mem://@workstation/user/preferences/devbox-tooling" {
		t.Errorf("top hit = %s", sr.Hits[0].URI)
	}

	var shown throughline.RemoteMemory
	h.call("GET", throughline.PathMemory+"?uri="+sr.Hits[0].URI, other, nil, &shown)
	if shown.HostID != hostA || shown.L1 == "" {
		t.Errorf("show = %+v", shown)
	}

	var hosts throughline.HostsResponse
	h.call("GET", throughline.PathHosts, other, nil, &hosts)
	if len(hosts.Hosts) != 1 || hosts.Hosts[0].Hostname != "workstation" {
		t.Errorf("hosts = %+v, want only the other host", hosts)
	}
}

func TestEveryEndpointRequiresToken(t *testing.T) {
	h := newHarness(t)
	h.register(hostA, "workstation")
	for _, ep := range []struct{ method, path string }{
		{"POST", throughline.PathRegister},
		{"POST", throughline.PathManifest},
		{"PUT", throughline.PathMemories},
		{"GET", throughline.PathMemory + "?uri=mem://@workstation/user/a"},
		{"POST", throughline.PathTranscriptManifest},
		{"PUT", throughline.PathTranscripts + sess1},
		{"GET", throughline.PathTranscripts + sess1},
		{"GET", throughline.PathHosts},
		{"POST", throughline.PathSearch},
	} {
		for _, token := range []string{"", "tlh_wrong"} {
			if status, _ := h.do(ep.method, ep.path, token, strings.NewReader("{}")); status != http.StatusUnauthorized {
				t.Errorf("%s %s with token %q = %d, want 401", ep.method, ep.path, token, status)
			}
		}
	}
	// The enrollment token registers and does nothing else.
	if status, _ := h.do("GET", throughline.PathHosts, h.enrollment, nil); status != http.StatusUnauthorized {
		t.Errorf("enrollment token read hosts: %d", status)
	}
}

func TestHealthz(t *testing.T) {
	h := newHarness(t)
	status, body := h.do("GET", throughline.PathHealthz, "", nil)
	if status != http.StatusOK || string(body) != "ok" {
		t.Errorf("healthz = %d %q, want 200 \"ok\"", status, body)
	}
}

func TestWritesGoOnlyToCallerMirror(t *testing.T) {
	h := newHarness(t)
	a := h.register(hostA, "workstation")
	b := h.register(hostB, "laptop")

	memA := throughline.Memory{URI: "mem://user/a", Category: "cases", L0: "alpha memory"}
	h.call("PUT", throughline.PathMemories, a, throughline.MemoryBatch{Memories: []throughline.Memory{memA}}, nil)

	// B overwrites the same URI and sends an empty manifest; neither touches A.
	memB := memA
	memB.L0 = "bravo memory"
	h.call("PUT", throughline.PathMemories, b, throughline.MemoryBatch{Memories: []throughline.Memory{memB}}, nil)
	h.call("POST", throughline.PathManifest, b, throughline.Manifest{}, &throughline.ManifestResponse{})

	var shown throughline.RemoteMemory
	h.call("GET", throughline.PathMemory+"?uri=mem://@workstation/user/a", b, nil, &shown)
	if shown.L0 != "alpha memory" {
		t.Errorf("A's memory = %q after B's writes", shown.L0)
	}
}

func TestSecondUploaderCannotOverwrite(t *testing.T) {
	h := newHarness(t)
	a := h.register(hostA, "workstation")
	b := h.register(hostB, "laptop")
	if status, body := h.do("PUT", throughline.PathTranscripts+sess1, a, strings.NewReader("original")); status != http.StatusNoContent {
		t.Fatalf("first upload = %d %s", status, body)
	}
	if status, _ := h.do("PUT", throughline.PathTranscripts+sess1, b, strings.NewReader("replaced")); status != http.StatusForbidden {
		t.Errorf("second uploader = %d, want 403", status)
	}
	status, body := h.do("GET", throughline.PathTranscripts+sess1, b, nil)
	if status != http.StatusOK || string(body) != "original" {
		t.Errorf("transcript = %d %q", status, body)
	}
}

func TestSessionIDCheckedBeforeFilesystem(t *testing.T) {
	h := newHarness(t)
	a := h.register(hostA, "workstation")
	for _, id := range []string{
		"..%2F..%2Fescape",
		strings.ToUpper(sess1),
		sess1 + ".jsonl",
		"not-a-uuid",
	} {
		if status, _ := h.do("PUT", throughline.PathTranscripts+id, a, strings.NewReader("x")); status != http.StatusBadRequest {
			t.Errorf("PUT %s = %d, want 400", id, status)
		}
		if status, _ := h.do("GET", throughline.PathTranscripts+id, a, nil); status != http.StatusBadRequest {
			t.Errorf("GET %s = %d, want 400", id, status)
		}
	}
	entries, _ := os.ReadDir(h.dir.TranscriptsPath())
	if len(entries) != 0 {
		t.Errorf("rejected uploads left files: %v", entries)
	}
	if _, err := os.Stat(filepath.Join(h.dataDir, "escape")); err == nil {
		t.Error("upload escaped the transcripts directory")
	}
}

// TestBodyLimits checks each endpoint answers 413 for a declared length
// over its limit before reading the body, and for an undeclared body that
// runs past it.
func TestBodyLimits(t *testing.T) {
	h := newHarness(t)
	token := h.register(hostA, "workstation")
	handler := h.srv.Config.Handler

	for _, tc := range []struct {
		method, path string
		limit        int64
	}{
		{"POST", throughline.PathManifest, throughline.MaxManifestBytes},
		{"PUT", throughline.PathMemories, throughline.MaxMemoryBatchBytes},
		{"PUT", throughline.PathTranscripts + sess1, throughline.MaxTranscriptBytes},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader("{}"))
		req.ContentLength = tc.limit + 1
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s %s declared %d = %d, want 413", tc.method, tc.path, tc.limit+1, rec.Code)
		}
	}

	// Undeclared length: the read stops at the limit and the request fails.
	over := io.MultiReader(strings.NewReader(`{"mem://user/a":"`), strings.NewReader(strings.Repeat("a", throughline.MaxManifestBytes)), strings.NewReader(`"}`))
	req, _ := http.NewRequest("POST", h.srv.URL+throughline.PathManifest, over)
	req.ContentLength = -1
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("undeclared oversize manifest = %d, want 413", resp.StatusCode)
	}
}

func TestServerTimeouts(t *testing.T) {
	srv := NewServer("127.0.0.1:0", http.NotFoundHandler())
	if srv.ReadHeaderTimeout != ReadHeaderTimeout || srv.ReadTimeout != ReadTimeout || srv.IdleTimeout != IdleTimeout {
		t.Errorf("timeouts = %v %v %v", srv.ReadHeaderTimeout, srv.ReadTimeout, srv.IdleTimeout)
	}
	if ReadHeaderTimeout.Seconds() != 10 || ReadTimeout.Minutes() != 10 || IdleTimeout.Minutes() != 2 {
		t.Error("timeouts differ from the contract's 10 s, 10 min, 2 min")
	}
}

// TestNoSecretsInLogsOrData runs register, reconcile, upload, and search,
// then checks the logs hold no token and no Authorization value, and the
// data directory holds no host token in plain text.
func TestNoSecretsInLogsOrData(t *testing.T) {
	h := newHarness(t)
	a := h.register(hostA, "workstation")
	b := h.register(hostB, "laptop")
	h.call("POST", throughline.PathManifest, a, throughline.Manifest{}, &throughline.ManifestResponse{})
	h.call("PUT", throughline.PathMemories, a, throughline.MemoryBatch{Memories: []throughline.Memory{
		{URI: "mem://user/a", Category: "cases", L0: "alpha"},
	}}, nil)
	h.do("PUT", throughline.PathTranscripts+sess1, a, strings.NewReader("transcript"))
	h.call("POST", throughline.PathSearch, b, throughline.SearchRequest{Query: "alpha"}, &throughline.SearchResponse{})
	h.do("GET", throughline.PathHosts, "tlh_wrong", nil)

	logs := h.logs.String()
	if !strings.Contains(logs, "path=/v1/search") {
		t.Fatalf("expected request logs, got:\n%s", logs)
	}
	for _, secret := range []string{a, b, h.enrollment, "tlh_wrong", "Authorization", "Bearer"} {
		if strings.Contains(logs, secret) {
			t.Errorf("logs contain %q", secret)
		}
	}

	err := filepath.Walk(h.dataDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, token := range []string{a, b} {
			if bytes.Contains(data, []byte(strings.TrimPrefix(token, "tlh_"))) {
				t.Errorf("%s contains a host token in plain text", path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestTranscriptGoneAfterForget(t *testing.T) {
	h := newHarness(t)
	a := h.register(hostA, "workstation")
	b := h.register(hostB, "laptop")
	if status, body := h.do("PUT", throughline.PathTranscripts+sess1, a, strings.NewReader("original")); status != http.StatusNoContent {
		t.Fatalf("upload = %d %s", status, body)
	}
	if status, _ := h.do("GET", throughline.PathTranscripts+sess1, b, nil); status != http.StatusOK {
		t.Fatalf("GET before forget = %d", status)
	}

	// Forget runs in the admin process, which opens its own handle.
	ctx := context.Background()
	admin, err := mirror.Open(ctx, h.dir.DatabasePath(), h.dir.TranscriptsPath(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if _, err := admin.Forget(ctx, hostA); err != nil {
		t.Fatal(err)
	}

	if status, _ := h.do("GET", throughline.PathTranscripts+sess1, b, nil); status != http.StatusNotFound {
		t.Errorf("GET after forget = %d, want 404", status)
	}
	if status, _ := h.do("PUT", throughline.PathTranscripts+sess1, a, strings.NewReader("again")); status != http.StatusUnauthorized {
		t.Errorf("PUT with the forgotten host's token = %d, want 401", status)
	}
}

func TestOrphanFileNotServed(t *testing.T) {
	h := newHarness(t)
	a := h.register(hostA, "workstation")
	path := filepath.Join(h.dir.TranscriptsPath(), sess1+".jsonl")
	if err := os.WriteFile(path, []byte("orphan"), 0o600); err != nil {
		t.Fatal(err)
	}
	if status, body := h.do("GET", throughline.PathTranscripts+sess1, a, nil); status != http.StatusNotFound {
		t.Errorf("GET of a file with no row = %d %q, want 404", status, body)
	}
}
