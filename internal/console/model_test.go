package console

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/lazypower/continuity/throughline"
	"github.com/lazypower/throughline/internal/mirror"
)

var now = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

type fakeStore struct {
	hosts    []mirror.Host
	revoked  []string
	forgot   []string
	searched string
}

func (f *fakeStore) Hosts(context.Context) ([]mirror.Host, error) { return f.hosts, nil }

func (f *fakeStore) HostDetail(_ context.Context, hostID string, _ int) (mirror.HostDetail, error) {
	return mirror.HostDetail{
		Categories:      []mirror.CategoryCount{{Category: "patterns", Count: 2}},
		Transcripts:     3,
		TranscriptBytes: 5 << 20,
		Recent: []throughline.Memory{{URI: "mem://user/a", Category: "patterns",
			L0: "recent memory of " + hostID[:8], UpdatedAt: now.Add(-time.Hour)}},
	}, nil
}

func (f *fakeStore) Revoke(_ context.Context, sel string) (mirror.Host, error) {
	f.revoked = append(f.revoked, sel)
	for i := range f.hosts {
		if f.hosts[i].HostID == sel {
			f.hosts[i].Revoked = true
			return f.hosts[i], nil
		}
	}
	return mirror.Host{}, mirror.ErrNotFound
}

func (f *fakeStore) Forget(_ context.Context, sel string) (mirror.Host, error) {
	f.forgot = append(f.forgot, sel)
	for i, h := range f.hosts {
		if h.HostID == sel {
			f.hosts = append(f.hosts[:i], f.hosts[i+1:]...)
			return h, nil
		}
	}
	return mirror.Host{}, mirror.ErrNotFound
}

func (f *fakeStore) Search(_ context.Context, caller, query string, _ int) (throughline.SearchResponse, error) {
	if caller != "" {
		return throughline.SearchResponse{}, errors.New("console searched as a host")
	}
	f.searched = query
	return throughline.SearchResponse{Hits: []throughline.Hit{
		{URI: "mem://@workstation/user/a", Category: "patterns", L0: "first hit", Score: 0.8},
		{URI: "mem://@laptop/user/b", Category: "events", L0: "second hit", Score: 0.5},
	}}, nil
}

func (f *fakeStore) Show(_ context.Context, uri string) (throughline.RemoteMemory, error) {
	return throughline.RemoteMemory{
		Host:   throughline.Host{Hostname: "laptop", LastSeen: now},
		Memory: throughline.Memory{URI: uri, Category: "events", L0: "second hit", L1: "the body of the second hit"},
	}, nil
}

type fakeEnrollment struct{ token string }

func (f *fakeEnrollment) EnrollmentToken() (string, error) { return f.token, nil }
func (f *fakeEnrollment) RotateEnrollment() error          { f.token += "x"; return nil }

func newTestModel(t *testing.T, searchable bool) (*model, *fakeStore, *fakeEnrollment) {
	t.Helper()
	store := &fakeStore{hosts: []mirror.Host{
		{HostID: "3f2b8c1e-9a4d-4e6f-8b21-7c5d0e9f1a23", Hostname: "workstation", Label: "workstation",
			RegisteredAt: now.Add(-72 * time.Hour), LastSeen: now.Add(-5 * time.Minute), Memories: 865, Transcripts: 12},
		{HostID: "a71c04d2-5e8b-4f39-9c62-1d8e7b3a5f40", Hostname: "laptop", Label: "laptop",
			RegisteredAt: now.Add(-48 * time.Hour), LastSeen: now.Add(-3 * time.Hour), Memories: 12},
	}}
	enrollment := &fakeEnrollment{token: "tle_secret"}
	m := newModel(context.Background(), store, enrollment, "/data", searchable)
	m.now = func() time.Time { return now }
	m.width, m.height = 100, 30
	m.refresh()
	return m, store, enrollment
}

func screen(m *model) string { return strings.Join(m.render(), "\n") }

func press(m *model, keys ...string) {
	for _, k := range keys {
		m.key(k)
	}
}

func TestRenderFitsTheTerminal(t *testing.T) {
	m, _, _ := newTestModel(t, true)
	for _, size := range [][2]int{{100, 30}, {40, 10}, {20, 4}} {
		m.width, m.height = size[0], size[1]
		lines := m.render()
		if len(lines) != size[1] {
			t.Errorf("%dx%d: %d lines", size[0], size[1], len(lines))
		}
		for _, l := range lines {
			if w := utf8.RuneCountInString(stripANSI(l)); w > size[0] {
				t.Errorf("%dx%d: line is %d wide: %q", size[0], size[1], w, l)
			}
		}
	}
}

func TestHostsView(t *testing.T) {
	m, _, _ := newTestModel(t, true)
	s := screen(m)
	for _, want := range []string{"workstation", "laptop", "5m ago", "3h ago", "865", "3f2b8c1e",
		"patterns 2", "transcripts 3 · 5 MB", "recent memory of 3f2b8c1e", "enrollment token hidden"} {
		if !strings.Contains(s, want) {
			t.Errorf("hosts view lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "tle_secret") {
		t.Error("token shown before t")
	}

	press(m, keyDown)
	if s := screen(m); !strings.Contains(s, "recent memory of a71c04d2") {
		t.Errorf("detail did not follow the selection:\n%s", s)
	}
	press(m, keyDown, keyDown)
	if m.selected != 1 {
		t.Errorf("selection ran past the last host: %d", m.selected)
	}
}

func TestRevokeAsksFirst(t *testing.T) {
	m, store, _ := newTestModel(t, true)
	press(m, "r")
	if !strings.Contains(screen(m), "Revoke workstation? Its token stops working; its mirror stays searchable until you forget it.") {
		t.Fatalf("no confirmation:\n%s", screen(m))
	}
	press(m, "n")
	if len(store.revoked) != 0 || !strings.Contains(screen(m), "Cancelled.") {
		t.Fatal("revoke ran without y")
	}
	press(m, "r", "y")
	if len(store.revoked) != 1 || store.revoked[0] != store.hosts[0].HostID {
		t.Fatalf("revoked %v", store.revoked)
	}
	if s := screen(m); !strings.Contains(s, "revoked") || !strings.Contains(s, "Revoked workstation") {
		t.Errorf("after revoke:\n%s", s)
	}
	press(m, "r")
	if m.confirm != nil || !strings.Contains(screen(m), "already revoked") {
		t.Error("offered to revoke a revoked host")
	}
}

func TestForgetSaysItCannotBeUndone(t *testing.T) {
	m, store, _ := newTestModel(t, true)
	press(m, "f")
	if s := screen(m); !strings.Contains(s, "Forget workstation, 865 memories and 12 transcripts? This can't be undone.") {
		t.Fatalf("forget prompt:\n%s", s)
	}
	press(m, "y")
	if len(store.forgot) != 1 || len(store.hosts) != 1 {
		t.Fatalf("forgot %v, hosts left %d", store.forgot, len(store.hosts))
	}
	if s := screen(m); !strings.Contains(s, "Forgot workstation, 865 memories and 12 transcripts.") {
		t.Errorf("forget notice:\n%s", s)
	}
	if s := stripANSI(screen(m)); strings.Contains(s, "▸ workstation") || strings.Contains(s, "  workstation  3f2b") || !strings.Contains(s, "▸ laptop") {
		t.Errorf("after forget:\n%s", s)
	}
}

func TestTokenAndRotation(t *testing.T) {
	m, _, enrollment := newTestModel(t, true)
	press(m, "t")
	if !strings.Contains(screen(m), "tle_secret") {
		t.Fatal("t did not show the token")
	}
	press(m, "R", "y")
	if enrollment.token != "tle_secretx" || !strings.Contains(screen(m), "tle_secretx") {
		t.Errorf("rotation: token %q, screen:\n%s", enrollment.token, screen(m))
	}
	press(m, "t")
	if strings.Contains(screen(m), "tle_") {
		t.Error("second t did not hide the token")
	}
}

func TestSearchAndOpen(t *testing.T) {
	m, store, _ := newTestModel(t, true)
	press(m, "/", "p", "o", "o", "x", keyBackspace, "l", keyEnter)
	if store.searched != "pool" {
		t.Fatalf("searched %q", store.searched)
	}
	if s := screen(m); !strings.Contains(s, "workstation") || !strings.Contains(s, "first hit") || !strings.Contains(s, "0.80") {
		t.Errorf("results:\n%s", s)
	}
	press(m, keyDown, keyEnter)
	if s := screen(m); !strings.Contains(s, "mem://@laptop/user/b") || !strings.Contains(s, "the body of the second hit") {
		t.Errorf("memory view:\n%s", s)
	}
	press(m, keyEsc, keyEsc)
	if m.view != viewHosts {
		t.Errorf("esc twice left view %d", m.view)
	}
}

func TestSearchWithoutModel(t *testing.T) {
	m, _, _ := newTestModel(t, false)
	press(m, "/")
	if m.view != viewHosts || !strings.Contains(screen(m), "embedding model") {
		t.Errorf("search without a model:\n%s", screen(m))
	}
}

func TestNoHosts(t *testing.T) {
	m, store, _ := newTestModel(t, true)
	store.hosts = nil
	m.refresh()
	press(m, "r", "f", keyDown)
	if m.confirm != nil {
		t.Error("offered an action with no hosts")
	}
	if !strings.Contains(screen(m), "No hosts registered") {
		t.Errorf("empty view:\n%s", screen(m))
	}
}

func TestQuitKeys(t *testing.T) {
	m, _, _ := newTestModel(t, true)
	if !m.key("q") {
		t.Error("q did not quit")
	}
	press(m, "/")
	if m.key("q") {
		t.Error("q quit while typing a query")
	}
	if !m.key(keyCtrlC) {
		t.Error("ctrl-c did not quit")
	}
}

func TestDecodeKeys(t *testing.T) {
	got := decodeKeys([]byte("\x1b[A\x1b[Bj\r\x7f\x03\x1b\x1b[1;5Cé"))
	want := []string{keyUp, keyDown, "j", keyEnter, keyBackspace, keyCtrlC, keyEsc, "é"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("decodeKeys = %q, want %q", got, want)
	}
}

func stripANSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b {
			for i < len(s) && (s[i] < 0x40 || s[i] > 0x7e || s[i] == '[') {
				i++
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
