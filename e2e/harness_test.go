//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lazypower/continuity/embed"
	_ "modernc.org/sqlite"
)

// binaries holds the two programs under test, built once per run.
type binaries struct {
	continuity, throughline string
}

// build compiles continuity at the version go.mod pins (a tool dependency)
// and throughline from this checkout.
func build(t *testing.T) binaries {
	t.Helper()
	dir := t.TempDir()
	b := binaries{continuity: filepath.Join(dir, "continuity"), throughline: filepath.Join(dir, "throughline")}
	for _, args := range [][]string{
		{"build", "-tags", "noembed", "-o", b.continuity, "github.com/lazypower/continuity/cmd/continuity"},
		{"build", "-o", b.throughline, "github.com/lazypower/throughline/cmd/throughline"},
	} {
		cmd := exec.Command("go", args...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	return b
}

// modelDir returns a model2vec model directory shared across runs, so a
// throughline data directory can be seeded without a download each time.
func modelDir(t *testing.T) string {
	t.Helper()
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(cache, "throughline-e2e", embed.Model2VecModelName)
	if err := embed.EnsureModel2VecFiles(dir); err != nil {
		t.Fatalf("model files: %v", err)
	}
	return dir
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// process is a running server started by the harness.
type process struct {
	cmd    *exec.Cmd
	stderr *bytes.Buffer
	done   chan struct{}
}

func start(t *testing.T, env []string, bin string, args ...string) *process {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = env
	p := &process{cmd: cmd, stderr: &bytes.Buffer{}, done: make(chan struct{})}
	cmd.Stdout = io.Discard
	cmd.Stderr = p.stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", bin, err)
	}
	go func() { _ = cmd.Wait(); close(p.done) }()
	t.Cleanup(p.stop)
	return p
}

// stop sends SIGTERM to the process group and waits, then SIGKILL.
func (p *process) stop() {
	select {
	case <-p.done:
		return
	default:
	}
	_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		<-p.done
	}
}

func waitHealthy(t *testing.T, p *process, url string) {
	t.Helper()
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-p.done:
			t.Fatalf("%s exited before becoming healthy:\n%s", url, p.stderr)
		default:
		}
		if resp, err := client.Get(url); err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s not healthy after 30s:\n%s", url, p.stderr)
}

// baseEnv is the environment every child starts from. It is built from
// scratch, not from os.Environ, so nothing from the developer's shell (a
// Claude Code session id, an API key, a real continuity config) leaks in.
func baseEnv(home string) []string {
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"TMPDIR=" + os.TempDir(),
	}
}

// server is one throughline instance.
type server struct {
	t       *testing.T
	bin     string
	models  string
	dataDir string
	addr    string
	proc    *process
}

func newServer(t *testing.T, bin, models string) *server {
	return &server{t: t, bin: bin, models: models,
		dataDir: filepath.Join(t.TempDir(), "throughline"),
		addr:    fmt.Sprintf("127.0.0.1:%d", freePort(t))}
}

func (s *server) url() string { return "http://" + s.addr }

// start seeds the model files into the data directory, unless they are
// there already, and serves.
func (s *server) start() {
	s.t.Helper()
	models := filepath.Join(s.dataDir, "models")
	if err := os.MkdirAll(models, 0o700); err != nil {
		s.t.Fatal(err)
	}
	if err := os.Chmod(s.dataDir, 0o700); err != nil {
		s.t.Fatal(err)
	}
	link := filepath.Join(models, embed.Model2VecModelName)
	if _, err := os.Lstat(link); errors.Is(err, os.ErrNotExist) {
		if err := os.Symlink(s.models, link); err != nil {
			s.t.Fatal(err)
		}
	}
	s.proc = start(s.t, baseEnv(s.t.TempDir()), s.bin, "serve", "--listen", s.addr, "--data-dir", s.dataDir)
	waitHealthy(s.t, s.proc, s.url()+"/healthz")
}

func (s *server) stop() { s.proc.stop() }

// wipe stops the server and deletes its data directory.
func (s *server) wipe() {
	s.stop()
	if err := os.RemoveAll(s.dataDir); err != nil {
		s.t.Fatal(err)
	}
}

func (s *server) admin(args ...string) string {
	s.t.Helper()
	out, err := s.tryAdmin(args...)
	if err != nil {
		s.t.Fatalf("throughline %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func (s *server) enrollmentToken() string { return strings.TrimSpace(s.admin("token")) }

// host is one continuity instance with its own HOME, database, and port.
type host struct {
	t           *testing.T
	name        string
	bin         string
	home        string
	port        int
	proc        *process
	transcripts string
}

func newHost(t *testing.T, bin, name string) *host {
	h := &host{t: t, name: name, bin: bin, home: filepath.Join(t.TempDir(), name), port: freePort(t)}
	h.transcripts = filepath.Join(h.home, ".claude", "projects", "-work-"+name)
	if err := os.MkdirAll(h.transcripts, 0o700); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *host) url() string { return fmt.Sprintf("http://127.0.0.1:%d", h.port) }

func (h *host) env() []string {
	return append(baseEnv(h.home),
		"CONTINUITY_DB="+h.dbPath(),
		"CONTINUITY_PORT="+strconv.Itoa(h.port),
		"CONTINUITY_BIND=127.0.0.1",
		"CONTINUITY_URL="+h.url(),
		"CONTINUITY_EMBEDDER=tfidf",
		"CONTINUITY_OBSERVATION_RETENTION_DAYS=off",
	)
}

func (h *host) dbPath() string { return filepath.Join(h.home, ".continuity", "continuity.db") }

func (h *host) start() {
	h.t.Helper()
	if err := os.MkdirAll(filepath.Dir(h.dbPath()), 0o700); err != nil {
		h.t.Fatal(err)
	}
	h.proc = start(h.t, h.env(), h.bin, "serve")
	waitHealthy(h.t, h.proc, h.url()+"/api/health")
}

func (h *host) stop() { h.proc.stop() }

// wipe stops the host and deletes everything continuity keeps under HOME,
// config included, leaving transcripts in place.
func (h *host) wipe() {
	h.stop()
	if err := os.RemoveAll(filepath.Join(h.home, ".continuity")); err != nil {
		h.t.Fatal(err)
	}
}

// cli runs the continuity CLI and fails the test on a non-zero exit.
func (h *host) cli(args ...string) string {
	h.t.Helper()
	out, err := h.tryCLI(args...)
	if err != nil {
		h.t.Fatalf("%s: continuity %s: %v\n%s", h.name, strings.Join(args, " "), err, out)
	}
	return out
}

func (h *host) tryCLI(args ...string) (string, error) {
	cmd := exec.Command(h.bin, args...)
	cmd.Env = h.env()
	out, err := cmd.CombinedOutput()
	return string(out), err
}

var memURI = regexp.MustCompile(`mem://\S+`)

// remember stores a memory through the CLI and returns its URI.
func (h *host) remember(category, name, summary, session string) string {
	h.t.Helper()
	args := []string{"remember", "-c", category, "-n", name, "-s", summary, "-b", summary + " (body)"}
	if session != "" {
		args = append(args, "--session", session)
	}
	uri := memURI.FindString(h.cli(args...))
	if uri == "" {
		h.t.Fatalf("%s: remember printed no URI", h.name)
	}
	return uri
}

// writeTranscript puts a session transcript where Claude Code would.
func (h *host) writeTranscript(session, body string) string {
	h.t.Helper()
	path := filepath.Join(h.transcripts, session+".jsonl")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		h.t.Fatal(err)
	}
	return path
}

func (h *host) register(s *server) string {
	h.t.Helper()
	return h.cli("register", "throughline", s.url(), s.enrollmentToken(), "--hostname", h.name)
}

// hardDelete removes a memory the way continuity's GC does, with no
// retraction marker, while serve keeps running.
func (h *host) hardDelete(uri string) {
	h.t.Helper()
	db, err := sql.Open("sqlite", h.dbPath()+"?_pragma=busy_timeout(5000)")
	if err != nil {
		h.t.Fatal(err)
	}
	defer db.Close()
	var id int64
	if err := db.QueryRow("SELECT id FROM mem_nodes WHERE uri = ?", uri).Scan(&id); err != nil {
		h.t.Fatalf("find %s: %v", uri, err)
	}
	for _, q := range []string{"DELETE FROM mem_vectors WHERE node_id = ?", "DELETE FROM mem_nodes WHERE id = ?"} {
		if _, err := db.Exec(q, id); err != nil {
			h.t.Fatalf("%s: %v", q, err)
		}
	}
}

// searchResult is continuity's /api/search response, as far as the
// harness reads it.
type searchResult struct {
	Results []struct {
		URI string `json:"uri"`
	} `json:"results"`
	Remote *struct {
		Status string `json:"status"`
		Hosts  []struct {
			Hostname string `json:"hostname"`
		} `json:"hosts"`
		Results []struct {
			URI      string `json:"uri"`
			HostID   string `json:"host_id"`
			Hostname string `json:"hostname"`
		} `json:"results"`
	} `json:"remote"`
}

func (r searchResult) remoteURIs() []string {
	if r.Remote == nil {
		return nil
	}
	var uris []string
	for _, hit := range r.Remote.Results {
		uris = append(uris, hit.URI)
	}
	return uris
}

func (h *host) search(query string) searchResult {
	h.t.Helper()
	var out searchResult
	h.getJSON("/api/search?limit=20&q="+url.QueryEscape(query), &out)
	return out
}

// throughlineStatus is continuity's /api/throughline response.
type throughlineStatus struct {
	Registered  bool   `json:"registered"`
	HostsStatus string `json:"hosts_status"`
}

func (h *host) status() throughlineStatus {
	h.t.Helper()
	var out throughlineStatus
	h.getJSON("/api/throughline", &out)
	return out
}

// reconcile asks serve to reconcile now, as register and session end do.
func (h *host) reconcile() int {
	h.t.Helper()
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, h.url()+"/api/throughline/reconcile", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func (h *host) getJSON(path string, out any) {
	h.t.Helper()
	resp, err := http.Get(h.url() + path)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		h.t.Fatalf("%s: GET %s = %d: %s", h.name, path, resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, out); err != nil {
		h.t.Fatalf("%s: GET %s: %v: %s", h.name, path, err, body)
	}
}

// eventually polls check for up to 30 seconds.
func eventually(t *testing.T, what string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func contains(uris []string, want string) bool {
	for _, u := range uris {
		if u == want {
			return true
		}
	}
	return false
}

func (s *server) tryAdmin(args ...string) (string, error) {
	out, err := exec.Command(s.bin, append([]string{args[0], "--data-dir", s.dataDir}, args[1:]...)...).CombinedOutput()
	return string(out), err
}

// tryAdminTrailing puts --data-dir after the positional arguments.
func (s *server) tryAdminTrailing(args ...string) (string, error) {
	out, err := exec.Command(s.bin, append(args, "--data-dir", s.dataDir)...).CombinedOutput()
	return string(out), err
}

// callWithToken returns the status of an authenticated read made with token.
func (s *server) callWithToken(token string) int {
	s.t.Helper()
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, s.url()+"/v1/hosts", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// hostID reads the host_id continuity created at registration.
func (h *host) hostID() string {
	h.t.Helper()
	db, err := sql.Open("sqlite", h.dbPath()+"?_pragma=busy_timeout(5000)")
	if err != nil {
		h.t.Fatal(err)
	}
	defer db.Close()
	var id string
	if err := db.QueryRow("SELECT value FROM mem_meta WHERE key = 'host_id'").Scan(&id); err != nil {
		h.t.Fatalf("%s host_id: %v", h.name, err)
	}
	return id
}

var configToken = regexp.MustCompile(`(?m)^token\s*=\s*"([^"]+)"`)

// apiToken reads the host API token from continuity's config.
func (h *host) apiToken() string {
	h.t.Helper()
	b, err := os.ReadFile(filepath.Join(h.home, ".continuity", "config.toml"))
	if err != nil {
		h.t.Fatal(err)
	}
	m := configToken.FindSubmatch(b)
	if m == nil {
		h.t.Fatalf("%s: no token in config", h.name)
	}
	return string(m[1])
}
