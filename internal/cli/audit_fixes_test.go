package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/20Youssef10/golab/internal/detach"
	"github.com/20Youssef10/golab/internal/vmstat"
)

// CLI-01: resolvePublicAPI hard-coded false/true whenever a flag was merely
// CHANGED, so `--public-api=false` ENABLED the Public API and
// `--no-public-api=false` disabled it. The parsed value must win.
func TestResolvePublicAPIHonoursExplicitBooleanValues(t *testing.T) {
	cases := []struct {
		name         string
		defaultVal   bool
		args         []string
		envOrDefault bool
		want         bool
	}{
		{"nothing changed", false, nil, true, true},
		{"--public-api", false, []string{"--public-api"}, true, true},
		{"--public-api=false disables", false, []string{"--public-api=false"}, true, false},
		{"--no-public-api", false, []string{"--no-public-api"}, true, false},
		{"--no-public-api=false keeps enabled", false, []string{"--no-public-api=false"}, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := &cobra.Command{Use: "x", RunE: func(*cobra.Command, []string) error { return nil }}
			var pub, noPub bool
			cmd.Flags().BoolVar(&pub, "public-api", false, "")
			cmd.Flags().BoolVar(&noPub, "no-public-api", true, "")
			cmd.SetArgs(tc.args)
			if err := cmd.ExecuteContext(t.Context()); err != nil {
				t.Fatal(err)
			}
			opts := &rootOptions{publicAPI: tc.envOrDefault}
			if got := resolvePublicAPI(cmd, opts); got != tc.want {
				t.Fatalf("resolvePublicAPI = %v, want %v (args %q, default %v)", got, tc.want, tc.args, tc.envOrDefault)
			}
		})
	}
}

// CLI-02: --output was compared case-sensitively in one place (PromptWriter
// redirect) but case-insensitively everywhere else, so `--output JSON` sent
// the OAuth code prompt to stdout and corrupted the document.
func TestNormalizeOutputFormat(t *testing.T) {
	for in, want := range map[string]string{
		"json": "json", "JSON": "json", "  Json ": "json",
		"NDJSON": "ndjson", "Text": "text", "": "text",
	} {
		if got := normalizeOutputFormat(in); got != want {
			t.Errorf("normalizeOutputFormat(%q) = %q, want %q", in, got, want)
		}
	}
}

// CLI-02 (integration): an upper-case format takes the same pass-through path
// as the lower-case one.
func TestUpperCaseOutputFormatPassesThroughJSON(t *testing.T) {
	h := newHarness(t)
	code := h.run(t, "", "--output", "JSON", "sessions", "--json")
	if code != 0 {
		t.Fatalf("exit=%d stderr=%s", code, h.stderr.String())
	}
	out := h.stdout.String()
	if !strings.HasPrefix(strings.TrimSpace(out), "{") || strings.Contains(out, `"events"`) {
		t.Fatalf("--output JSON did not take the native-document pass-through: %q", out)
	}
}

// CLI-03: `jobs` read the session straight from the store, so a record whose
// proxy token had expired was used as-is instead of being refreshed (or, when
// no runtime backs it any more, reported stale).
func TestJobsRefreshesExpiredSessionToken(t *testing.T) {
	h := newHarness(t)
	expired := time.Now().Add(-time.Hour)
	s := h.putSession(t, "s1")
	s.TokenExpiresAt = &expired
	if err := h.deps.Store.Put(s); err != nil {
		t.Fatal(err)
	}
	writeManifest(t, h, detach.Record{ID: "run-exp", Session: "s1", Script: "job.py", StartedAt: time.Now().UTC(), TTL: "1h"})

	code := h.run(t, "", "jobs")
	if code != 0 {
		t.Fatalf("jobs exit=%d stderr=%s", code, h.stderr.String())
	}
	// No assignment backs the session on the (fake) control plane, so the
	// refresh prunes it and the run is reported stale — not "unknown".
	if !strings.Contains(h.stdout.String(), "stale") {
		t.Fatalf("jobs did not refresh the expired session; output: %s", h.stdout.String())
	}
}

// CLI-03: `logs` returned an empty log and exit 0 on ANY read error. A
// missing log file is still an empty log, but a transport/server failure
// must fail the command.
func TestLogsFailsOnReadErrorButToleratesMissingLog(t *testing.T) {
	h := newHarness(t)
	fc := newFakeContents(t)
	h.putSession(t, "s1")
	h.attachContents(t, fc)
	writeManifest(t, h, detach.Record{ID: "run-err", Session: "s1", Script: "job.py", StartedAt: time.Now().UTC(), TTL: "1h"})

	// No log file yet: nothing to show, exit 0.
	if code := h.run(t, "", "logs", "run-err"); code != 0 {
		t.Fatalf("missing log must not fail: exit=%d stderr=%s", code, h.stderr.String())
	}

	fc.mu.Lock()
	fc.failStatus = 500
	fc.mu.Unlock()
	if code := h.run(t, "", "logs", "run-err"); code == 0 {
		t.Fatalf("a 500 from the Contents API must fail logs; stdout=%q stderr=%q", h.stdout.String(), h.stderr.String())
	}
}

// CLI-06: --interval/--iterations without --watch used to be silently ignored.
func TestSyncRejectsWatchOptionsWithoutWatch(t *testing.T) {
	h := newHarness(t)
	h.putSession(t, "s1")
	script := filepath.Join(t.TempDir(), "a.py")
	if err := os.WriteFile(script, []byte("print(1)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"sync", "-s", "s1", "--interval", "5s", script, "content/a.py"},
		{"sync", "-s", "s1", "--iterations", "3", script, "content/a.py"},
	} {
		code := h.run(t, "", args...)
		if code != 2 {
			t.Fatalf("%v: exit = %d, want usage error 2; stderr=%s", args, code, h.stderr.String())
		}
		if !strings.Contains(h.stderr.String(), "only valid with --watch") {
			t.Fatalf("%v: stderr = %q", args, h.stderr.String())
		}
	}
}

// CLI-05: `config set default_session` must apply the same name rules as `use`.
func TestConfigSetDefaultSessionValidatesName(t *testing.T) {
	h := newHarness(t)
	if code := h.run(t, "", "config", "set", "default_session", "../evil"); code == 0 {
		t.Fatal("an invalid session name was accepted for default_session")
	}
	if code := h.run(t, "", "config", "set", "default_session", "good-name"); code != 0 {
		t.Fatalf("valid default_session rejected: exit=%d stderr=%s", code, h.stderr.String())
	}
	if code := h.run(t, "", "config", "set", "default_session", ""); code != 0 {
		t.Fatalf("clearing default_session failed: exit=%d stderr=%s", code, h.stderr.String())
	}
}

// CODE-07: `find` ends its output with a newline like `du` does.
func TestFindOutputEndsWithNewline(t *testing.T) {
	h := newHarness(t)
	h.putSession(t, "s1")
	h.kernel.Script(statusIdle(), replyOK()) // newVMRunner prelude
	h.kernel.Script(vmEnvelopeStream(vmstat.LinesResult{Lines: "/content/a.txt\n/content/b.txt"}), statusIdle(), replyOK())
	if code := h.run(t, "", "find", "-s", "s1", "a.txt"); code != 0 {
		t.Fatalf("find exit=%d stderr=%s", code, h.stderr.String())
	}
	out := h.stdout.String()
	if !strings.HasSuffix(out, "\n") {
		t.Fatalf("find output lacks a trailing newline: %q", out)
	}
	if strings.Count(out, "\n") != 2 {
		t.Fatalf("find output = %q, want two lines", out)
	}
}

// BE-45: --min-balance is the accurate name for the legacy --max-balance;
// both are accepted, conflicting values are refused, and help marks the alias.
func TestBudgetMinBalanceFlagAlias(t *testing.T) {
	h := newHarness(t)
	for _, flag := range []string{"--min-balance", "--max-balance"} {
		if code := h.run(t, "", "budget", flag, "5"); code != 0 {
			t.Fatalf("budget %s 5: exit=%d stderr=%s", flag, code, h.stderr.String())
		}
	}
	if code := h.run(t, "", "budget", "--min-balance", "5", "--max-balance", "7"); code == 0 {
		t.Fatal("conflicting --min-balance and --max-balance accepted")
	}
	if code := h.run(t, "", "budget", "--help"); code != 0 {
		t.Fatalf("help exit=%d", code)
	}
	if !strings.Contains(h.stdout.String(), "--min-balance") || !strings.Contains(h.stdout.String(), "Legacy alias of --min-balance") {
		t.Fatalf("help does not document the alias: %s", h.stdout.String())
	}
}
