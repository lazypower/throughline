// Command throughline serves cross-host, read-only memory search for
// continuity, and administers its data directory.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/lazypower/continuity/embed"
	"github.com/lazypower/throughline/internal/api"
	"github.com/lazypower/throughline/internal/console"
	"github.com/lazypower/throughline/internal/datadir"
	"github.com/lazypower/throughline/internal/mirror"
)

// version is set at release build time with
// -ldflags "-X main.version=<tag>".
var version = "dev"

const usage = `usage: throughline <command> [flags]

commands:
  serve --listen <addr:port>   serve the API
  status                       list hosts with last-seen times
  revoke <host>                invalidate a host's API token; its mirror stays
  forget <host>                delete a host, its mirror, and its transcripts
  token                        print the enrollment token
  rotate-enrollment            replace the enrollment token
  console                      interactive view of hosts, mirrors, and the token
  version                      print the version

every command takes --data-dir (default ~/.throughline).
<host> is a hostname, a label such as laptop~a71c04d2, or a host_id.
`

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "throughline:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return errors.New("no command")
	}
	cmd, args := args[0], args[1:]
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", defaultDataDir(), "data directory")

	switch cmd {
	case "serve":
		listen := fs.String("listen", "", "address to listen on, such as 192.168.1.10:8770 (required)")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if *listen == "" {
			return errors.New("serve requires --listen <addr:port>; there is no default address")
		}
		return serve(*dataDir, *listen, stdout, stderr)
	case "console":
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return errors.New("console takes no arguments")
		}
		return runConsole(*dataDir)
	case "status", "token", "rotate-enrollment":
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return fmt.Errorf("%s takes no arguments", cmd)
		}
	case "revoke", "forget":
		hosts, err := parseInterspersed(fs, args)
		if err != nil {
			return err
		}
		if len(hosts) != 1 {
			return fmt.Errorf("%s takes one <host>", cmd)
		}
		return admin(cmd, *dataDir, hosts[0], stdout)
	case "version", "--version":
		fmt.Fprintln(stdout, "throughline", version)
		return nil
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return nil
	default:
		fmt.Fprint(stderr, usage)
		return fmt.Errorf("unknown command %q", cmd)
	}
	return admin(cmd, *dataDir, fs.Arg(0), stdout)
}

// parseInterspersed parses flags on either side of positional arguments, so
// `revoke laptop --data-dir x` works as well as `revoke --data-dir x laptop`.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return positional, nil
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

func defaultDataDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".throughline")
}

func serve(dataDir, listen string, stdout, stderr io.Writer) error {
	log := slog.New(slog.NewTextHandler(stderr, nil))
	dir, created, err := datadir.Open(dataDir)
	if err != nil {
		return err
	}

	modelDir := filepath.Join(dir.ModelsPath(), embed.Model2VecModelName)
	if err := embed.EnsureModel2VecFiles(modelDir); err != nil {
		return fmt.Errorf("model files missing from %s and download failed: %w", modelDir, err)
	}
	embedder, err := embed.LoadModel2VecEmbedder(modelDir)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	m, err := mirror.Open(ctx, dir.DatabasePath(), dir.TranscriptsPath(), embedder)
	if err != nil {
		return err
	}
	defer m.Close()

	swept, err := m.Sweep(ctx)
	if err != nil {
		if !errors.Is(err, mirror.ErrUnlink) {
			return err
		}
		log.Warn("sweep could not remove some transcript files", "error", err)
	}
	log.Info("swept transcripts", "orphan_files", swept.Files, "rows_without_files", swept.Rows, "forgotten_host_transcripts", swept.Foreign)

	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	if created {
		announceEnrollment(dir, ln.Addr().String(), stdout, log)
	}

	srv := api.NewServer(listen, api.Handler(m, dir, log))
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	log.Info("serving", "addr", ln.Addr().String(), "data_dir", dataDir)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// announceEnrollment prints the registration command, with the token, only
// when stdout is a terminal. Anywhere else, such as under systemd, the token
// would land in a log, so it says where to get it instead.
func announceEnrollment(dir *datadir.Dir, addr string, stdout io.Writer, log *slog.Logger) {
	f, ok := stdout.(*os.File)
	if ok {
		if info, err := f.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
			token, err := dir.EnrollmentToken()
			if err == nil {
				fmt.Fprintf(stdout, "Enrollment token created. On each host, run:\n\n  continuity register throughline http://%s %s\n\n", addr, token)
				return
			}
		}
	}
	log.Info("enrollment token created; run `throughline token` to print it")
}

func admin(cmd, dataDir, host string, stdout io.Writer) error {
	if _, err := os.Stat(dataDir); err != nil {
		return fmt.Errorf("data directory: %w", err)
	}
	dir, _, err := datadir.Open(dataDir)
	if err != nil {
		return err
	}
	switch cmd {
	case "token":
		token, err := dir.EnrollmentToken()
		if err != nil {
			return err
		}
		fmt.Fprintln(stdout, token)
		return nil
	case "rotate-enrollment":
		if err := dir.RotateEnrollment(); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "Enrollment token replaced; registered hosts are unaffected. Print it with `throughline token`.")
		return nil
	}

	ctx := context.Background()
	m, err := mirror.Open(ctx, dir.DatabasePath(), dir.TranscriptsPath(), nil)
	if err != nil {
		return err
	}
	defer m.Close()

	switch cmd {
	case "status":
		hosts, err := m.Hosts(ctx)
		if err != nil {
			return err
		}
		if len(hosts) == 0 {
			fmt.Fprintln(stdout, "No hosts registered.")
			return nil
		}
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "HOST\tHOST_ID\tLAST SEEN\tMEMORIES\tTRANSCRIPTS\tTOKEN")
		for _, h := range hosts {
			token := "active"
			if h.Revoked {
				token = "revoked"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\t%s\n", h.Label, h.HostID, h.LastSeen.Local().Format(time.DateTime), h.Memories, h.Transcripts, token)
		}
		return tw.Flush()
	case "revoke":
		h, err := m.Revoke(ctx, host)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Revoked %s (%s). Its mirror stays searchable until `throughline forget %s`.\n", h.Label, h.HostID, h.HostID)
	case "forget":
		h, err := m.Forget(ctx, host)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Forgot %s (%s), %s and %s.\n", h.Label, h.HostID, memories(h.Memories), transcripts(h.Transcripts))
	}
	return nil
}

// runConsole opens the admin console on this terminal. Search needs the
// embedding model, which serve fetches into the data directory; without it
// the console runs with search off rather than downloading anything.
func runConsole(dataDir string) error {
	if _, err := os.Stat(dataDir); err != nil {
		return fmt.Errorf("data directory: %w", err)
	}
	dir, _, err := datadir.Open(dataDir)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var embedder embed.Embedder
	if e, err := embed.LoadModel2VecEmbedder(filepath.Join(dir.ModelsPath(), embed.Model2VecModelName)); err == nil {
		embedder = e
	}
	m, err := mirror.Open(ctx, dir.DatabasePath(), dir.TranscriptsPath(), embedder)
	if err != nil {
		return err
	}
	defer m.Close()
	return console.Run(ctx, m, dir, dataDir, embedder != nil, os.Stdin, os.Stdout)
}

// memories is "1 memory" or "n memories".
func memories(n int) string {
	if n == 1 {
		return "1 memory"
	}
	return fmt.Sprintf("%d memories", n)
}

// transcripts is "1 transcript" or "n transcripts".
func transcripts(n int) string {
	if n == 1 {
		return "1 transcript"
	}
	return fmt.Sprintf("%d transcripts", n)
}
