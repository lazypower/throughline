package datadir

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func TestOpenCreatesPrivateLayout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data")
	d, created, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !created {
		t.Error("first Open did not report a new enrollment token")
	}
	for _, dir := range []string{path, d.TranscriptsPath(), d.ModelsPath()} {
		if got := mode(t, dir); got != 0o700 {
			t.Errorf("%s mode = %04o, want 0700", dir, got)
		}
	}
	if got := mode(t, d.EnrollmentTokenPath()); got != 0o600 {
		t.Errorf("token mode = %04o, want 0600", got)
	}

	token, err := d.EnrollmentToken()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(token, "tle_") || len(token) != len("tle_")+64 {
		t.Errorf("token %q is not tle_ plus 32 bytes of hex", token)
	}

	again, created, err := Open(path)
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	if created {
		t.Error("second Open minted a new token")
	}
	if same, _ := again.EnrollmentToken(); same != token {
		t.Error("second Open changed the token")
	}
}

func TestOpenRefusesSharedDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(path, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o750); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Open(path); err == nil {
		t.Fatal("Open accepted a group-accessible directory")
	}
}

func TestOpenRefusesSharedTokenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data")
	d, _, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(d.EnrollmentTokenPath(), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Open(path); err == nil {
		t.Fatal("Open accepted a world-readable token file")
	}
}

func TestRotateEnrollment(t *testing.T) {
	d, _, err := Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	before, _ := d.EnrollmentToken()
	if err := d.RotateEnrollment(); err != nil {
		t.Fatal(err)
	}
	after, _ := d.EnrollmentToken()
	if after == before || after == "" {
		t.Errorf("token not replaced: before %q after %q", before, after)
	}
	if got := mode(t, d.EnrollmentTokenPath()); got != 0o600 {
		t.Errorf("rotated token mode = %04o, want 0600", got)
	}
}
