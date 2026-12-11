// Package datadir owns throughline's data directory: its layout, the
// permissions every file in it must have, and the enrollment token.
//
// The directory is 0700 and every file in it 0600. Open refuses a directory
// or token file that group or others can reach, so a misconfigured install
// fails at start instead of serving.
package datadir

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	dirMode  = 0o700
	fileMode = 0o600

	enrollmentFile = "enrollment.token"
	databaseFile   = "throughline.db"
	transcriptsDir = "transcripts"
	modelsDir      = "models"

	// tokenBytes is the entropy of every token throughline issues.
	tokenBytes = 32
)

// Dir is an opened, permission-checked data directory.
type Dir struct {
	path string
}

// Open creates the data directory if absent and checks the permissions of
// the directory and its token file. Created reports whether the enrollment
// token was minted by this call, so serve can print the registration command
// on first run.
func Open(path string) (d *Dir, created bool, err error) {
	if path == "" {
		return nil, false, errors.New("data directory not set")
	}
	if err := os.MkdirAll(path, dirMode); err != nil {
		return nil, false, fmt.Errorf("create data directory: %w", err)
	}
	if err := checkPrivate(path); err != nil {
		return nil, false, err
	}
	d = &Dir{path: path}
	for _, sub := range []string{transcriptsDir, modelsDir} {
		if err := os.MkdirAll(filepath.Join(path, sub), dirMode); err != nil {
			return nil, false, fmt.Errorf("create %s: %w", sub, err)
		}
		if err := checkPrivate(filepath.Join(path, sub)); err != nil {
			return nil, false, err
		}
	}

	tokenPath := d.EnrollmentTokenPath()
	switch _, err := os.Stat(tokenPath); {
	case errors.Is(err, fs.ErrNotExist):
		if err := d.RotateEnrollment(); err != nil {
			return nil, false, err
		}
		created = true
	case err != nil:
		return nil, false, fmt.Errorf("stat enrollment token: %w", err)
	}
	if err := checkPrivate(tokenPath); err != nil {
		return nil, false, err
	}
	return d, created, nil
}

// DatabasePath is the SQLite database holding hosts and mirrors.
func (d *Dir) DatabasePath() string { return filepath.Join(d.path, databaseFile) }

// TranscriptsPath is the directory holding one file per uploaded transcript.
func (d *Dir) TranscriptsPath() string { return filepath.Join(d.path, transcriptsDir) }

// ModelsPath is the directory holding embedder model files.
func (d *Dir) ModelsPath() string { return filepath.Join(d.path, modelsDir) }

// EnrollmentTokenPath is the file holding the enrollment token.
func (d *Dir) EnrollmentTokenPath() string { return filepath.Join(d.path, enrollmentFile) }

// EnrollmentToken reads the current enrollment token. It reads the file on
// every call, so rotate-enrollment takes effect without restarting serve.
func (d *Dir) EnrollmentToken() (string, error) {
	b, err := os.ReadFile(d.EnrollmentTokenPath())
	if err != nil {
		return "", fmt.Errorf("read enrollment token: %w", err)
	}
	return strings.TrimSpace(string(b)), nil
}

// RotateEnrollment replaces the enrollment token. Registered hosts keep
// working; only new registrations need the new token.
func (d *Dir) RotateEnrollment() error {
	token, err := NewToken("tle_")
	if err != nil {
		return err
	}
	return WriteFileAtomic(d.EnrollmentTokenPath(), []byte(token+"\n"))
}

// NewToken returns prefix followed by 32 random bytes in hex. The prefix
// tells an enrollment token from a host token at a glance and lets secret
// scanners recognize both.
func NewToken(prefix string) (string, error) {
	b := make([]byte, tokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate token: %w", err)
	}
	return prefix + hex.EncodeToString(b), nil
}

// WriteFileAtomic writes data to path with mode 0600 through a temporary file
// in the same directory, so a crash never leaves a partial file in place.
func WriteFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(fileMode); err != nil {
		tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("rename into place: %w", err)
	}
	return nil
}

// checkPrivate refuses a path that group or others can read, write, or enter.
func checkPrivate(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat %s: %w", path, err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("%s has mode %04o; group and others must have no access (chmod go-rwx %s)", path, perm, path)
	}
	return nil
}
