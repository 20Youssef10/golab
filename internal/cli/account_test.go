package cli

// No upstream Python port: named accounts are a golab extension. These tests
// use the in-memory harness and injected seams so no OAuth consent, keyring or
// network access is involved.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/20Youssef10/golab/internal/account"
	"github.com/20Youssef10/golab/internal/app"
	"github.com/20Youssef10/golab/internal/auth"
	"github.com/20Youssef10/golab/internal/state"
)

const accountTestToken = "SECRET-ACCOUNT-TOKEN-DO-NOT-PRINT"

func testAccountRegistry(t *testing.T, h *testHarness) *account.Registry {
	t.Helper()
	r, err := account.New(filepath.Join(h.dir, account.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Ensure(); err != nil {
		t.Fatal(err)
	}
	return r
}

func stubAccountSeams(t *testing.T, signIn func(name string) error, clear func(name string) error) {
	t.Helper()
	oldSignIn, oldClear, oldLookup := accountSignIn, accountClearToken, accountLookupEmail
	accountSignIn = func(_ context.Context, _ *app.Deps, name string) error { return signIn(name) }
	accountClearToken = func(_ context.Context, _ *app.Deps, name string, _ auth.AuthProvider) error { return clear(name) }
	// Best-effort email lookup is opt-in per test (see wave_remaining_d_test).
	accountLookupEmail = func(_ context.Context, _ *app.Deps, _ string) (string, error) { return "", nil }
	t.Cleanup(func() { accountSignIn, accountClearToken, accountLookupEmail = oldSignIn, oldClear, oldLookup })
}

func TestAccountCommandsAreRegistered(t *testing.T) {
	root := NewRootCommand(strings.NewReader(""), &strings.Builder{}, &strings.Builder{})
	if root.PersistentFlags().Lookup("account") == nil {
		t.Error("root is missing the --account flag")
	}
	cmd, _, err := root.Find([]string{"account"})
	if err != nil || cmd == nil || cmd.Name() != "account" {
		t.Fatalf("account command not registered: cmd=%v err=%v", cmd, err)
	}
	for _, name := range []string{"add", "list", "use", "remove", "show"} {
		if sub, _, err := cmd.Find([]string{name}); err != nil || sub == nil || sub.Name() != name {
			t.Errorf("account %s not registered: %v", name, err)
		}
	}
}

func TestAccountListAndShowAreRedactedJSON(t *testing.T) {
	h := newHarness(t)
	if err := os.WriteFile(filepath.Join(h.dir, "oauth_token.json"), []byte(accountTestToken), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := h.run(t, "", "account", "list", "--json"); code != 0 {
		t.Fatalf("account list --json exit = %d, stderr=%q", code, h.stderr.String())
	}
	var list struct {
		Active   string            `json:"active"`
		Accounts []account.Profile `json:"accounts"`
	}
	if err := json.Unmarshal(h.stdout.Bytes(), &list); err != nil {
		t.Fatalf("invalid JSON %q: %v", h.stdout.String(), err)
	}
	if list.Active != account.DefaultName || len(list.Accounts) != 1 || list.Accounts[0].Name != account.DefaultName {
		t.Fatalf("list = %+v", list)
	}
	if strings.Contains(h.stdout.String(), accountTestToken) || strings.Contains(h.stderr.String(), accountTestToken) {
		t.Error("account list leaked the token")
	}

	if code := h.run(t, "", "account", "show", "--json"); code != 0 {
		t.Fatalf("account show --json exit = %d, stderr=%q", code, h.stderr.String())
	}
	var shown accountShowJSON
	if err := json.Unmarshal(h.stdout.Bytes(), &shown); err != nil {
		t.Fatalf("invalid show JSON %q: %v", h.stdout.String(), err)
	}
	if shown.Name != account.DefaultName || !shown.Active {
		t.Errorf("show JSON = %+v", shown)
	}
	if strings.Contains(h.stdout.String(), accountTestToken) || strings.Contains(h.stderr.String(), accountTestToken) {
		t.Error("account show leaked the token")
	}
}

func TestAccountAddUseAndRemove(t *testing.T) {
	h := newHarness(t)
	var signedIn, cleared []string
	stubAccountSeams(t,
		func(name string) error { signedIn = append(signedIn, name); return nil },
		func(name string) error { cleared = append(cleared, name); return nil },
	)
	r := testAccountRegistry(t, h)

	if code := h.run(t, "", "account", "add", "alice", "--email", "alice@example.com"); code != 0 {
		t.Fatalf("account add exit = %d, stderr=%q", code, h.stderr.String())
	}
	if len(signedIn) != 1 || signedIn[0] != "alice" {
		t.Errorf("sign-in seam calls = %v, want [alice]", signedIn)
	}
	if !strings.Contains(h.stderr.String(), "human-only") {
		t.Errorf("add did not report human-only OAuth: %q", h.stderr.String())
	}
	p, err := r.Get("alice")
	if err != nil || p.Email != "alice@example.com" {
		t.Fatalf("alice profile = %+v, %v", p, err)
	}
	// add does not silently switch the active account.
	if active, err := r.Active(); err != nil || active != account.DefaultName {
		t.Fatalf("active after add = %q, %v", active, err)
	}

	if code := h.run(t, "", "account", "use", "alice"); code != 0 {
		t.Fatalf("account use exit = %d, stderr=%q", code, h.stderr.String())
	}
	if active, err := r.Active(); err != nil || active != "alice" {
		t.Fatalf("active after use = %q, %v", active, err)
	}

	// The active account needs an explicit override.
	if code := h.run(t, "", "account", "remove", "alice"); code != 2 {
		t.Fatalf("remove active exit = %d, want 2; stderr=%q", code, h.stderr.String())
	}
	if !strings.Contains(h.stderr.String(), "--force") {
		t.Errorf("remove error lacks --force guidance: %q", h.stderr.String())
	}
	if code := h.run(t, "", "account", "remove", "alice", "--force"); code != 0 {
		t.Fatalf("remove --force exit = %d, stderr=%q", code, h.stderr.String())
	}
	if len(cleared) != 1 || cleared[0] != "alice" {
		t.Errorf("clear seam calls = %v, want [alice]", cleared)
	}
	if _, err := r.Get("alice"); !errors.Is(err, account.ErrNotFound) {
		t.Fatalf("alice still present: %v", err)
	}
	if active, err := r.Active(); err != nil || active != account.DefaultName {
		t.Fatalf("active after remove = %q, %v", active, err)
	}
}

func TestAccountRemoveNeverDeletesLast(t *testing.T) {
	h := newHarness(t)
	stubAccountSeams(t, func(string) error { return nil }, func(string) error { return nil })
	r := testAccountRegistry(t, h)
	if code := h.run(t, "", "account", "remove", account.DefaultName, "--force"); code != 2 {
		t.Fatalf("remove last exit = %d, want 2; stderr=%q", code, h.stderr.String())
	}
	if _, err := r.Get(account.DefaultName); err != nil {
		t.Fatalf("last account was removed: %v", err)
	}
}

func TestAccountAddReportsHumanOnlySignInFailure(t *testing.T) {
	h := newHarness(t)
	stubAccountSeams(t, func(string) error { return auth.ErrNoAuthCode }, func(string) error { return nil })
	r := testAccountRegistry(t, h)
	if code := h.run(t, "", "account", "add", "bob"); code != 1 {
		t.Fatalf("add with failed sign-in exit = %d, stderr=%q", code, h.stderr.String())
	}
	if !strings.Contains(h.stderr.String(), "human-only") || !strings.Contains(h.stderr.String(), "account use bob") {
		t.Errorf("missing sign-in guidance: %q", h.stderr.String())
	}
	if _, err := r.Get("bob"); err != nil {
		t.Fatalf("profile was lost after sign-in failure: %v", err)
	}
}

// P2-1 (add): an explicitly set --provider that conflicts with the
// effective global provider (--auth/COLAB_AUTH, here injected as
// d.Config.AuthProvider exactly as root resolves it) is a usage error
// naming both values; no profile is recorded and no sign-in runs.
func TestAccountAddRejectsConflictingProviderFlag(t *testing.T) {
	for _, tc := range []struct {
		name   string
		global auth.AuthProvider
		flag   string
	}{
		{"adc global oauth2 flag", auth.AuthADC, "oauth2"},
		{"oauth2 global adc flag", auth.AuthOAuth2, "adc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.deps.Config.AuthProvider = tc.global
			var signedIn []string
			stubAccountSeams(t,
				func(name string) error { signedIn = append(signedIn, name); return nil },
				func(string) error { return nil })
			r := testAccountRegistry(t, h)
			if code := h.run(t, "", "account", "add", "alice", "--provider", tc.flag); code != 2 {
				t.Fatalf("conflicting add exit = %d, want 2; stderr=%q", code, h.stderr.String())
			}
			stderr := h.stderr.String()
			if !strings.Contains(stderr, tc.flag) || !strings.Contains(stderr, string(tc.global)) {
				t.Errorf("conflict error %q must name both providers (%q and %q)", stderr, tc.flag, tc.global)
			}
			if len(signedIn) != 0 {
				t.Errorf("sign-in ran for a refused add: %v", signedIn)
			}
			if _, err := r.Get("alice"); !errors.Is(err, account.ErrNotFound) {
				t.Fatalf("refused add recorded a profile: %v", err)
			}
		})
	}
}

// P2-1 (add): the profile records the EFFECTIVE provider, not the
// subcommand flag's oauth2 default. Under a global adc provider the
// stored Provider is "adc" and the banner must not claim interactive
// OAuth consent; an adc add also creates no per-account oauth token
// file. A matching explicit --provider is accepted.
func TestAccountAddRecordsEffectiveProvider(t *testing.T) {
	for _, tc := range []struct {
		name   string
		global auth.AuthProvider
		args   []string
		want   auth.AuthProvider
	}{
		{"adc global no flag", auth.AuthADC, nil, auth.AuthADC},
		{"adc global matching flag", auth.AuthADC, []string{"--provider", "adc"}, auth.AuthADC},
		{"oauth2 global no flag", auth.AuthOAuth2, nil, auth.AuthOAuth2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.deps.Config.AuthProvider = tc.global
			stubAccountSeams(t, func(string) error { return nil }, func(string) error { return nil })
			r := testAccountRegistry(t, h)
			args := append([]string{"account", "add", "alice"}, tc.args...)
			if code := h.run(t, "", args...); code != 0 {
				t.Fatalf("add exit = %d, stderr=%q", code, h.stderr.String())
			}
			p, err := r.Get("alice")
			if err != nil {
				t.Fatal(err)
			}
			if p.Provider != tc.want.String() {
				t.Fatalf("stored provider = %q, want effective %q", p.Provider, tc.want)
			}
			stderr := h.stderr.String()
			if tc.want == auth.AuthADC {
				if strings.Contains(stderr, "Sign-in needs interactive OAuth consent") {
					t.Errorf("adc add claimed interactive OAuth consent: %q", stderr)
				}
				if !strings.Contains(stderr, "shared gcloud ADC") {
					t.Errorf("adc add banner lacks the shared-ADC wording: %q", stderr)
				}
				if _, err := os.Stat(filepath.Join(h.dir, account.TokenFileName("alice"))); !os.IsNotExist(err) {
					t.Errorf("adc add created a per-account oauth token file: %v", err)
				}
			} else if !strings.Contains(stderr, "human-only") {
				t.Errorf("oauth2 add lost its human-only consent banner: %q", stderr)
			}
		})
	}
}

// P2-1 (clear): account remove clears by the REMOVED profile's stored
// Provider, read before deletion — an oauth2 profile under a global adc
// invocation still clears as oauth2 (its oauth_token:alice entry, proven
// deletable under a fake keyring in internal/auth), and an adc profile
// under a global oauth2 invocation clears as adc (no per-account entry).
func TestAccountRemoveClearsByStoredProfileProvider(t *testing.T) {
	for _, tc := range []struct {
		name   string
		global auth.AuthProvider
		stored auth.AuthProvider
	}{
		{"oauth2 profile under global adc", auth.AuthADC, auth.AuthOAuth2},
		{"adc profile under global oauth2", auth.AuthOAuth2, auth.AuthADC},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.deps.Config.AuthProvider = tc.global
			oldSignIn, oldClear, oldLookup := accountSignIn, accountClearToken, accountLookupEmail
			t.Cleanup(func() { accountSignIn, accountClearToken, accountLookupEmail = oldSignIn, oldClear, oldLookup })
			accountSignIn = func(_ context.Context, _ *app.Deps, _ string) error { return nil }
			accountLookupEmail = func(_ context.Context, _ *app.Deps, _ string) (string, error) { return "", nil }
			var gotName string
			var gotProvider auth.AuthProvider
			accountClearToken = func(_ context.Context, _ *app.Deps, name string, provider auth.AuthProvider) error {
				gotName, gotProvider = name, provider
				return nil
			}
			r := testAccountRegistry(t, h)
			if err := r.Add(account.Profile{Name: "alice", Provider: tc.stored.String()}); err != nil {
				t.Fatal(err)
			}
			if code := h.run(t, "", "account", "remove", "alice"); code != 0 {
				t.Fatalf("remove exit = %d, stderr=%q", code, h.stderr.String())
			}
			if gotName != "alice" || gotProvider != tc.stored {
				t.Fatalf("clear called for (%q, %q), want (alice, stored %q) despite global %q",
					gotName, gotProvider, tc.stored, tc.global)
			}
			if _, err := r.Get("alice"); !errors.Is(err, account.ErrNotFound) {
				t.Fatalf("alice still present after remove: %v", err)
			}
		})
	}
}

// P2-2: removing a non-active named account while another named account
// is active must delete history/<removed>/ from the config-dir history
// base — never a path derived from the active account's HistoryDir —
// and must leave the active account's history intact.
func TestAccountRemoveHistoryBaseFromConfigDir(t *testing.T) {
	h := newHarness(t)
	stubAccountSeams(t, func(string) error { return nil }, func(string) error { return nil })
	r := testAccountRegistry(t, h)
	for _, name := range []string{"alice", "bob"} {
		if err := r.Add(account.Profile{Name: name, Provider: "oauth2"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.SetActive("alice"); err != nil {
		t.Fatal(err)
	}
	// Simulate app.New's per-account wiring for active alice: HistoryDir
	// points inside alice's own history tree.
	h.deps.Account = "alice"
	h.deps.ConfigDir = h.dir
	h.deps.HistoryDir = filepath.Join(h.dir, "history", "alice")

	bobHist := filepath.Join(h.dir, "history", "bob")
	aliceHist := filepath.Join(h.dir, "history", "alice")
	for path, body := range map[string]string{
		filepath.Join(bobHist, "x.jsonl"):   "{}\n",
		filepath.Join(aliceHist, "y.jsonl"): "{}\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if code := h.run(t, "", "account", "remove", "bob"); code != 0 {
		t.Fatalf("remove bob exit = %d, stderr=%q", code, h.stderr.String())
	}
	if _, err := os.Stat(bobHist); !os.IsNotExist(err) {
		t.Fatalf("removed account's history tree still present (%v)", err)
	}
	if _, err := os.Stat(filepath.Join(aliceHist, "y.jsonl")); err != nil {
		t.Fatalf("active account's history was damaged by removing bob: %v", err)
	}
	if _, err := r.Get("bob"); !errors.Is(err, account.ErrNotFound) {
		t.Fatalf("bob profile still present: %v", err)
	}
}

// P3-2: removal warns about still-tracked local sessions BEFORE the
// credential is cleared, so the user sees the orphan risk while refusal
// is still possible.
func TestAccountRemoveWarnsBeforeClearingToken(t *testing.T) {
	h := newHarness(t)
	r := testAccountRegistry(t, h)
	if err := r.Add(account.Profile{Name: "alice", Provider: "oauth2"}); err != nil {
		t.Fatal(err)
	}
	aliceStore, err := state.NewStore(filepath.Join(h.dir, account.SessionsFileName("alice")))
	if err != nil {
		t.Fatal(err)
	}
	if err := aliceStore.Put(state.Session{Name: "vm-alice"}); err != nil {
		t.Fatal(err)
	}
	oldSignIn, oldClear, oldLookup := accountSignIn, accountClearToken, accountLookupEmail
	t.Cleanup(func() { accountSignIn, accountClearToken, accountLookupEmail = oldSignIn, oldClear, oldLookup })
	accountSignIn = func(_ context.Context, _ *app.Deps, _ string) error { return nil }
	accountLookupEmail = func(_ context.Context, _ *app.Deps, _ string) (string, error) { return "", nil }
	var stderrAtClear string
	accountClearToken = func(_ context.Context, _ *app.Deps, _ string, _ auth.AuthProvider) error {
		stderrAtClear = h.stderr.String()
		return nil
	}
	if code := h.run(t, "", "account", "remove", "alice"); code != 0 {
		t.Fatalf("remove exit = %d, stderr=%q", code, h.stderr.String())
	}
	if !strings.Contains(stderrAtClear, "vm-alice") {
		t.Fatalf("orphan warning had not been printed when the token was cleared; stderr at clear = %q", stderrAtClear)
	}
}

// P3-2: an unreadable (corrupt) per-account session store is a hard stop
// without --force — profile and token stay intact — and a surfaced warning
// with --force, never a silent swallow followed by deletion.
func TestAccountRemoveRefusesOnCorruptSessionStore(t *testing.T) {
	h := newHarness(t)
	r := testAccountRegistry(t, h)
	if err := r.Add(account.Profile{Name: "alice", Provider: "oauth2"}); err != nil {
		t.Fatal(err)
	}
	corrupt := filepath.Join(h.dir, account.SessionsFileName("alice"))
	if err := os.WriteFile(corrupt, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	var cleared []string
	stubAccountSeams(t,
		func(string) error { return nil },
		func(name string) error { cleared = append(cleared, name); return nil })

	if code := h.run(t, "", "account", "remove", "alice"); code != 1 {
		t.Fatalf("remove with corrupt store exit = %d, want 1; stderr=%q", code, h.stderr.String())
	}
	if len(cleared) != 0 {
		t.Fatalf("token was cleared despite the refused removal: %v", cleared)
	}
	if _, err := r.Get("alice"); err != nil {
		t.Fatalf("profile was removed despite the refusal: %v", err)
	}
	if !strings.Contains(h.stderr.String(), "could not be read") {
		t.Fatalf("refusal did not surface the store error: %q", h.stderr.String())
	}

	if code := h.run(t, "", "account", "remove", "alice", "--force"); code != 0 {
		t.Fatalf("remove --force exit = %d, stderr=%q", code, h.stderr.String())
	}
	if len(cleared) != 1 || cleared[0] != "alice" {
		t.Fatalf("clear calls = %v, want [alice] after --force", cleared)
	}
	if !strings.Contains(h.stderr.String(), "could not be read") {
		t.Fatalf("--force removal swallowed the store error: %q", h.stderr.String())
	}
	if _, err := r.Get("alice"); !errors.Is(err, account.ErrNotFound) {
		t.Fatalf("alice still present after --force removal: %v", err)
	}
}

// P3-3: removing default cleans its local state (sessions with proxy
// tokens, settings, token file, flat history) like a named account, so a
// re-added default starts empty instead of resurrecting the previous
// incarnation. Named accounts' history survives.
func TestAccountRemoveDefaultCleansLocalState(t *testing.T) {
	h := newHarness(t)
	stubAccountSeams(t, func(string) error { return nil }, func(string) error { return nil })
	r := testAccountRegistry(t, h)
	if err := r.Add(account.Profile{Name: "alice", Provider: "oauth2"}); err != nil {
		t.Fatal(err)
	}
	defStore, err := state.NewStore(filepath.Join(h.dir, account.SessionsFileName(account.DefaultName)))
	if err != nil {
		t.Fatal(err)
	}
	if err := defStore.Put(state.Session{Name: "vm-old"}); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{
		filepath.Join(h.dir, account.SettingsFileName(account.DefaultName)): "{}",
		filepath.Join(h.dir, account.TokenFileName(account.DefaultName)):    "{}",
		filepath.Join(h.dir, "history", "vm-old.jsonl"):                     "{}\n",
		filepath.Join(h.dir, "history", "alice", "keep.jsonl"):              "{}\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if code := h.run(t, "", "account", "remove", account.DefaultName, "--force"); code != 0 {
		t.Fatalf("remove default exit = %d, stderr=%q", code, h.stderr.String())
	}
	for _, p := range []string{
		filepath.Join(h.dir, account.SessionsFileName(account.DefaultName)),
		filepath.Join(h.dir, account.SettingsFileName(account.DefaultName)),
		filepath.Join(h.dir, account.TokenFileName(account.DefaultName)),
		filepath.Join(h.dir, "history", "vm-old.jsonl"),
	} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("default-account leftover %q present after removal (%v)", p, err)
		}
	}
	if _, err := os.Stat(filepath.Join(h.dir, "history", "alice", "keep.jsonl")); err != nil {
		t.Errorf("named account history damaged by default removal: %v", err)
	}
	// Re-adding default starts from an empty store.
	if code := h.run(t, "", "account", "add", account.DefaultName); code != 0 {
		t.Fatalf("re-add default exit = %d, stderr=%q", code, h.stderr.String())
	}
	fresh, err := state.NewStore(filepath.Join(h.dir, account.SessionsFileName(account.DefaultName)))
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := fresh.List()
	if err != nil || len(sessions) != 0 {
		t.Fatalf("re-added default resurrected sessions: %+v, %v", sessions, err)
	}
}

// P3-6: with no resolved Account on the injected Deps and no env override,
// currentAccountName falls back to the registry's persisted active
// profile instead of silently targeting default.
func TestCurrentAccountNameFallsBackToRegistryActive(t *testing.T) {
	h := newHarness(t)
	t.Setenv("GOLAB_ACCOUNT", "")
	stubAccountSeams(t, func(string) error { return nil }, func(string) error { return nil })
	r := testAccountRegistry(t, h)
	if err := r.Add(account.Profile{Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	if err := r.SetActive("alice"); err != nil {
		t.Fatal(err)
	}
	h.deps.Account = ""
	if got := currentAccountName(h.deps); got != "alice" {
		t.Fatalf("currentAccountName = %q, want registry-active alice", got)
	}
	if got := currentAccountName(&app.Deps{Accounts: r}); got != "alice" {
		t.Fatalf("currentAccountName with injected registry = %q, want alice", got)
	}
	if code := h.run(t, "", "account", "show"); code != 0 {
		t.Fatalf("show exit = %d, stderr=%q", code, h.stderr.String())
	}
	if !strings.Contains(h.stdout.String(), "Name: alice") {
		t.Fatalf("show targeted the wrong profile: %q", h.stdout.String())
	}
}

// P3-4: account show reports the sessions file this invocation actually
// opened for the active account (d.Store.Path()), not the derived path an
// explicit --config override replaced.
func TestAccountShowReportsOpenedSessionsPath(t *testing.T) {
	h := newHarness(t)
	t.Setenv("GOLAB_ACCOUNT", "")
	custom := filepath.Join(h.dir, "custom-sessions.json")
	store, err := state.NewStore(custom)
	if err != nil {
		t.Fatal(err)
	}
	h.deps.Store = store
	if code := h.run(t, "", "account", "show"); code != 0 {
		t.Fatalf("show exit = %d, stderr=%q", code, h.stderr.String())
	}
	if !strings.Contains(h.stdout.String(), custom) {
		t.Fatalf("show did not report the opened store path %q: %q", custom, h.stdout.String())
	}
}

// P3-9: a corrupt per-account store aborts status --all-accounts with the
// profile named (no silent skip, no panic).
func TestStatusAllAccountsCorruptProfileFails(t *testing.T) {
	h := newHarness(t)
	r := testAccountRegistry(t, h)
	if err := r.Add(account.Profile{Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.dir, account.SessionsFileName("alice")), []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := h.run(t, "", "status", "--all-accounts"); code != 1 {
		t.Fatalf("status --all-accounts exit = %d, want 1; stderr=%q", code, h.stderr.String())
	}
	if !strings.Contains(h.stderr.String(), "alice") {
		t.Fatalf("error did not name the corrupt profile: %q", h.stderr.String())
	}
}

func TestAccountEnvOverrideSelectsProfile(t *testing.T) {
	h := newHarness(t)
	stubAccountSeams(t, func(string) error { return nil }, func(string) error { return nil })
	r := testAccountRegistry(t, h)
	if err := r.Add(account.Profile{Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOLAB_ACCOUNT", "alice")
	if code := h.run(t, "", "account", "show"); code != 0 {
		t.Fatalf("show with env override exit = %d, stderr=%q", code, h.stderr.String())
	}
	if !strings.Contains(h.stdout.String(), "alice") {
		t.Errorf("env override not reflected: %q", h.stdout.String())
	}
}
