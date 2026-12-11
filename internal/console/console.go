package console

import (
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/term"
)

// refreshInterval is how often the console rereads the data directory, so
// hosts reconciling through a running serve show up without a keypress.
const refreshInterval = 2 * time.Second

// Run takes over the terminal until the user quits or ctx ends. It refuses
// to start unless in and out are both terminals.
func Run(ctx context.Context, store Store, enrollment Enrollment, dataDir string, searchable bool, in, out *os.File) error {
	if !term.IsTerminal(int(in.Fd())) || !term.IsTerminal(int(out.Fd())) {
		return errors.New("console needs a terminal; use status, revoke, forget, token, and rotate-enrollment in scripts")
	}
	state, err := term.MakeRaw(int(in.Fd()))
	if err != nil {
		return err
	}
	defer func() { _ = term.Restore(int(in.Fd()), state) }()

	// Alternate screen, hidden cursor; undone on the way out.
	_, _ = io.WriteString(out, "\x1b[?1049h\x1b[?25l")
	defer func() { _, _ = io.WriteString(out, "\x1b[?25h\x1b[?1049l") }()

	keys := make(chan string, 16)
	go readKeys(in, keys)
	resize := make(chan os.Signal, 1)
	signal.Notify(resize, syscall.SIGWINCH)
	defer signal.Stop(resize)
	tick := time.NewTicker(refreshInterval)
	defer tick.Stop()

	m := newModel(ctx, store, enrollment, dataDir, searchable)
	m.refresh()
	for {
		if w, h, err := term.GetSize(int(out.Fd())); err == nil {
			m.width, m.height = w, h
		}
		draw(out, m.render())
		select {
		case <-ctx.Done():
			return nil
		case k, ok := <-keys:
			if !ok || m.key(k) {
				return nil
			}
		case <-tick.C:
			if m.view == viewHosts && m.confirm == nil {
				m.refresh()
			}
		case <-resize:
		}
	}
}

// draw writes a whole frame inside a synchronized update, so the terminal
// shows it at once instead of line by line, and rewrites each row in place
// rather than clearing the screen first.
func draw(w io.Writer, lines []string) {
	var b strings.Builder
	b.WriteString("\x1b[?2026h\x1b[H")
	for i, l := range lines {
		if i > 0 {
			b.WriteString("\r\n")
		}
		b.WriteString(l)
		b.WriteString("\x1b[K")
	}
	b.WriteString("\x1b[J\x1b[?2026l")
	_, _ = io.WriteString(w, b.String())
}

// Keys the model understands besides single printable characters.
const (
	keyUp        = "up"
	keyDown      = "down"
	keyEnter     = "enter"
	keyEsc       = "esc"
	keyBackspace = "backspace"
	keyCtrlC     = "ctrl-c"
)

func readKeys(in io.Reader, keys chan<- string) {
	defer close(keys)
	buf := make([]byte, 256)
	for {
		n, err := in.Read(buf)
		if err != nil {
			return
		}
		for _, k := range decodeKeys(buf[:n]) {
			keys <- k
		}
	}
}

// decodeKeys turns one read from a raw terminal into keys. Escape sequences
// it does not know are dropped whole.
func decodeKeys(b []byte) []string {
	var out []string
	for len(b) > 0 {
		switch {
		case b[0] == 0x1b && len(b) >= 3 && (b[1] == '[' || b[1] == 'O'):
			end := 2
			for end < len(b) && (b[end] < 0x40 || b[end] > 0x7e) {
				end++
			}
			if end < len(b) {
				switch b[end] {
				case 'A':
					out = append(out, keyUp)
				case 'B':
					out = append(out, keyDown)
				}
				end++
			}
			b = b[end:]
		case b[0] == 0x1b:
			out, b = append(out, keyEsc), b[1:]
		case b[0] == 0x03:
			out, b = append(out, keyCtrlC), b[1:]
		case b[0] == '\r' || b[0] == '\n':
			out, b = append(out, keyEnter), b[1:]
		case b[0] == 0x7f || b[0] == 0x08:
			out, b = append(out, keyBackspace), b[1:]
		case b[0] < 0x20:
			b = b[1:]
		default:
			r, size := utf8.DecodeRune(b)
			out, b = append(out, string(r)), b[size:]
		}
	}
	return out
}
