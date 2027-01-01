// Package app is the composition root: it wires authentication, state,
// control-plane, data-plane and rendering into the dependencies used by
// internal/cli. Nothing outside cli imports it.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/20Youssef10/golab/internal/account"
	"github.com/20Youssef10/golab/internal/auth"
	"github.com/20Youssef10/golab/internal/colabapi"
	"github.com/20Youssef10/golab/internal/contents"
	"github.com/20Youssef10/golab/internal/history"
	"github.com/20Youssef10/golab/internal/logx"
	"github.com/20Youssef10/golab/internal/platform"
	"github.com/20Youssef10/golab/internal/render"
	"github.com/20Youssef10/golab/internal/runtime"
	"github.com/20Youssef10/golab/internal/state"
	"github.com/20Youssef10/golab/internal/trace"
	"github.com/20Youssef10/golab/internal/update"
	"github.com/20Youssef10/golab/internal/version"
)

// TokenRefreshMargin is the headroom before proxy-token expiry (docs/01 §5).
const TokenRefreshMargin = 5 * time.Minute

// Config carries only values, never a command or a session store.
type Config struct {
	ClientOAuthConfigPath string
	SessionsFile          string
	SettingsFile          string
	LogToStderr           bool
	Debug                 bool
	AuthProvider          auth.AuthProvider
	// AuthProviderExplicit records that --auth was actually changed on this
	// invocation's command line (set by root from the flag's Changed state).
	// Resolution order for a profile's provider is: an explicit factory
	// override (clear-by-profile), then this explicit flag, then the stored
	// profile Provider, then the invocation-global AuthProvider value
	// (COLAB_AUTH env or the oauth2 default). Env-seeded values alone do
	// NOT override a stored profile (P2-1 completion).
	AuthProviderExplicit bool
	// Scopes selects full (default, upstream-compatible, drivemount-capable)
	// or minimal (no cloud-platform/drive.file, so Drive mount is impossible).
	// The zero value means full.
	Scopes auth.ScopeMode
	// ScopesExplicit is the --scopes counterpart of AuthProviderExplicit:
	// an explicitly changed --scopes flag wins over the stored profile's
	// recorded scope set; otherwise the profile's set (mapped back to a
	// mode) wins over the COLAB_SCOPES env/default value.
	ScopesExplicit bool
	// UsePublicAPI nil means "read from settings.json".
	UsePublicAPI *bool
	// ColabDomain/PublicAPI are normally empty (production defaults). They are
	// injectable for the fake server in integration tests.
	ColabDomain string
	PublicAPI   string

	// HTTP client overrides for the data plane. These must NOT carry the
	// control-plane OAuth bearer token.
	RuntimeHTTPClient  *http.Client
	ContentsHTTPClient *http.Client

	Owner, Repo string // pinned self-update source

	// Account selects the active profile (--account / GOLAB_ACCOUNT). Empty
	// means "use the registry's persisted active profile".
	Account string
	// ConfigDir overrides the config directory (normally platform.ConfigDir()).
	ConfigDir string

	// PromptWriter redirects the interactive OAuth code prompt. The CLI
	// sets it to stderr for structured output so stdout stays byte-clean.
	PromptWriter io.Writer
}

// Deps is the set of dependencies shared by all CLI commands.
type Deps struct {
	Config Config

	// Account is the resolved active profile; Accounts is its registry. The
	// Store below is already scoped to this account's isolated session file.
	Account   string
	Accounts  *account.Registry
	ConfigDir string

	Store         *state.Store
	SettingsStore *state.SettingsStore
	Auth          auth.Provider
	Runtime       runtime.Runtime
	HistoryDir    string
	RenderConfig  render.Config
	// Trace is the optional redacted wire recorder (GOLAB_TRACE / trace cmd).
	Trace *trace.Recorder

	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	Log    *slog.Logger

	mu    sync.Mutex
	colab colabapi.Client
}

// New creates the dependency graph. It performs no network I/O: auth is
// established lazily on the first control-plane call, so `version`/`help`
// work without credentials.
func New(ctx context.Context, cfg Config) (*Deps, error) {
	platform.InstallNetFix()
	// A Windows self-update leaves <exe>.old behind; remove it on the next
	// start. Failure is non-fatal (e.g. permissions) and never removes the
	// running executable.
	if exe, err := os.Executable(); err == nil {
		_ = update.CleanupOld(exe)
	}
	if err := logx.Setup(cfg.LogToStderr, cfg.Debug); err != nil {
		return nil, err
	}
	if cfg.AuthProvider == "" {
		cfg.AuthProvider = auth.DefaultAuthProvider
	}
	if cfg.Owner == "" {
		// Must match the cosign OIDC identity pinned by internal/update/verify.go
		// and the release workflow, or our own signed releases are rejected.
		cfg.Owner = "20Youssef10"
	}
	if cfg.Repo == "" {
		cfg.Repo = "golab"
	}
	var err error
	cfgDir := cfg.ConfigDir
	if cfgDir == "" {
		cfgDir, err = platform.ConfigDir()
		if err != nil {
			return nil, err
		}
	}
	// Adopt a legacy single-user install as account "default" on first use.
	// Ensure never rewrites existing tokens or sessions; it only creates the
	// versioned registry. An explicit --account/GOLAB_ACCOUNT overrides the
	// persisted choice for this one invocation.
	registry, err := account.New(filepath.Join(cfgDir, account.FileName))
	if err != nil {
		return nil, err
	}
	if _, err := registry.Ensure(); err != nil {
		return nil, err
	}
	requested := ConfiguredAccountName(cfg.Account)
	if requested == "" {
		requested, err = registry.Active()
		if err != nil {
			return nil, err
		}
	}
	if err := account.ValidateName(requested); err != nil {
		return nil, fmt.Errorf("app: invalid account: %w", err)
	}
	profile, err := registry.Get(requested)
	if err != nil {
		return nil, fmt.Errorf("app: %w %q", err, requested)
	}
	// BE-09: lookups fold case, so derive every per-account store below from
	// the profile's STORED spelling, not from what was typed.
	requested = profile.Name
	cfg.Account = requested

	// P3-4: an explicit sessions override (--config, mapped to
	// cfg.SessionsFile by root, or COLAB_SESSIONS_FILE) names ONE shared
	// file. Combining it with a named account would silently share that
	// file across accounts while settings/history/tokens stay isolated —
	// a composite nobody configured deliberately. Refuse it loudly; the
	// default account may still use an explicit override.
	// P3-4 (whitespace): one trimmed emptiness test for the env override,
	// shared by the refusal and the derivation below. Previously the
	// refusal trimmed but the derivation compared the raw value, so a
	// whitespace-only COLAB_SESSIONS_FILE slipped between them:
	// sessionsPath stayed empty and state.NewStore("") resolved through
	// platform.SessionsPath (which trims) to the DEFAULT account's file —
	// silently shared, the exact composite the refusal exists to prevent.
	// Trimmed-empty now means "no override" in both branches, so a named
	// account derives its own store below.
	sessionsEnvEmpty := strings.TrimSpace(os.Getenv("COLAB_SESSIONS_FILE")) == ""
	if requested != account.DefaultName &&
		(cfg.SessionsFile != "" || !sessionsEnvEmpty) {
		return nil, fmt.Errorf("app: a sessions file override (--config / COLAB_SESSIONS_FILE) cannot be combined with named account %q: it would share one sessions file across accounts. Unset the override, or use --account %s", requested, account.DefaultName)
	}

	// The default account keeps sessions.json (and any --config override).
	// Named accounts get their own derived store in the same config dir.
	sessionsPath := cfg.SessionsFile
	if sessionsPath == "" && sessionsEnvEmpty && requested != account.DefaultName {
		sessionsPath = filepath.Join(cfgDir, account.SessionsFileName(requested))
	}
	store, err := state.NewStore(sessionsPath)
	if err != nil {
		return nil, err
	}
	// Per-account settings isolation (H-07): a named account's
	// default_session and capability cache live in settings_<name>.json so
	// they never leak across profiles. An explicit cfg.SettingsFile (--config
	// style override) still wins; the default account keeps settings.json.
	settingsPath := cfg.SettingsFile
	if settingsPath == "" {
		settingsPath = filepath.Join(cfgDir, account.SettingsFileName(requested))
	}
	settings, err := state.NewSettingsStore(settingsPath)
	if err != nil {
		return nil, err
	}
	// Wire tracing is opt-in via GOLAB_TRACE on any command, or via an
	// explicit context config set by `golab trace -- <cmd>`. No recorder is
	// created (and no file is opened) otherwise.
	traceCfg := trace.FromContext(ctx)
	if traceCfg.Path == "" {
		traceCfg = trace.ConfigFromEnv()
	}
	recorder, err := trace.New(traceCfg)
	if err != nil {
		return nil, err
	}
	var frameObserver func(runtime.FrameEvent)
	if recorder != nil {
		frameObserver = func(e runtime.FrameEvent) {
			recorder.CountFrame(e.Channel, e.Direction, e.MsgType)
		}
	}

	// Legacy --config users keep their existing token-file directory. A named
	// account always uses the config dir so its derived token name is isolated.
	authDir := dirOf(store.Path())
	if requested != account.DefaultName {
		authDir = cfgDir
	}
	// P2-1 completion: the active profile's recorded Provider/Scopes are
	// authoritative for this invocation unless the corresponding flag was
	// explicitly changed. cfg.AuthProvider/cfg.Scopes keep the invocation-
	// global (flag/env/default) values so creating a NEW profile can still
	// fall back to them; the per-profile effective values are resolved by
	// the same helper the factories use (resolveEffectiveAuth).
	effProvider, effScopes := resolveEffectiveAuth(cfg, &profile, "")
	authProvider, err := auth.New(auth.Config{
		Provider:              effProvider,
		ScopeMode:             effScopes,
		ClientOAuthConfigPath: cfg.ClientOAuthConfigPath,
		ConfigDir:             authDir,
		KeyringUser:           account.KeyringUser(requested),
		TokenFileName:         account.TokenFileName(requested),
		Stdin:                 os.Stdin,
		Stdout:                os.Stdout,
		Stderr:                os.Stderr,
		PromptWriter:          cfg.PromptWriter,
		Logger:                logx.Logger(),
	})
	if err != nil {
		return nil, err
	}
	rt, err := runtime.New(runtime.Config{
		Logger:        logx.Logger(),
		HTTPClient:    cfg.RuntimeHTTPClient,
		ClientAgent:   version.ClientAgent(),
		FrameObserver: frameObserver,
	})
	if err != nil {
		return nil, err
	}
	// Per-account history isolation (H-07), derived from the resolved
	// config dir (not platform.HistoryDir(), which would ignore an explicit
	// --config override): named accounts use history/<account>/.
	histDir := account.HistoryDirFor(filepath.Join(cfgDir, "history"), requested)
	d := &Deps{
		Config:        cfg,
		Account:       requested,
		Accounts:      registry,
		ConfigDir:     cfgDir,
		Store:         store,
		SettingsStore: settings,
		Auth:          authProvider,
		Runtime:       rt,
		HistoryDir:    histDir,
		RenderConfig:  render.Config{Markdown: true},
		Trace:         recorder,
		Stdin:         os.Stdin,
		Stdout:        os.Stdout,
		Stderr:        os.Stderr,
		Log:           logx.Logger(),
	}
	_ = ctx
	return d, nil
}

func platformOS() string { return goruntime.GOOS }

func platformArch() string { return goruntime.GOARCH }

// dirOf returns the directory portion of a local path. filepath.Dir keeps the
// platform's separator rules and returns "." for a separator-less filename
// (the hand-rolled dirname used to return just its first byte).
func dirOf(p string) string { return filepath.Dir(p) }

// SetStreams lets cobra inject its own writers (important for golden tests).
// The auth provider's streams follow suit (H-07): OAuth status lines, the
// consent URL and the code prompt must go to cobra's writers, not the
// process streams captured when the provider was built.
func (d *Deps) SetStreams(in io.Reader, out, errOut io.Writer) {
	d.Stdin, d.Stdout, d.Stderr = in, out, errOut
	if setter, ok := d.Auth.(auth.StreamSetter); ok {
		setter.SetStreams(in, out, errOut)
	}
}

// resolveEffectiveAuth is the single resolution helper for provider and
// scope mode (P2-1 completion). Precedence, highest first:
//
//   - provider: the explicit override argument (clear-by-profile), then an
//     explicitly changed --auth flag (cfg.AuthProviderExplicit), then the
//     stored profile Provider, then the invocation-global cfg.AuthProvider
//     (COLAB_AUTH env / oauth2 default).
//   - scopes: an explicitly changed --scopes flag (cfg.ScopesExplicit),
//     then the stored profile's recorded scope set mapped back to a mode,
//     then the invocation-global cfg.Scopes (COLAB_SCOPES env / full).
//
// An unparsable stored provider is ignored (falls back to the global), so a
// hand-edited registry can never silently break sign-in construction; the
// override and the global values are validated by auth.New as before. A nil
// profile (unknown/unrecorded account, or no registry available) resolves
// purely from the invocation globals.
func resolveEffectiveAuth(cfg Config, profile *account.Profile, override auth.AuthProvider) (auth.AuthProvider, auth.ScopeMode) {
	provider := cfg.AuthProvider
	if provider == "" {
		provider = auth.DefaultAuthProvider
	}
	if profile != nil && !cfg.AuthProviderExplicit && strings.TrimSpace(profile.Provider) != "" {
		if parsed, err := auth.ParseAuthProvider(profile.Provider); err == nil {
			provider = parsed
		}
	}
	if override != "" {
		provider = override
	}
	scopeMode := cfg.Scopes
	if !cfg.ScopesExplicit && profile != nil && len(profile.Scopes) > 0 {
		scopeMode = auth.ScopeModeFromScopes(profile.Scopes)
	}
	return provider, scopeMode
}

// logProfileLookupError records a non-NotFound profile-lookup failure at
// Debug before the caller falls back to invocation-global auth values
// (P3-12). ErrNotFound (account.ErrNotFound) is the ordinary "no such
// profile" case and stays silent; corruption or schema errors are logged
// so the silent downgrade is diagnosable, while the fallback itself is
// unchanged (no signature or resolution-semantics change).
func logProfileLookupError(logger *slog.Logger, name string, err error) {
	if errors.Is(err, account.ErrNotFound) {
		return
	}
	if logger == nil {
		logger = logx.Logger()
	}
	logger.Debug("app: account profile lookup failed; falling back to invocation-global auth values",
		"account", name, "error", logx.Redact(err.Error()))
}

// profileFor returns the stored profile for name from this Deps' registry,
// or nil when no registry is available or the profile cannot be read. It is
// a best-effort lookup for resolution: a missing profile simply falls back
// to the invocation-global values. Non-NotFound registry errors are logged
// at Debug first (logProfileLookupError).
func (d *Deps) profileFor(name string) *account.Profile {
	if d == nil || strings.TrimSpace(name) == "" {
		return nil
	}
	if d.Accounts != nil {
		p, err := d.Accounts.Get(name)
		if err == nil {
			return &p
		}
		logProfileLookupError(d.Log, name, err)
		return nil
	}
	if d.ConfigDir != "" {
		return profileForInDir(d.ConfigDir, name)
	}
	return nil
}

// profileForInDir reads name's profile from the registry file in dir. The
// factory passes its configDir argument explicitly because injected Deps
// may carry neither a registry nor a ConfigDir. Non-NotFound registry
// errors are logged at Debug before the silent global fallback
// (logProfileLookupError).
func profileForInDir(dir, name string) *account.Profile {
	reg, err := account.New(filepath.Join(dir, account.FileName))
	if err != nil {
		logProfileLookupError(nil, name, err)
		return nil
	}
	p, err := reg.Get(name)
	if err != nil {
		logProfileLookupError(nil, name, err)
		return nil
	}
	return &p
}

// EffectiveAuthProvider resolves the provider in effect for the named
// profile on this invocation (see resolveEffectiveAuth). Callers that only
// display or branch on the provider (whoami, prerequisite notes) use it
// instead of the invocation-global Config value.
func (d *Deps) EffectiveAuthProvider(name string) auth.AuthProvider {
	provider, _ := resolveEffectiveAuth(d.Config, d.profileFor(name), "")
	return provider
}

// EffectiveScopeMode resolves the scope mode in effect for the named
// profile on this invocation (see resolveEffectiveAuth).
func (d *Deps) EffectiveScopeMode(name string) auth.ScopeMode {
	_, scopeMode := resolveEffectiveAuth(d.Config, d.profileFor(name), "")
	return scopeMode
}

// NewAuthProvider builds the auth provider for one named account profile
// (B-09). It is the single construction site for per-account providers used
// by account sign-in and lookup, so future wiring changes in New (streams,
// isolation) reach those paths too. configDir is the resolved config
// directory and name the account profile; the provider's streams and logger
// follow this Deps, exactly as the two former cli call sites constructed it.
// The stored profile's Provider/Scopes are authoritative unless the
// corresponding flag was explicitly changed (resolveEffectiveAuth).
func (d *Deps) NewAuthProvider(configDir, name string) (auth.Provider, error) {
	return d.NewAuthProviderForProfile(configDir, name, "")
}

// NewAuthProviderForProfile is NewAuthProvider with an explicit provider
// override for one named account profile. A non-empty profileProvider
// wins over every other source — it exists for clear-by-profile: removing
// an oauth2 profile must clear its oauth_token:<name> entry even when this
// invocation runs under --auth=adc, and removing an adc profile must clear
// no per-account entry. An empty override resolves via
// resolveEffectiveAuth: explicit --auth flag, then the stored profile
// Provider, then the invocation-global value.
func (d *Deps) NewAuthProviderForProfile(configDir, name string, profileProvider auth.AuthProvider) (auth.Provider, error) {
	profile := d.profileFor(name)
	if profile == nil && profileProvider == "" {
		profile = profileForInDir(configDir, name)
	}
	provider, scopeMode := resolveEffectiveAuth(d.Config, profile, profileProvider)
	return auth.New(auth.Config{
		Provider:              provider,
		ScopeMode:             scopeMode,
		ClientOAuthConfigPath: d.Config.ClientOAuthConfigPath,
		ConfigDir:             configDir,
		KeyringUser:           account.KeyringUser(name),
		TokenFileName:         account.TokenFileName(name),
		Stdin:                 d.Stdin,
		Stdout:                d.Stdout,
		Stderr:                d.Stderr,
		PromptWriter:          d.Config.PromptWriter,
		Logger:                d.Log,
	})
}

// AccountSessionStore opens the isolated session store for one named
// account profile under configDir (B-09). It is the single construction
// site for per-account stores outside New's own active-account store.
func (d *Deps) AccountSessionStore(configDir, name string) (*state.Store, error) {
	return state.NewStore(filepath.Join(configDir, account.SessionsFileName(name)))
}

// ColabClient returns the lazily-created control-plane client.
func (d *Deps) ColabClient(ctx context.Context) (colabapi.Client, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.colab != nil {
		return d.colab, nil
	}
	// The scope mode is resolved once here and handed to the provider; nil
	// (zero-value Config.Scopes) resolves to the full set for compatibility.
	// The ACTIVE profile's effective mode wins over the invocation-global
	// value unless --scopes was explicitly changed (P2-1 completion); for
	// injected Deps without a registry this is exactly Config.Scopes.
	httpClient, err := d.Auth.HTTPClient(ctx, d.EffectiveScopeMode(d.Account).Scopes())
	if err != nil {
		return nil, err
	}
	usePublic := d.Config.UsePublicAPI
	if usePublic == nil {
		settings, err := d.SettingsStore.Load()
		if err != nil {
			return nil, err
		}
		v := settings.UsePublicAPI
		usePublic = &v
	}
	// Wrap a COPY of the authenticated client so the tracer sits directly
	// above the OAuth bearer transport and never mutates a shared client.
	if d.Trace != nil {
		wrapped := *httpClient
		wrapped.Transport = d.Trace.Wrap(httpClient.Transport)
		httpClient = &wrapped
	}
	client, err := colabapi.New(colabapi.Config{
		Domain:       d.Config.ColabDomain,
		PublicAPI:    d.Config.PublicAPI,
		HTTPClient:   httpClient,
		ClientAgent:  version.ClientAgent(),
		UsePublicAPI: *usePublic,
		Logger:       d.Log,
	})
	if err != nil {
		return nil, err
	}
	d.colab = client
	return client, nil
}

// History returns a per-session history logger.
func (d *Deps) History(name string) (*history.Logger, error) {
	if err := state.ValidateName(name); err != nil {
		return nil, err
	}
	return history.NewAt(d.HistoryDir, name)
}

// updateAssetPattern returns the anchored, platform-specific regexp that
// selects this platform's release archive. The version is deliberately NOT
// embedded: the release being scanned is NEWER than the running binary, so its
// archive name carries a different version. Embedding version.Number here made
// every newer release invisible (ErrNoRelease) — version gating belongs to
// update.IsNewer via Config.CurrentVersion instead. Verification bundles are
// excluded by update.Check's !isBundleAsset guard, and the trailing
// `_<os>_<arch>.tar.gz` anchor keeps selection platform-specific.
func updateAssetPattern(osName, arch string) string {
	return `^golab_v?\d+\.\d+\.\d+.*_` + regexp.QuoteMeta(osName) + `_` + regexp.QuoteMeta(arch) + `\.tar\.gz$`
}

// UpdateConfig returns the pinned, throttle-aware updater config.
func (d *Deps) UpdateConfig(ctx context.Context) (update.Config, error) {
	settings, err := d.SettingsStore.Load()
	if err != nil {
		return update.Config{}, err
	}
	return update.Config{
		Owner:          d.Config.Owner,
		Repo:           d.Config.Repo,
		AssetPattern:   updateAssetPattern(platformOS(), platformArch()),
		CurrentVersion: version.Number,
		LastCheck:      settings.LastCheck,
		Enabled:        settings.EnableUpdateCheck,
		Logger:         d.Log,
	}, nil
}

// persistSessionAfterAttach writes the session ids learned during attach.
// A failure is logged (redacted) and otherwise ignored (P3-6): attach must
// not fail just because persisting the new ids failed, but the failure must
// not be silently swallowed either — the next invocation would otherwise
// inspect a stale kernel id with no diagnostic.
func (d *Deps) persistSessionAfterAttach(s *state.Session) {
	if err := d.Store.Put(*s); err != nil && d.Log != nil {
		d.Log.Warn("app: could not persist session after attach; continuing with unpersisted ids",
			"session", s.Name, "error", logx.Redact(err.Error()))
	}
}

// RuntimeFor attaches to the session's kernel and persists the effective ids.
func (d *Deps) RuntimeFor(ctx context.Context, s *state.Session) (runtime.Kernel, error) {
	target := runtime.Target{
		URL:      s.URL,
		Token:    s.Token,
		Endpoint: s.Endpoint,
		KernelID: s.KernelID,
	}
	return d.Runtime.Attach(ctx, target, runtime.AttachOptions{
		OnKernelStarted: func(id string) {
			s.KernelID = id
			d.persistSessionAfterAttach(s)
		},
		OnSessionStarted: func(id string) {
			s.SessionID = id
			d.persistSessionAfterAttach(s)
		},
	})
}

// ContentsFor returns a Contents API client for the session's data plane. A
// token refresher is wired so a chunked upload that outlives the proxy token
// picks up a renewed one from GetSession instead of failing mid-flight
// (upstream PR #272 parity; the machinery existed but was never connected).
func (d *Deps) ContentsFor(s *state.Session) (contents.Client, error) {
	name := s.Name
	return contents.New(contents.Config{
		BaseURL:    s.URL,
		Token:      s.Token,
		HTTPClient: d.Config.ContentsHTTPClient,
		Logger:     d.Log,
		RefreshToken: func(ctx context.Context) (contents.RefreshInfo, error) {
			refreshed, err := d.GetSession(ctx, name)
			if err != nil {
				return contents.RefreshInfo{}, err
			}
			return contents.RefreshInfo{Token: refreshed.Token, BaseURL: refreshed.URL}, nil
		},
	})
}

// GetSession loads a session, refreshing its proxy token when near expiry. A
// gone assignment is pruned and reported as ErrNotFound.
func (d *Deps) GetSession(ctx context.Context, name string) (*state.Session, error) {
	s, err := d.Store.Get(name)
	if err != nil {
		return nil, err
	}
	needsRefresh := s.TokenExpiresAt == nil || time.Until(*s.TokenExpiresAt) <= TokenRefreshMargin
	if !needsRefresh {
		return s, nil
	}
	client, err := d.ColabClient(ctx)
	if err != nil {
		return nil, err
	}
	assignments, err := client.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, a := range assignments {
		if !state.MatchAssignment(*s, a.Endpoint, a.RuntimeName) {
			continue
		}
		s.RuntimeName = a.RuntimeName
		s.Token = a.RuntimeProxyInfo.Token
		s.URL = a.RuntimeProxyInfo.URL
		expiry := a.RuntimeProxyInfo.ExpiresAt(time.Now())
		s.TokenExpiresAt = &expiry
		if err := d.Store.Put(*s); err != nil {
			return nil, err
		}
		return s, nil
	}
	if err := d.PruneSession(name); err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("%w: %s", state.ErrNotFound, name)
}

// ResolveSession implements the shared resolution rule (docs/05).
func (d *Deps) ResolveSession(ctx context.Context, name string) (*state.Session, error) {
	// [tier5] Default-session precedence: -s > GOLAB_SESSION > settings
	// default_session. An empty result keeps the existing unique-session rule.
	configured, err := ConfiguredSessionName(name, d.SettingsStore)
	if err != nil {
		return nil, err
	}
	name = configured
	if name != "" {
		return d.GetSession(ctx, name)
	}
	local, err := d.Store.List()
	if err != nil {
		return nil, err
	}
	if len(local) == 0 {
		return nil, errors.New("No active sessions found. Create one with 'golab new'.")
	}
	sessions, _, err := d.SyncSessions(ctx)
	if err != nil {
		return nil, err
	}
	switch len(sessions) {
	case 0:
		return nil, errors.New("No active sessions found. Create one with 'golab new'.")
	case 1:
		for _, s := range sessions {
			fmt.Fprintf(d.Stderr, "[colab] Using unique session '%s'.\n", s.Name)
			unique := s
			return &unique, nil
		}
		return nil, errors.New("No active sessions found. Create one with 'golab new'.")
	default:
		// Deterministic ambiguity list: sorted names, identical on every
		// run (map iteration order would churn the message between calls).
		names := make([]string, 0, len(sessions))
		for n := range sessions {
			names = append(names, n)
		}
		sort.Strings(names)
		return nil, fmt.Errorf("Multiple active sessions found. Specify one with -s: %v", names)
	}
}

// SyncSessions reconciles local state with the server, prunes gone sessions and
// refreshes proxy tokens. It mirrors upstream State.sync_sessions.
func (d *Deps) SyncSessions(ctx context.Context) (map[string]state.Session, []colabapi.ListedAssignment, error) {
	local, err := d.Store.List()
	if err != nil {
		return nil, nil, err
	}
	client, err := d.ColabClient(ctx)
	if err != nil {
		// Upstream treats an auth failure here as "no assignments" so that
		// `sessions` can still show stale local state.
		if len(local) == 0 {
			return map[string]state.Session{}, nil, nil
		}
		return nil, nil, err
	}
	assignments, err := client.List(ctx)
	if err != nil {
		if len(local) == 0 {
			return map[string]state.Session{}, nil, nil
		}
		return nil, nil, err
	}
	byEndpoint := make(map[string]colabapi.ListedAssignment, len(assignments))
	byRuntime := make(map[string]colabapi.ListedAssignment, len(assignments))
	for _, a := range assignments {
		byEndpoint[a.Endpoint] = a
		if a.RuntimeName != "" {
			byRuntime[a.RuntimeName] = a
		}
	}
	pruned := 0
	for name, s := range local {
		a, ok := byEndpoint[s.Endpoint]
		if !ok && s.RuntimeName != "" {
			a, ok = byRuntime[s.RuntimeName]
		}
		if !ok || !state.MatchAssignment(s, a.Endpoint, a.RuntimeName) {
			if err := d.PruneSession(name); err != nil {
				return nil, nil, err
			}
			delete(local, name)
			pruned++
			continue
		}
		s.RuntimeName = a.RuntimeName
		s.Token = a.RuntimeProxyInfo.Token
		s.URL = a.RuntimeProxyInfo.URL
		expiry := a.RuntimeProxyInfo.ExpiresAt(time.Now())
		s.TokenExpiresAt = &expiry
		if err := d.Store.Put(s); err != nil {
			return nil, nil, err
		}
		local[name] = s
	}
	if pruned > 0 {
		fmt.Fprintf(d.Stderr, "[colab] Pruned %d stale local session(s).\n", pruned)
	}
	return local, assignments, nil
}

// PruneSession removes local state and records the termination.
func (d *Deps) PruneSession(name string) error {
	if err := d.Store.Delete(name); err != nil {
		return err
	}
	logger, err := d.History(name)
	if err != nil {
		return err
	}
	return logger.Append("session_terminated", map[string]any{"reason": "pruned"})
}
