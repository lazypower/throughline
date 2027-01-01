// Package console is the admin console: a full-screen terminal view over the
// data directory, per ADR-007. The model here holds the screen's state and
// renders it as plain lines; console.go owns the terminal.
package console

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lazypower/continuity/throughline"
	"github.com/lazypower/throughline/internal/mirror"
)

// Store is the slice of the mirror the console reads and acts on. The admin
// commands call the same methods.
type Store interface {
	Hosts(ctx context.Context) ([]mirror.Host, error)
	HostDetail(ctx context.Context, hostID string, recent int) (mirror.HostDetail, error)
	Revoke(ctx context.Context, selector string) (mirror.Host, error)
	Forget(ctx context.Context, selector string) (mirror.Host, error)
	Search(ctx context.Context, callerID, query string, limit int) (throughline.SearchResponse, error)
	Show(ctx context.Context, qualifiedURI string) (throughline.RemoteMemory, error)
}

// Enrollment reads and replaces the enrollment token.
type Enrollment interface {
	EnrollmentToken() (string, error)
	RotateEnrollment() error
}

type view int

const (
	viewHosts view = iota
	viewQuery
	viewResults
	viewMemory
)

// pending is an action waiting for y.
type pending struct {
	prompt string
	run    func() (string, error)
}

type model struct {
	ctx        context.Context
	store      Store
	enrollment Enrollment
	dataDir    string
	searchable bool
	now        func() time.Time

	width, height int
	view          view
	confirm       *pending
	notice        string
	failed        bool

	hosts     []mirror.Host
	selected  int
	detail    mirror.HostDetail
	refreshed time.Time
	token     string // non-empty while shown

	query    string
	results  []throughline.Hit
	resultAt int
	memory   throughline.RemoteMemory
	scroll   int
}

func newModel(ctx context.Context, store Store, enrollment Enrollment, dataDir string, searchable bool) *model {
	return &model{ctx: ctx, store: store, enrollment: enrollment, dataDir: dataDir, searchable: searchable,
		now: time.Now, width: 80, height: 24}
}

const recentMemories = 8

// refresh reloads the hosts and the selected host's detail, keeping the
// selection on the same host when it still exists.
func (m *model) refresh() {
	var keep string
	if h, ok := m.current(); ok {
		keep = h.HostID
	}
	hosts, err := m.store.Hosts(m.ctx)
	if err != nil {
		m.fail(err)
		return
	}
	m.hosts, m.selected = hosts, 0
	for i, h := range hosts {
		if h.HostID == keep {
			m.selected = i
		}
	}
	m.detail = mirror.HostDetail{}
	if h, ok := m.current(); ok {
		if m.detail, err = m.store.HostDetail(m.ctx, h.HostID, recentMemories); err != nil {
			m.fail(err)
			return
		}
	}
	m.refreshed = m.now()
}

func (m *model) current() (mirror.Host, bool) {
	if m.selected < 0 || m.selected >= len(m.hosts) {
		return mirror.Host{}, false
	}
	return m.hosts[m.selected], true
}

func (m *model) fail(err error) { m.notice, m.failed = err.Error(), true }
func (m *model) say(s string)   { m.notice, m.failed = s, false }

// key handles one keypress and reports whether the console should exit.
func (m *model) key(k string) (quit bool) {
	if k == keyCtrlC {
		return true
	}
	if m.confirm != nil {
		p := m.confirm
		m.confirm = nil
		if k != "y" {
			m.say("Cancelled.")
			return false
		}
		if msg, err := p.run(); err != nil {
			m.fail(err)
		} else {
			m.say(msg)
		}
		m.refresh()
		return false
	}

	switch m.view {
	case viewHosts:
		return m.hostsKey(k)
	case viewQuery:
		m.queryKey(k)
	case viewResults:
		m.resultsKey(k)
	case viewMemory:
		m.memoryKey(k)
	}
	return false
}

func (m *model) hostsKey(k string) bool {
	h, ok := m.current()
	switch k {
	case "q":
		return true
	case keyUp, "k":
		if m.selected > 0 {
			m.selected--
			m.refresh()
		}
	case keyDown, "j":
		if m.selected < len(m.hosts)-1 {
			m.selected++
			m.refresh()
		}
	case "r":
		if !ok {
			return false
		}
		if h.Revoked {
			m.say(h.Label + "'s token is already revoked.")
			return false
		}
		m.ask(fmt.Sprintf("Revoke %s? Its token stops working; its mirror stays searchable until you forget it. y/N", h.Label), func() (string, error) {
			got, err := m.store.Revoke(m.ctx, h.HostID)
			return "Revoked " + got.Label + ". It can register again with the enrollment token.", err
		})
	case "f":
		if !ok {
			return false
		}
		m.ask(fmt.Sprintf("Forget %s, %s and %s? This can't be undone. y/N", h.Label, memories(h.Memories), transcripts(h.Transcripts)), func() (string, error) {
			got, err := m.store.Forget(m.ctx, h.HostID)
			return fmt.Sprintf("Forgot %s, %s and %s.", got.Label, memories(got.Memories), transcripts(got.Transcripts)), err
		})
	case "t":
		if m.token != "" {
			m.token = ""
			return false
		}
		token, err := m.enrollment.EnrollmentToken()
		if err != nil {
			m.fail(err)
			return false
		}
		m.token = token
	case "R":
		m.ask("Replace the enrollment token? Registered hosts keep working; new registrations need the new one. y/N", func() (string, error) {
			if err := m.enrollment.RotateEnrollment(); err != nil {
				return "", err
			}
			if m.token != "" {
				m.token, _ = m.enrollment.EnrollmentToken()
			}
			return "Enrollment token replaced.", nil
		})
	case "/":
		m.startQuery()
	}
	return false
}

func (m *model) ask(prompt string, run func() (string, error)) {
	m.confirm = &pending{prompt: prompt, run: run}
	m.notice = ""
}

func (m *model) startQuery() {
	if !m.searchable {
		m.fail(fmt.Errorf("search needs the embedding model in %s/models; run serve once to fetch it", m.dataDir))
		return
	}
	m.view, m.query, m.notice = viewQuery, "", ""
}

func (m *model) queryKey(k string) {
	switch k {
	case keyEsc:
		m.view = viewHosts
	case keyBackspace:
		if r := []rune(m.query); len(r) > 0 {
			m.query = string(r[:len(r)-1])
		}
	case keyEnter:
		if strings.TrimSpace(m.query) == "" {
			return
		}
		resp, err := m.store.Search(m.ctx, "", m.query, 50)
		if err != nil {
			m.fail(err)
			return
		}
		m.results, m.resultAt, m.view = resp.Hits, 0, viewResults
	default:
		if utf8.RuneCountInString(k) == 1 && k >= " " {
			m.query += k
		}
	}
}

func (m *model) resultsKey(k string) {
	switch k {
	case keyEsc, "q":
		m.view = viewHosts
	case "/":
		m.startQuery()
	case keyUp, "k":
		if m.resultAt > 0 {
			m.resultAt--
		}
	case keyDown, "j":
		if m.resultAt < len(m.results)-1 {
			m.resultAt++
		}
	case keyEnter:
		if len(m.results) == 0 {
			return
		}
		mem, err := m.store.Show(m.ctx, m.results[m.resultAt].URI)
		if err != nil {
			m.fail(err)
			return
		}
		m.memory, m.scroll, m.view = mem, 0, viewMemory
	}
}

func (m *model) memoryKey(k string) {
	switch k {
	case keyEsc, "q":
		m.view = viewResults
	case keyUp, "k":
		if m.scroll > 0 {
			m.scroll--
		}
	case keyDown, "j":
		m.scroll++
	}
}

// Rendering. Every line is plain text clipped to the width; style wraps a
// whole line, so clipping never cuts an escape sequence.

type line struct {
	text  string
	style string
}

const (
	styleBold    = "\x1b[1m"
	styleDim     = "\x1b[2m"
	styleReverse = "\x1b[7m"
	styleError   = "\x1b[1;31m"
	styleReset   = "\x1b[0m"
)

// render returns exactly m.height lines, each at most m.width columns.
func (m *model) render() []string {
	var body []line
	switch m.view {
	case viewHosts:
		body = m.renderHosts()
	case viewQuery, viewResults:
		body = m.renderResults()
	case viewMemory:
		body = m.renderMemory()
	}

	title := "throughline console  " + m.dataDir
	if !m.refreshed.IsZero() {
		title = pad(title, m.width-10) + " " + m.refreshed.Format(time.TimeOnly)
	}
	top := []line{{title, styleBold}, {}}

	var bottom []line
	switch {
	case m.confirm != nil:
		bottom = append(bottom, line{m.confirm.prompt, styleBold})
	case m.notice != "" && m.failed:
		bottom = append(bottom, line{m.notice, styleError})
	default:
		bottom = append(bottom, line{text: m.notice})
	}
	bottom = append(bottom, line{m.help(), styleDim})

	room := m.height - len(top) - len(bottom)
	if room < 0 {
		room = 0
	}
	if len(body) > room {
		body = body[:room]
	}
	for len(body) < room {
		body = append(body, line{})
	}

	var out []string
	for _, l := range append(append(top, body...), bottom...) {
		text := clip(l.text, m.width)
		if l.style != "" && text != "" {
			text = l.style + text + styleReset
		}
		out = append(out, text)
	}
	return out
}

func (m *model) help() string {
	switch {
	case m.confirm != nil:
		return "y confirm  any other key cancels"
	case m.view == viewHosts:
		return "↑↓ select  / search  r revoke  f forget  t token  R rotate enrollment  q quit"
	case m.view == viewQuery:
		return "type a query  enter search  esc back"
	case m.view == viewResults:
		return "↑↓ select  enter open  / new search  esc back"
	default:
		return "↑↓ scroll  esc back"
	}
}

func (m *model) renderHosts() []line {
	if len(m.hosts) == 0 {
		return []line{{text: "No hosts registered. Print the enrollment token with t and run on each host:"},
			{text: "  continuity register throughline <url> <enrollment-token>"}, {}, m.tokenLine()}
	}
	labelWidth := 4
	for _, h := range m.hosts {
		labelWidth = max(labelWidth, utf8.RuneCountInString(h.Label))
	}
	labelWidth = min(labelWidth, 28)
	row := func(label, id, seen, memories, token string) string {
		return fmt.Sprintf("  %s  %-8s  %-10s  %8s  %s", pad(label, labelWidth), id, seen, memories, token)
	}

	out := []line{{row("HOST", "HOST_ID", "LAST SEEN", "MEMORIES", "TOKEN"), styleDim}}
	for i, h := range m.hosts {
		token, style := "active", ""
		if h.Revoked {
			token, style = "revoked", styleDim
		}
		text := row(h.Label, h.HostID[:8], ago(m.now(), h.LastSeen), fmt.Sprint(h.Memories), token)
		if i == m.selected {
			text, style = "▸"+text[1:], styleReverse
		}
		out = append(out, line{text, style})
	}
	out = append(out, line{})

	h, _ := m.current()
	out = append(out,
		line{h.Hostname + "  " + h.HostID, styleBold},
		line{text: fmt.Sprintf("registered %s · last seen %s (%s)",
			h.RegisteredAt.Local().Format("2006-01-02 15:04"), ago(m.now(), h.LastSeen), h.LastSeen.Local().Format(time.DateTime))},
	)
	for i, l := range wrap(categories(h.Memories, m.detail.Categories), max(m.width-11, 20)) {
		label := "           "
		if i == 0 {
			label = "memories   "
		}
		out = append(out, line{text: label + l})
	}
	out = append(out,
		line{text: fmt.Sprintf("transcripts %d · %s", m.detail.Transcripts, bytes(m.detail.TranscriptBytes))},
		line{},
	)
	if len(m.detail.Recent) > 0 {
		out = append(out, line{"recent", styleDim})
	}
	for _, mem := range m.detail.Recent {
		out = append(out, line{text: fmt.Sprintf("  %s  %-11s %s", mem.UpdatedAt.Local().Format(time.DateOnly), mem.Category, oneLine(mem.L0))})
	}
	return append(out, line{}, m.tokenLine())
}

func (m *model) tokenLine() line {
	if m.token == "" {
		return line{"enrollment token hidden (t shows it)", styleDim}
	}
	return line{text: "enrollment token  " + m.token}
}

func (m *model) renderResults() []line {
	out := []line{{text: "search all mirrors: " + m.query + cursor(m.view == viewQuery)}, {}}
	if m.view == viewQuery {
		return out
	}
	if len(m.results) == 0 {
		return append(out, line{text: "No matches."})
	}
	// Keep the selection on screen.
	room := max(m.height-6, 1)
	first := max(0, m.resultAt-room+1)
	for i := first; i < len(m.results); i++ {
		hit := m.results[i]
		label, _, _ := throughline.ParseQualifiedURI(hit.URI)
		text := fmt.Sprintf("  %.2f  %-14s %-11s %s", hit.Score, clip(label, 14), hit.Category, oneLine(hit.L0))
		style := ""
		if i == m.resultAt {
			text, style = "▸"+text[1:], styleReverse
		}
		out = append(out, line{text, style})
	}
	return out
}

func (m *model) renderMemory() []line {
	mem := m.memory
	out := []line{
		{mem.URI, styleBold},
		{text: fmt.Sprintf("%s · updated %s · host %s last seen %s", mem.Category,
			mem.UpdatedAt.Local().Format("2006-01-02 15:04"), mem.Hostname, ago(m.now(), mem.LastSeen))},
	}
	if mem.SourceSession != "" {
		out = append(out, line{text: "session " + mem.SourceSession})
	}
	out = append(out, line{})
	var text []line
	for _, section := range []struct{ name, body string }{{"summary", mem.L0}, {"body", mem.L1}, {"detail", mem.L2}} {
		if section.body == "" {
			continue
		}
		text = append(text, line{section.name, styleDim})
		for _, l := range wrap(section.body, max(m.width-2, 20)) {
			text = append(text, line{text: "  " + l})
		}
		text = append(text, line{})
	}
	m.scroll = min(m.scroll, max(len(text)-1, 0))
	return append(out, text[m.scroll:]...)
}

func cursor(on bool) string {
	if on {
		return "█"
	}
	return ""
}

// ago is a short relative time: "just now", "4m ago", "3h ago", "2d ago".
func ago(now, t time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

func categories(total int, counts []mirror.CategoryCount) string {
	parts := []string{fmt.Sprint(total)}
	for _, c := range counts {
		parts = append(parts, fmt.Sprintf("%s %d", c.Category, c.Count))
	}
	return strings.Join(parts, " · ")
}

func bytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.0f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// clip cuts s to width columns, counting one column per rune.
func clip(s string, width int) string {
	if width <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= width {
		return s
	}
	return string(r[:width-1]) + "…"
}

func pad(s string, width int) string {
	s = clip(s, width)
	return s + strings.Repeat(" ", max(width-utf8.RuneCountInString(s), 0))
}

// wrap breaks text into lines of at most width runes, on spaces where it can.
func wrap(text string, width int) []string {
	var out []string
	for _, para := range strings.Split(text, "\n") {
		cur := ""
		for _, word := range strings.Fields(para) {
			for utf8.RuneCountInString(word) > width {
				r := []rune(word)
				if cur != "" {
					out, cur = append(out, cur), ""
				}
				out, word = append(out, string(r[:width])), string(r[width:])
			}
			switch {
			case cur == "":
				cur = word
			case utf8.RuneCountInString(cur)+1+utf8.RuneCountInString(word) <= width:
				cur += " " + word
			default:
				out, cur = append(out, cur), word
			}
		}
		out = append(out, cur)
	}
	return out
}

// transcripts is "1 transcript" or "n transcripts".
func transcripts(n int) string {
	if n == 1 {
		return "1 transcript"
	}
	return fmt.Sprintf("%d transcripts", n)
}

// memories is "1 memory" or "n memories".
func memories(n int) string {
	if n == 1 {
		return "1 memory"
	}
	return fmt.Sprintf("%d memories", n)
}
