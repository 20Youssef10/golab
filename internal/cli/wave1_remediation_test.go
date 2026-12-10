package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/20Youssef10/golab/internal/account"
	"github.com/20Youssef10/golab/internal/state"
)

// H-06.3: osSecretKeyring single-flight must be keyed by (service,user):
// a concurrent lookup for a different key must run its own probe and must
// never receive the first key's value.
func TestWave1SecretKeyringFlightsAreKeyed(t *testing.T) {
	release := make(chan struct{})
	entered := make(chan string, 4)
	probe := func(_ context.Context, _, user string) (string, error) {
		entered <- user
		if user == "WAVE1_A" {
			<-release
		}
		return "val-" + user, nil
	}
	kr := osSecretKeyring{probe: probe, state: &keyringProbeState{timeout: 5 * time.Second}}

	type result struct {
		v   string
		err error
	}
	aCh := make(chan result, 1)
	go func() { v, err := kr.Get("svc", "WAVE1_A"); aCh <- result{v, err} }()
	if got := <-entered; got != "WAVE1_A" {
		t.Fatalf("first probe user = %q", got)
	}

	bCh := make(chan result, 1)
	go func() { v, err := kr.Get("svc", "WAVE1_B"); bCh <- result{v, err} }()
	select {
	case r := <-bCh:
		if r.err != nil || r.v != "val-WAVE1_B" {
			t.Fatalf("B result = %+v; want its own value", r)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("B lookup blocked behind A's flight (keys collide)")
	}
	close(release)
	if r := <-aCh; r.err != nil || r.v != "val-WAVE1_A" {
		t.Fatalf("A result = %+v; want its own value", r)
	}
}

// H-07: audit must inspect the injected deps paths (config dir, per-account
// token file, settings store), not the platform defaults.
func TestWave1AuditUsesInjectedPaths(t *testing.T) {
	h := newHarness(t)
	custom := t.TempDir()
	h.deps.ConfigDir = custom
	h.deps.Account = "alice"
	store, err := state.NewStore(filepath.Join(custom, "sessions_alice.json"))
	if err != nil {
		t.Fatal(err)
	}
	ss, err := state.NewSettingsStore(filepath.Join(custom, "settings_alice.json"))
	if err != nil {
		t.Fatal(err)
	}
	h.deps.Store, h.deps.SettingsStore = store, ss
	for name, body := range map[string]string{
		"sessions_alice.json":    `{"schema_version":1,"sessions":{}}`,
		"settings_alice.json":    `{"enable_update_check":true}`,
		"oauth_token_alice.json": `{"refresh_token":"x"}`,
		"known_hosts.json":       `{}`,
		"accounts.json":          `{}`,
	} {
		if err := os.WriteFile(filepath.Join(custom, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if code := runNewCommand(t, h, "audit", "--json"); code != 0 && code != 1 {
		t.Fatalf("audit exit = %d, stderr=%q", code, h.stderr.String())
	}
	var rep struct {
		Paths []struct {
			Name string `json:"name"`
			Path string `json:"path"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(h.stdout.Bytes(), &rep); err != nil {
		t.Fatalf("audit JSON: %v (%s)", err, h.stdout.String())
	}
	byName := map[string]string{}
	for _, p := range rep.Paths {
		byName[p.Name] = p.Path
	}
	want := map[string]string{
		"config_dir":  custom,
		"sessions":    filepath.Join(custom, "sessions_alice.json"),
		"settings":    filepath.Join(custom, "settings_alice.json"),
		"oauth_token": filepath.Join(custom, "oauth_token_alice.json"),
		"known_hosts": filepath.Join(custom, "known_hosts.json"),
		"accounts":    filepath.Join(custom, "accounts.json"),
	}
	for name, p := range want {
		if byName[name] != p {
			t.Errorf("path %q = %q, want %q (all paths: %v)", name, byName[name], p, byName)
		}
	}
}

// H-07: doctor --fix must plan remediations against the injected deps paths
// and the active account's token file.
func TestWave1DoctorFixUsesInjectedPaths(t *testing.T) {
	h := newHarness(t)
	custom := t.TempDir()
	h.deps.ConfigDir = custom
	h.deps.Account = "alice"
	store, err := state.NewStore(filepath.Join(custom, "sessions_alice.json"))
	if err != nil {
		t.Fatal(err)
	}
	ss, err := state.NewSettingsStore(filepath.Join(custom, "settings_alice.json"))
	if err != nil {
		t.Fatal(err)
	}
	h.deps.Store, h.deps.SettingsStore = store, ss
	sessions := store.Path()
	if err := os.WriteFile(sessions, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tokenPath := filepath.Join(custom, "oauth_token_alice.json")
	if err := os.WriteFile(tokenPath, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := runNewCommand(t, h, "doctor", "--fix"); code != 0 {
		t.Fatalf("doctor --fix exit = %d, stderr=%q", code, h.stderr.String())
	}
	out := h.stdout.String()
	if goruntime.GOOS == "windows" {
		// chmod remediations are POSIX-only (doctorfix skips them on
		// Windows); the injected-path contract is asserted on Unix.
		return
	}
	if !strings.Contains(out, "chmod 600 "+sessions) {
		t.Fatalf("missing chmod for injected sessions path:\n%s", out)
	}
	if !strings.Contains(out, "chmod 600 "+tokenPath) {
		t.Fatalf("missing chmod for per-account token path:\n%s", out)
	}
}

// H-07: account remove must clear the token BEFORE removing the profile,
// warn about still-running local sessions without touching remote VMs, and
// clean the account's .bak/.lock/history leftovers.
func TestWave1AccountRemoveOrderWarnsAndCleans(t *testing.T) {
	h := newHarness(t)
	var r *account.Registry
	clearedWhilePresent := false
	stubAccountSeams(t,
		func(name string) error { return nil },
		func(name string) error {
			if _, err := r.Get(name); err == nil {
				clearedWhilePresent = true
			}
			return nil
		})
	r = testAccountRegistry(t, h)
	if code := h.run(t, "", "account", "add", "alice"); code != 0 {
		t.Fatalf("add exit = %d, stderr=%q", code, h.stderr.String())
	}
	// Seed alice's isolated state: session store with a live-looking session,
	// its .bak/.lock siblings, and a per-account history directory.
	storePath := filepath.Join(h.dir, account.SessionsFileName("alice"))
	aliceStore, err := state.NewStore(storePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := aliceStore.Put(state.Session{Name: "vm1", Endpoint: "ep1", URL: "https://x"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(storePath+".bak", []byte("stale-backup"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(storePath+".lock", []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	// P2-2: the history base derives from the config dir (h.dir in the
	// harness), not from deps.HistoryDir — the production layout is
	// <config>/history/<account>/ for a named account.
	histDir := filepath.Join(h.dir, "history", "alice")
	if err := os.MkdirAll(histDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(histDir, "vm1.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if code := h.run(t, "", "account", "remove", "alice", "--force"); code != 0 {
		t.Fatalf("remove exit = %d, stderr=%q", code, h.stderr.String())
	}
	if !clearedWhilePresent {
		t.Fatal("token was cleared AFTER the profile was removed")
	}
	if _, err := r.Get("alice"); !errors.Is(err, account.ErrNotFound) {
		t.Fatalf("alice still present: %v", err)
	}
	stderr := h.stderr.String()
	if !strings.Contains(stderr, "vm1") || !strings.Contains(stderr, "not stopped") {
		t.Fatalf("missing orphan-VM warning:\n%s", stderr)
	}
	for _, p := range []string{storePath, storePath + ".bak", storePath + ".lock", histDir} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("leftover %q still present (%v)", p, err)
		}
	}
	if len(h.ctrl.Requests()) != 0 {
		t.Fatal("account remove made control-plane requests (must not stop remote VMs)")
	}
}

// H-09: `trace` must not steal flags that belong to the wrapped command
// when no `--` separator is used (SetInterspersed(false): flag parsing stops
// at the wrapped command name).
func TestWave1TraceWithoutSeparatorKeepsWrappedFlags(t *testing.T) {
	h := newHarness(t)
	path := filepath.Join(h.dir, "wire2.ndjson")
	code := runTraceCommand(t, h, "trace", "--output", path, "sessions", "--web")
	if code != 0 {
		t.Fatalf("exit = %d, stderr=%q", code, h.stderr.String())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("trace file not created at --output path: %v", err)
	}
	if !strings.Contains(string(raw), "/tun/m/assignments") {
		t.Fatalf("wrapped sessions request missing from trace: %s", raw)
	}
}

func TestWave1AccountRemoveTokenFailureKeepsProfile(t *testing.T) {
	h := newHarness(t)
	stubAccountSeams(t,
		func(name string) error { return nil },
		func(name string) error { return errors.New("wave1-clear-failure") })
	r := testAccountRegistry(t, h)
	if code := h.run(t, "", "account", "add", "alice"); code != 0 {
		t.Fatalf("add exit = %d, stderr=%q", code, h.stderr.String())
	}
	if code := h.run(t, "", "account", "remove", "alice", "--force"); code != 1 {
		t.Fatalf("remove with failing clear exit = %d, want 1; stderr=%q", code, h.stderr.String())
	}
	if _, err := r.Get("alice"); err != nil {
		t.Fatalf("profile was removed although token clearing failed: %v", err)
	}
}
