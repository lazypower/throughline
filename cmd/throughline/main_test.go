package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lazypower/throughline/internal/datadir"
	"github.com/lazypower/throughline/internal/mirror"
)

func runCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	err := run(args, &stdout, &stderr)
	return stdout.String() + stderr.String(), err
}

func TestServeRequiresListen(t *testing.T) {
	out, err := runCmd(t, "serve", "--data-dir", filepath.Join(t.TempDir(), "data"))
	if err == nil || !strings.Contains(err.Error(), "--listen") {
		t.Fatalf("serve without --listen = %v (%s), want an error naming --listen", err, out)
	}
}

func TestServeRefusesSharedDataDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := runCmd(t, "serve", "--data-dir", dir, "--listen", "127.0.0.1:0")
	if err == nil || !strings.Contains(err.Error(), "0755") {
		t.Fatalf("serve on a 0755 data dir = %v, want refusal", err)
	}
}

func TestVersion(t *testing.T) {
	out, err := runCmd(t, "version")
	if err != nil || out != "throughline dev\n" {
		t.Fatalf("version = %q, %v; want %q", out, err, "throughline dev\n")
	}
}

func TestUnknownCommand(t *testing.T) {
	if _, err := runCmd(t, "frobnicate"); err == nil {
		t.Error("unknown command succeeded")
	}
	if _, err := runCmd(t); err == nil {
		t.Error("no command succeeded")
	}
}

func TestAdminCommands(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	dir, _, err := datadir.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	m, err := mirror.Open(ctx, dir.DatabasePath(), dir.TranscriptsPath(), nil)
	if err != nil {
		t.Fatal(err)
	}
	token, err := m.Register(ctx, "3f2b8c1e-9a4d-4e6f-8b21-7c5d0e9f1a23", "workstation")
	if err != nil {
		t.Fatal(err)
	}
	const session = "0d9e6f2a-4b7c-4c1e-a8f3-62b5d9e1c047"
	if err := m.PutTranscript(ctx, "3f2b8c1e-9a4d-4e6f-8b21-7c5d0e9f1a23", session, strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	m.Close()
	transcript := filepath.Join(dir.TranscriptsPath(), session+".jsonl")

	enrollment, _ := dir.EnrollmentToken()
	out, err := runCmd(t, "token", "--data-dir", dataDir)
	if err != nil || strings.TrimSpace(out) != enrollment {
		t.Errorf("token = %q, %v; want %q", out, err, enrollment)
	}

	if _, err := runCmd(t, "rotate-enrollment", "--data-dir", dataDir); err != nil {
		t.Fatal(err)
	}
	if rotated, _ := dir.EnrollmentToken(); rotated == enrollment {
		t.Error("rotate-enrollment kept the old token")
	}

	out, err = runCmd(t, "status", "--data-dir", dataDir)
	if err != nil || !strings.Contains(out, "workstation") || !strings.Contains(out, "active") || !strings.Contains(out, "TRANSCRIPTS") {
		t.Errorf("status = %q, %v", out, err)
	}

	if _, err := runCmd(t, "revoke", "--data-dir", dataDir, "workstation"); err != nil {
		t.Fatal(err)
	}
	m, err = mirror.Open(ctx, dir.DatabasePath(), dir.TranscriptsPath(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Authenticate(ctx, token); err == nil {
		t.Error("revoked token still authenticates")
	}
	m.Close()
	if out, _ := runCmd(t, "status", "--data-dir", dataDir); !strings.Contains(out, "revoked") {
		t.Errorf("status after revoke = %q", out)
	}

	// Flags may follow the host.
	out, err = runCmd(t, "forget", "workstation", "--data-dir", dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "0 memories and 1 transcript.") {
		t.Errorf("forget output = %q", out)
	}
	if _, err := os.Stat(transcript); !os.IsNotExist(err) {
		t.Errorf("transcript survived forget: %v", err)
	}
	if out, _ := runCmd(t, "status", "--data-dir", dataDir); !strings.Contains(out, "No hosts registered.") {
		t.Errorf("status after forget = %q", out)
	}
	if _, err := runCmd(t, "forget", "--data-dir", dataDir, "workstation"); err == nil {
		t.Error("forgetting an unknown host succeeded")
	}
	if _, err := runCmd(t, "forget", "--data-dir", dataDir, "a", "b"); err == nil {
		t.Error("forget with two hosts succeeded")
	}
}

func TestAdminNeedsExistingDataDir(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	if _, err := runCmd(t, "status", "--data-dir", missing); err == nil {
		t.Error("status on a missing data dir succeeded")
	}
	if _, err := os.Stat(missing); err == nil {
		t.Error("status created the data dir")
	}
}
