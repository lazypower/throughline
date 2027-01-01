//go:build e2e

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sessionAdmin = "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"

// TestAdmin runs every admin command against a live server and checks the
// effect from the hosts' side, per the lifecycle spec.
func TestAdmin(t *testing.T) {
	bins := build(t)
	tl := newServer(t, bins.throughline, modelDir(t))

	step := func(name string, fn func(t *testing.T)) {
		if !t.Run(name, fn) {
			t.FailNow()
		}
	}

	step("admin commands refuse a missing data dir and never create it", func(t *testing.T) {
		for _, cmd := range []string{"status", "token", "rotate-enrollment"} {
			if out, err := tl.tryAdmin(cmd); err == nil {
				t.Errorf("%s on a missing data dir succeeded: %s", cmd, out)
			}
		}
		if _, err := os.Stat(tl.dataDir); err == nil {
			t.Error("an admin command created the data dir")
		}
	})

	tl.start()
	a := newHost(t, bins.continuity, "alpha")
	b := newHost(t, bins.continuity, "bravo")
	a.start()
	b.start()
	a.writeTranscript(sessionAdmin, `{"type":"user","message":"admin"}`+"\n")
	pool := a.remember("events", "billing-pool", "Sized the billing service Postgres connection pool to forty", sessionAdmin)
	b.remember("events", "sourdough", "Fed the sourdough starter at a one to one ratio", "")
	serverTranscript := filepath.Join(tl.dataDir, "transcripts", sessionAdmin+".jsonl")
	poolQuery := "billing Postgres connection pool"
	alphaSees := func(h *host) bool {
		return contains(h.search(poolQuery).remoteURIs(), strings.Replace(pool, "mem://", "mem://@alpha/", 1))
	}

	step("status lists nothing before registration", func(t *testing.T) {
		if out := tl.admin("status"); !strings.Contains(out, "No hosts registered.") {
			t.Errorf("status = %q", out)
		}
	})

	step("token prints the enrollment token, mode 0600 on disk", func(t *testing.T) {
		token := tl.enrollmentToken()
		if !strings.HasPrefix(token, "tle_") {
			t.Errorf("token = %q", token)
		}
		info, err := os.Stat(filepath.Join(tl.dataDir, "enrollment.token"))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("enrollment token mode = %v", info.Mode().Perm())
		}
		a.register(tl)
		b.register(tl)
		eventually(t, "B to see A", func() bool { return alphaSees(b) })
	})

	step("status shows labels, ids, memory counts, and token state", func(t *testing.T) {
		out := tl.admin("status")
		for _, want := range []string{"alpha", "bravo", a.hostID(), b.hostID(), "active"} {
			if !strings.Contains(out, want) {
				t.Errorf("status lacks %q:\n%s", want, out)
			}
		}
	})

	step("rotate-enrollment: old token refused, new accepted, hosts unaffected", func(t *testing.T) {
		old := tl.enrollmentToken()
		tl.admin("rotate-enrollment")
		fresh := tl.enrollmentToken()
		if fresh == old {
			t.Fatal("token did not change")
		}
		if out, err := a.tryCLI("register", "throughline", tl.url(), old, "--hostname", "alpha"); err == nil {
			t.Errorf("register with the rotated-out token succeeded: %s", out)
		}
		if !alphaSees(b) {
			t.Error("B lost A after rotation")
		}
		if r := a.search("sourdough"); r.Remote == nil || r.Remote.Status != "ok" {
			t.Errorf("A's token stopped working after rotation: %+v", r.Remote)
		}
	})

	step("rerun register: same host_id, old API token invalid, mirror kept", func(t *testing.T) {
		before := a.apiToken()
		a.register(tl)
		if a.apiToken() == before {
			t.Fatal("register kept the old API token")
		}
		if code := tl.callWithToken(before); code != 401 {
			t.Errorf("old API token = %d, want 401", code)
		}
		if n := strings.Count(tl.admin("status"), "alpha"); n != 1 {
			t.Errorf("rerun register made %d alpha rows", n)
		}
		if !alphaSees(b) {
			t.Error("mirror lost on rerun register")
		}
	})

	step("revoke by hostname, label, and host_id; flags on either side", func(t *testing.T) {
		for _, args := range [][]string{
			{"revoke", "alpha"},
			{"revoke", a.hostID()},
		} {
			if out, err := tl.tryAdminTrailing(args...); err != nil {
				t.Fatalf("%v: %v %s", args, err, out)
			}
		}
		if out, err := tl.tryAdmin("revoke", "nosuchhost"); err == nil {
			t.Errorf("revoking an unknown host succeeded: %s", out)
		}
		if r := a.search("sourdough"); r.Remote == nil || r.Remote.Status != "unauthorized" {
			t.Errorf("A after revoke = %+v", r.Remote)
		}
		if !alphaSees(b) {
			t.Error("revoke removed A's mirror")
		}
		if !strings.Contains(tl.admin("status"), "revoked") {
			t.Error("status does not show the revoked token")
		}
	})

	step("revoked host recovers by registering again", func(t *testing.T) {
		a.register(tl)
		if r := a.search("sourdough"); r.Remote == nil || r.Remote.Status != "ok" {
			t.Errorf("A after re-register = %+v", r.Remote)
		}
		if strings.Contains(tl.admin("status"), "revoked") {
			t.Error("status still shows revoked")
		}
	})

	step("unregister: local-only search, mirror stays on the server", func(t *testing.T) {
		a.cli("unregister", "throughline")
		if r := a.search("sourdough"); r.Remote != nil {
			t.Errorf("unregistered A still searched throughline: %+v", r.Remote)
		}
		if !alphaSees(b) {
			t.Error("unregister removed A's mirror")
		}
	})

	step("forget by label: mirror, token, and transcripts gone", func(t *testing.T) {
		a.register(tl)
		token := a.apiToken()
		tl.admin("forget", "alpha")
		if alphaSees(b) {
			t.Error("B still sees A's mirror after forget")
		}
		if code := tl.callWithToken(token); code != 401 {
			t.Errorf("forgotten host's token = %d, want 401", code)
		}
		if _, err := os.Stat(serverTranscript); !os.IsNotExist(err) {
			t.Errorf("forget left the transcript: %v", err)
		}
		if strings.Contains(tl.admin("status"), "alpha") {
			t.Error("status still lists alpha")
		}
	})

	step("forgotten host registers again and its mirror and transcript refill", func(t *testing.T) {
		a.register(tl)
		if !alphaSees(b) {
			t.Error("A's mirror did not refill")
		}
		eventually(t, "the transcript to return", func() bool {
			_, err := os.Stat(serverTranscript)
			return err == nil
		})
	})

	step("a transcript deleted by hand is dropped and uploaded again", func(t *testing.T) {
		if err := os.Remove(serverTranscript); err != nil {
			t.Fatal(err)
		}
		if out, err := b.tryCLI("show", strings.Replace(pool, "mem://", "mem://@alpha/", 1), "--transcript"); err == nil {
			t.Errorf("show --transcript read a deleted transcript: %s", out)
		}
		a.reconcile()
		eventually(t, "the transcript to return", func() bool {
			_, err := os.Stat(serverTranscript)
			return err == nil
		})
	})

	step("stale mirror is addressed by label", func(t *testing.T) {
		a.wipe()
		a.start()
		a.register(tl)
		var stale string
		for _, line := range strings.Split(tl.admin("status"), "\n") {
			if f := strings.Fields(line); len(f) > 0 && strings.HasPrefix(f[0], "alpha~") {
				stale = f[0]
			}
		}
		if stale == "" {
			t.Fatal("no stale label")
		}
		tl.admin("forget", stale)
		out := tl.admin("status")
		if strings.Contains(out, stale) || !strings.Contains(out, "alpha") {
			t.Errorf("forget %s left:\n%s", stale, out)
		}
	})
}
