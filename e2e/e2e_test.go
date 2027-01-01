//go:build e2e

// Package e2e runs real continuity and throughline binaries against each
// other: two hosts with separate data directories and host_ids, one
// throughline, every step of the implementation plan's M3 scenario.
//
// Run with `devbox run e2e`. The first run downloads the model2vec model to
// the user cache directory.
package e2e

import (
	"os"
	"strings"
	"testing"
)

const (
	sessionA    = "6f1c2e3d-4b5a-4c7d-9e8f-0a1b2c3d4e5f"
	transcriptA = `{"type":"user","message":"size the billing pool"}` + "\n"
)

func TestTwoHosts(t *testing.T) {
	bins := build(t)
	tl := newServer(t, bins.throughline, modelDir(t))
	tl.start()

	a := newHost(t, bins.continuity, "alpha")
	b := newHost(t, bins.continuity, "bravo")
	a.start()
	b.start()

	a.writeTranscript(sessionA, transcriptA)
	pool := a.remember("events", "billing-pool", "Sized the billing service Postgres connection pool to forty", sessionA)
	retracted := a.remember("events", "cache-ttl", "Set the session cache TTL to fifteen minutes in Redis", "")
	deleted := a.remember("events", "cron-window", "Moved the nightly backup cron window to three in the morning", "")
	keeper := a.remember("preferences", "editor", "Prefers Helix as the terminal text editor", "")
	b.remember("events", "sourdough", "Fed the sourdough starter at a one to one ratio", "")
	b.remember("events", "billing-invoices", "Billing invoices render through a Postgres view", "")

	qualified := func(label, uri string) string {
		return strings.Replace(uri, "mem://", "mem://@"+label+"/", 1)
	}

	step := func(name string, fn func(t *testing.T)) {
		if !t.Run(name, fn) {
			t.FailNow()
		}
	}

	step("1 register populates both mirrors", func(t *testing.T) {
		a.register(tl)
		b.register(tl)
		status := tl.admin("status")
		for _, want := range []string{"alpha", "bravo"} {
			if !strings.Contains(status, want) {
				t.Fatalf("status lacks %s:\n%s", want, status)
			}
		}
		for _, line := range strings.Split(status, "\n") {
			// HOST HOST_ID DATE TIME MEMORIES TRANSCRIPTS TOKEN
			if f := strings.Fields(line); len(f) == 7 && f[4] == "0" {
				t.Errorf("a mirror is empty:\n%s", status)
			}
		}
	})

	step("2 search from B returns A's hits, never B's own", func(t *testing.T) {
		r := b.search("billing Postgres connection pool")
		if r.Remote == nil || r.Remote.Status != "ok" {
			t.Fatalf("remote section = %+v", r.Remote)
		}
		if !contains(r.remoteURIs(), qualified("alpha", pool)) {
			t.Errorf("A's pool memory missing from B's remote hits: %v", r.remoteURIs())
		}
		for _, hit := range r.Remote.Results {
			if hit.Hostname == "bravo" || strings.HasPrefix(hit.URI, "mem://@bravo") {
				t.Errorf("B's own memory in its remote hits: %s", hit.URI)
			}
		}
		if len(r.Results) == 0 {
			t.Error("B's local results are empty")
		}
		if out := b.cli("search", "billing Postgres connection pool"); !strings.Contains(out, "other hosts' views, read-only") {
			t.Errorf("CLI search lacks the remote header:\n%s", out)
		}
	})

	step("3 retraction on A leaves B's results", func(t *testing.T) {
		if !contains(b.search("session cache TTL Redis").remoteURIs(), qualified("alpha", retracted)) {
			t.Fatal("precondition: B does not see the memory A will retract")
		}
		a.cli("retract", retracted, "-r", "wrong TTL")
		a.reconcile()
		if contains(b.search("session cache TTL Redis").remoteURIs(), qualified("alpha", retracted)) {
			t.Error("retracted memory still in B's results")
		}
	})

	step("4 hard delete on A leaves B's results", func(t *testing.T) {
		if !contains(b.search("nightly backup cron window").remoteURIs(), qualified("alpha", deleted)) {
			t.Fatal("precondition: B does not see the memory A will delete")
		}
		a.hardDelete(deleted)
		a.reconcile()
		if contains(b.search("nightly backup cron window").remoteURIs(), qualified("alpha", deleted)) {
			t.Error("deleted memory still in B's results")
		}
	})

	step("5 show --transcript from B returns A's transcript", func(t *testing.T) {
		// Transcripts upload in serve's background loop after register.
		var out string
		eventually(t, "A's transcript on throughline", func() bool {
			var err error
			out, err = b.tryCLI("show", qualified("alpha", pool), "--transcript")
			return err == nil
		})
		path := strings.TrimSpace(out)
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != transcriptA {
			t.Errorf("transcript at %s = %q, want A's", path, got)
		}
	})

	oldLabel, fresh := "", ""
	step("6 wiped A registers as a new host; its old mirror goes stale", func(t *testing.T) {
		a.wipe()
		a.start()
		fresh = a.remember("events", "fresh-start", "Rebuilt the workstation from a clean install", "")
		a.register(tl)

		status := tl.admin("status")
		for _, line := range strings.Split(status, "\n") {
			if f := strings.Fields(line); len(f) > 0 && strings.HasPrefix(f[0], "alpha~") {
				oldLabel = f[0]
			}
		}
		if oldLabel == "" {
			t.Fatalf("no stale alpha~<id> label:\n%s", status)
		}
		if !contains(b.search("Helix terminal text editor").remoteURIs(), qualified(oldLabel, keeper)) {
			t.Errorf("old mirror not under %s", oldLabel)
		}
		if !contains(b.search("rebuilt workstation clean install").remoteURIs(), qualified("alpha", fresh)) {
			t.Error("new A's memory not under alpha")
		}
	})

	step("7 revoked A gets 401 and reports it; B still sees A's mirror", func(t *testing.T) {
		tl.admin("revoke", "alpha")
		if r := a.search("Helix"); r.Remote == nil || r.Remote.Status != "unauthorized" {
			t.Errorf("A's remote section after revoke = %+v", r.Remote)
		}
		if s := a.status(); s.HostsStatus != "unauthorized" {
			t.Errorf("A's status after revoke = %+v", s)
		}
		if out := a.cli("search", "Helix"); !strings.Contains(out, "rejected this host's token") {
			t.Errorf("A's CLI search does not report the revoked token:\n%s", out)
		}
		if !contains(b.search("rebuilt workstation clean install").remoteURIs(), qualified("alpha", fresh)) {
			t.Error("B lost A's mirror after the revoke")
		}
	})

	step("8 lost throughline data: hosts re-register and mirrors refill", func(t *testing.T) {
		tl.wipe()
		tl.start()
		if r := b.search("Helix"); r.Remote == nil || r.Remote.Status != "unauthorized" {
			t.Errorf("B against a wiped server = %+v", r.Remote)
		}
		a.register(tl)
		b.register(tl)
		if !contains(b.search("rebuilt workstation clean install").remoteURIs(), qualified("alpha", fresh)) {
			t.Error("A's mirror did not refill")
		}
		if hits := a.search("sourdough starter").remoteURIs(); len(hits) == 0 {
			t.Error("B's mirror did not refill")
		}
	})

	step("9 throughline down: local results, reported unreachable", func(t *testing.T) {
		tl.stop()
		r := b.search("sourdough starter")
		if len(r.Results) == 0 {
			t.Error("no local results with throughline down")
		}
		if r.Remote == nil || r.Remote.Status != "unreachable" {
			t.Errorf("remote section = %+v", r.Remote)
		}
		if out := b.cli("search", "sourdough starter"); !strings.Contains(out, "throughline unreachable") {
			t.Errorf("CLI search does not report unreachable:\n%s", out)
		}
	})
}
