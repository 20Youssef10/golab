package app

// No upstream Python port: account-aware composition is a golab extension.
// These tests prove the composition root resolves the active profile before
// building the session store, without moving or rewriting legacy files.

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/20Youssef10/golab/internal/account"
	"github.com/20Youssef10/golab/internal/auth"
	"github.com/20Youssef10/golab/internal/logx"
	"github.com/20Youssef10/golab/internal/state"
)

func TestAppNewAdoptsLegacyInstallAsDefault(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("COLAB_CONFIG_DIR", dir)
	t.Setenv("COLAB_SESSIONS_FILE", "")
	t.Setenv("GOLAB_ACCOUNT", "")
	legacyToken := []byte(`{"refresh_token":"do-not-log-me"}`)
	legacySessions := []byte("{\n  \"schema_version\": 1,\n  \"s1\": {\"name\": \"s1\"}\n}\n")
	if err := os.WriteFile(filepath.Join(dir, account.TokenFileName(account.DefaultName)), legacyToken, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, account.SessionsFileName(account.DefaultName)), legacySessions, 0o600); err != nil {
		t.Fatal(err)
	}

	d, err := New(context.Background(), Config{})
	if err != nil {
		t.Fatal(err)
	}
	if d.Account != account.DefaultName {
		t.Errorf("resolved account = %q, want default", d.Account)
	}
	if got, want := d.Store.Path(), filepath.Join(dir, "sessions.json"); got != want {
		t.Errorf("store path = %q, want %q", got, want)
	}
	sessions, err := d.Store.List()
	if err != nil || len(sessions) != 1 {
		t.Fatalf("legacy session not visible: %+v, %v", sessions, err)
	}
	reg, err := account.New(filepath.Join(dir, account.FileName))
	if err != nil {
		t.Fatal(err)
	}
	f, err := reg.Load()
	if err != nil || f.Active != account.DefaultName || len(f.Profiles) != 1 {
		t.Fatalf("registry = %+v, %v", f, err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "oauth_token.json")); err != nil || string(b) != string(legacyToken) {
		t.Errorf("legacy token changed: %q, %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "sessions.json")); err != nil || string(b) != string(legacySessions) {
		t.Errorf("legacy sessions changed: %q, %v", b, err)
	}
}

func TestAppNewIsolatesNamedAccountStore(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("COLAB_CONFIG_DIR", dir)
	t.Setenv("COLAB_SESSIONS_FILE", "")
	t.Setenv("GOLAB_ACCOUNT", "")
	legacySessions := []byte("{\n  \"schema_version\": 1,\n  \"s1\": {\"name\": \"s1\"}\n}\n")
	if err := os.WriteFile(filepath.Join(dir, "sessions.json"), legacySessions, 0o600); err != nil {
		t.Fatal(err)
	}
	reg, err := account.New(filepath.Join(dir, account.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Ensure(); err != nil {
		t.Fatal(err)
	}
	if err := reg.Add(account.Profile{Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetActive("alice"); err != nil {
		t.Fatal(err)
	}

	d, err := New(context.Background(), Config{})
	if err != nil {
		t.Fatal(err)
	}
	if d.Account != "alice" {
		t.Fatalf("resolved account = %q, want alice", d.Account)
	}
	if got, want := d.Store.Path(), filepath.Join(dir, "sessions_alice.json"); got != want {
		t.Errorf("store path = %q, want %q", got, want)
	}
	// The named account starts with an isolated store; legacy sessions remain.
	if sessions, err := d.Store.List(); err != nil || len(sessions) != 0 {
		t.Fatalf("named store is not isolated: %+v, %v", sessions, err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "sessions.json")); err != nil || string(b) != string(legacySessions) {
		t.Errorf("legacy sessions changed: %q, %v", b, err)
	}
	if err := d.Store.Put(state.Session{Name: "alice-only"}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "sessions.json")); err != nil || string(b) != string(legacySessions) {
		t.Errorf("named write leaked into legacy sessions: %q, %v", b, err)
	}
}

func TestAppNewAccountOverridePrecedence(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("COLAB_CONFIG_DIR", dir)
	t.Setenv("COLAB_SESSIONS_FILE", "")
	t.Setenv("GOLAB_ACCOUNT", "alice")
	reg, err := account.New(filepath.Join(dir, account.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Ensure(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alice", "bob"} {
		if err := reg.Add(account.Profile{Name: name}); err != nil {
			t.Fatal(err)
		}
	}

	// GOLAB_ACCOUNT wins over the registry's active profile.
	d, err := New(context.Background(), Config{})
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Store.Path(); got != filepath.Join(dir, "sessions_alice.json") {
		t.Errorf("env override store = %q", got)
	}
	// An explicit Config.Account (the --account flag) wins over the env.
	d, err = New(context.Background(), Config{Account: "bob"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Account != "bob" || d.Store.Path() != filepath.Join(dir, "sessions_bob.json") {
		t.Fatalf("flag override = %q at %q", d.Account, d.Store.Path())
	}
}

// P2-1 completion: a stored profile's Provider/Scopes are authoritative
// for later invocations when no flag was explicitly changed — an adc/minimal
// profile under the default oauth2/full globals builds an ADC provider with
// the minimal scope mode. An explicitly changed --auth/--scopes flag
// (AuthProviderExplicit/ScopesExplicit, as root sets from flag Changed)
// wins over the profile. Provider kind is asserted through the TokenClearer
// seam the existing factory tests use (adc implements no per-account token
// clearing; oauth2 does).
func TestAppNewHonoursStoredProfileProviderAndScopes(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("COLAB_SESSIONS_FILE", "")
	t.Setenv("GOLAB_ACCOUNT", "")
	reg, err := account.New(filepath.Join(dir, account.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Ensure(); err != nil {
		t.Fatal(err)
	}
	if err := reg.Add(account.Profile{Name: "alice", Provider: "adc", Scopes: auth.MinimalScopesList()}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetActive("alice"); err != nil {
		t.Fatal(err)
	}

	// No explicit flags: the profile wins over the oauth2/full globals.
	d, err := New(context.Background(), Config{ConfigDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := d.Auth.(auth.TokenClearer); ok {
		t.Fatal("active adc profile built an oauth2 (token-clearing) provider from the global default")
	}
	if got := d.EffectiveScopeMode("alice"); got != auth.ScopeModeMinimal {
		t.Fatalf("effective scopes for alice = %q, want stored minimal profile", got)
	}
	if got := d.EffectiveAuthProvider("alice"); got != auth.AuthADC {
		t.Fatalf("effective provider for alice = %q, want stored adc profile", got)
	}
	// The factory honours the same profile for the named account.
	p, err := d.NewAuthProvider(dir, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.(auth.TokenClearer); ok {
		t.Fatal("factory built an oauth2 provider for the stored adc profile under a global oauth2")
	}

	// Explicitly changed flags win over the stored profile, in New and in
	// the factory alike.
	dExplicit, err := New(context.Background(), Config{
		ConfigDir:            dir,
		AuthProvider:         auth.AuthOAuth2,
		AuthProviderExplicit: true,
		Scopes:               auth.ScopeModeFull,
		ScopesExplicit:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := dExplicit.Auth.(auth.TokenClearer); !ok {
		t.Fatal("explicit --auth=oauth2 did not override the stored adc profile in New")
	}
	if got := dExplicit.EffectiveScopeMode("alice"); got != auth.ScopeModeFull {
		t.Fatalf("explicit --scopes=full effective mode = %q, want full", got)
	}
	pExplicit, err := dExplicit.NewAuthProvider(dir, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := pExplicit.(auth.TokenClearer); !ok {
		t.Fatal("explicit --auth=oauth2 did not override the stored adc profile in the factory")
	}

	// The factory also resolves the profile from its configDir argument
	// when the Deps carries no registry (injected-deps shape).
	bare := &Deps{Config: Config{AuthProvider: auth.AuthOAuth2}}
	pBare, err := bare.NewAuthProvider(dir, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := pBare.(auth.TokenClearer); ok {
		t.Fatal("factory with configDir registry did not honour the stored adc profile")
	}
}

// P3-4: an explicit sessions override (--config / COLAB_SESSIONS_FILE) with
// a named account is refused — it would share one sessions file across
// accounts. The default account may still use an explicit override.
func TestAppNewRefusesSessionsOverrideForNamedAccount(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GOLAB_ACCOUNT", "")
	reg, err := account.New(filepath.Join(dir, account.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Ensure(); err != nil {
		t.Fatal(err)
	}
	if err := reg.Add(account.Profile{Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetActive("alice"); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(dir, "shared.json")

	t.Setenv("COLAB_SESSIONS_FILE", shared)
	if _, err := New(context.Background(), Config{ConfigDir: dir}); err == nil {
		t.Fatal("COLAB_SESSIONS_FILE with a named account was silently accepted")
	} else if !strings.Contains(err.Error(), "cannot be combined") {
		t.Fatalf("refusal error = %v, want it to explain the combination is refused", err)
	}

	t.Setenv("COLAB_SESSIONS_FILE", "")
	if _, err := New(context.Background(), Config{ConfigDir: dir, SessionsFile: shared}); err == nil {
		t.Fatal("--config sessions override with a named account was silently accepted")
	}

	// The default account keeps the documented override behaviour.
	if err := reg.SetActive(account.DefaultName); err != nil {
		t.Fatal(err)
	}
	t.Setenv("COLAB_SESSIONS_FILE", shared)
	d, err := New(context.Background(), Config{ConfigDir: dir})
	if err != nil {
		t.Fatalf("default account with sessions override refused: %v", err)
	}
	if got := d.Store.Path(); got != shared {
		t.Fatalf("default override store path = %q, want %q", got, shared)
	}
}

// P3-4 (whitespace): a whitespace-only COLAB_SESSIONS_FILE is no override
// (one trimmed emptiness test shared by the refusal and the derivation).
// Before the fix it slipped between the trimmed refusal test and the raw
// derivation test, so a named account silently landed on the default
// account's sessions file. It must now derive the named account's own
// store. (The scan's fix direction — "one trimmed emptiness test for both
// branches" — makes whitespace equivalent to unset; it does not make it a
// refused override. The store-path assertion pins exactly that.)
func TestAppNewWhitespaceSessionsEnvExtractsNamedStore(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GOLAB_ACCOUNT", "")
	reg, err := account.New(filepath.Join(dir, account.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Ensure(); err != nil {
		t.Fatal(err)
	}
	if err := reg.Add(account.Profile{Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetActive("alice"); err != nil {
		t.Fatal(err)
	}

	t.Setenv("COLAB_SESSIONS_FILE", "   ")
	d, err := New(context.Background(), Config{ConfigDir: dir})
	if err != nil {
		t.Fatalf("whitespace COLAB_SESSIONS_FILE with a named account refused: %v; want it treated as no override", err)
	}
	want := filepath.Join(dir, account.SessionsFileName("alice"))
	if got := d.Store.Path(); got != want {
		t.Fatalf("named-account store path = %q, want derived %q (whitespace env must not fall through to the default account's sessions.json)", got, want)
	}
}

func TestAppNewUnknownAccountAborts(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("COLAB_CONFIG_DIR", dir)
	t.Setenv("COLAB_SESSIONS_FILE", "")
	t.Setenv("GOLAB_ACCOUNT", "ghost")
	reg, err := account.New(filepath.Join(dir, account.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Ensure(); err != nil {
		t.Fatal(err)
	}
	if _, err := New(context.Background(), Config{}); err == nil {
		t.Fatal("unknown account was silently accepted")
	}
}

func TestAppNewRejectsUnsafeAccountName(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("COLAB_CONFIG_DIR", dir)
	t.Setenv("COLAB_SESSIONS_FILE", "")
	if _, err := New(context.Background(), Config{Account: "../escape"}); err == nil {
		t.Fatal("traversal account name was accepted")
	}
}

// Branch coverage for the Wave D resolution helpers (also lifts the app
// coverage ratchet): nil Deps, env/registry/ConfigDir fallbacks in
// CurrentAccountName, unreadable-registry fallback, and profileFor /
// resolveEffectiveAuth edges (empty name, missing profile, unparsable
// stored provider).
func TestCurrentAccountNameAndEffectiveResolutionBranches(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GOLAB_ACCOUNT", "")
	reg, err := account.New(filepath.Join(dir, account.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Ensure(); err != nil {
		t.Fatal(err)
	}
	if err := reg.Add(account.Profile{Name: "alice", Provider: "adc", Scopes: auth.MinimalScopesList()}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Add(account.Profile{Name: "carol", Provider: "bogus-provider"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetActive("alice"); err != nil {
		t.Fatal(err)
	}

	var nilDeps *Deps
	if got := nilDeps.CurrentAccountName(); got != account.DefaultName {
		t.Fatalf("nil Deps CurrentAccountName = %q, want default", got)
	}
	t.Setenv("GOLAB_ACCOUNT", "envacct")
	if got := nilDeps.CurrentAccountName(); got != "envacct" {
		t.Fatalf("nil Deps with env CurrentAccountName = %q, want envacct", got)
	}
	t.Setenv("GOLAB_ACCOUNT", "")

	if got := (&Deps{Account: " alice "}).CurrentAccountName(); got != "alice" {
		t.Fatalf("explicit Account CurrentAccountName = %q, want alice (trimmed)", got)
	}
	t.Setenv("GOLAB_ACCOUNT", "carol")
	if got := (&Deps{Accounts: reg}).CurrentAccountName(); got != "carol" {
		t.Fatalf("env must beat registry Active, got %q", got)
	}
	t.Setenv("GOLAB_ACCOUNT", "")
	if got := (&Deps{Accounts: reg}).CurrentAccountName(); got != "alice" {
		t.Fatalf("registry Active fallback = %q, want alice", got)
	}
	if got := (&Deps{ConfigDir: dir}).CurrentAccountName(); got != "alice" {
		t.Fatalf("ConfigDir registry fallback = %q, want alice", got)
	}

	badPath := filepath.Join(t.TempDir(), account.FileName)
	if err := os.WriteFile(badPath, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	badReg, err := account.New(badPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := (&Deps{Accounts: badReg}).CurrentAccountName(); got != account.DefaultName {
		t.Fatalf("unreadable registry CurrentAccountName = %q, want default", got)
	}

	bare := &Deps{Config: Config{AuthProvider: auth.AuthOAuth2, Scopes: auth.ScopeModeMinimal}, ConfigDir: dir}
	if got := bare.EffectiveAuthProvider("alice"); got != auth.AuthADC {
		t.Fatalf("ConfigDir profile provider = %q, want adc", got)
	}
	if got := bare.EffectiveAuthProvider(""); got != auth.AuthOAuth2 {
		t.Fatalf("empty name provider = %q, want global oauth2", got)
	}
	if got := bare.EffectiveAuthProvider("missing"); got != auth.AuthOAuth2 {
		t.Fatalf("missing profile provider = %q, want global oauth2", got)
	}
	if got := bare.EffectiveAuthProvider("carol"); got != auth.AuthOAuth2 {
		t.Fatalf("unparsable stored provider = %q, want global oauth2 (ignored)", got)
	}
	if got := bare.EffectiveScopeMode("missing"); got != auth.ScopeModeMinimal {
		t.Fatalf("missing profile scopes = %q, want global minimal", got)
	}
	if got := bare.EffectiveScopeMode("alice"); got != auth.ScopeModeMinimal {
		t.Fatalf("stored profile scopes = %q, want minimal", got)
	}
}

// P3-12: a corrupt registry must be visible, not silently swallowed —
// profileFor logs non-NotFound lookup errors at Debug before falling back
// to invocation-global values, while ErrNotFound (no such profile) stays
// silent. The fallback result itself is unchanged (nil profile).
func TestProfileForLogsCorruptRegistryButNotMissingProfile(t *testing.T) {
	dir := t.TempDir()
	goodReg, err := account.New(filepath.Join(dir, account.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := goodReg.Ensure(); err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	logger := slog.New(logx.NewHandler(&logs, true))

	// Missing profile: silent fallback, no log line.
	missing := &Deps{Accounts: goodReg, Log: logger}
	if p := missing.profileFor("ghost"); p != nil {
		t.Fatalf("missing profile = %+v, want nil fallback", p)
	}
	if logs.Len() != 0 {
		t.Fatalf("missing profile logged %q; want silence for ErrNotFound", logs.String())
	}

	// Corrupt registry: still nil fallback, but the failure is logged.
	badPath := filepath.Join(t.TempDir(), account.FileName)
	if err := os.WriteFile(badPath, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	badReg, err := account.New(badPath)
	if err != nil {
		t.Fatal(err)
	}
	corrupt := &Deps{Accounts: badReg, Log: logger}
	if p := corrupt.profileFor("alice"); p != nil {
		t.Fatalf("corrupt-registry profile = %+v, want nil fallback", p)
	}
	out := logs.String()
	if !strings.Contains(out, "profile lookup failed") || !strings.Contains(out, "alice") {
		t.Fatalf("corrupt registry produced no Debug log: %q", out)
	}
}
