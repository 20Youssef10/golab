package cli

// Named accounts are a golab extension: no upstream Python command is ported
// here. Every profile field is non-secret; token material is only ever touched
// through auth's Secret-aware stores and never printed by these commands.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/20Youssef10/golab/internal/account"
	"github.com/20Youssef10/golab/internal/app"
	"github.com/20Youssef10/golab/internal/auth"
	"github.com/20Youssef10/golab/internal/logx"
	"github.com/20Youssef10/golab/internal/platform"
)

// accountSignIn and accountClearToken are test seams: production runs the real
// auth flow and token clearing; tests substitute in-memory fakes.
// accountClearToken receives the removed profile's stored provider
// (resolved in accountRemoveCommand before any deletion), never merely
// the invocation-global provider — see profileAuthProvider.
var accountSignIn = defaultAccountSignIn
var accountClearToken = defaultAccountClearToken

// accountLookupEmail is the best-effort tokeninfo lookup seam: production
// builds the named account's provider and reads Profile.Email from
// tokeninfo; tests substitute fakes. Its result never fails `account add`.
var accountLookupEmail = defaultAccountLookupEmail

func accountConfigDir(d *app.Deps) (string, error) {
	if d.ConfigDir != "" {
		return d.ConfigDir, nil
	}
	return platform.ConfigDir()
}

func accountRegistry(d *app.Deps) (*account.Registry, error) {
	if d.Accounts != nil {
		return d.Accounts, nil
	}
	dir, err := accountConfigDir(d)
	if err != nil {
		return nil, err
	}
	return account.New(filepath.Join(dir, account.FileName))
}

func ensuredAccountRegistry(d *app.Deps) (*account.Registry, account.File, error) {
	r, err := accountRegistry(d)
	if err != nil {
		return nil, account.File{}, err
	}
	f, err := r.Ensure()
	return r, f, err
}

// currentAccountName is the profile this invocation is acting on. Injected
// test deps often have no resolved Account, so the env and then the
// registry's persisted active profile are the fallbacks — the same
// precedence app.New uses (flag > GOLAB_ACCOUNT > registry active, P3-6).
// A registry that cannot be read falls back to default rather than failing
// a display-only lookup.
func currentAccountName(d *app.Deps) string {
	if v := strings.TrimSpace(d.Account); v != "" {
		return v
	}
	if v := app.ConfiguredAccountName(""); v != "" {
		return v
	}
	if r, err := accountRegistry(d); err == nil {
		if active, err := r.Active(); err == nil && strings.TrimSpace(active) != "" {
			return active
		}
	}
	return account.DefaultName
}

func defaultAccountSignIn(ctx context.Context, d *app.Deps, name string) error {
	dir, err := accountConfigDir(d)
	if err != nil {
		return err
	}
	provider, err := d.NewAuthProvider(dir, name)
	if err != nil {
		return err
	}
	// HTTPClient is where the interactive OAuth flow actually runs. The
	// scopes are the profile-effective set for this name (explicit --scopes
	// flag, else the stored profile's recorded set, else the global) so a
	// sign-in never requests a different set than the profile claims.
	_, err = provider.HTTPClient(ctx, d.EffectiveScopeMode(name).Scopes())
	return err
}

// fetchTokenInfoEmail returns the email claim from tokeninfo for a bearer
// token. The token travels in the Authorization header only; failures
// carry no token or response body.
func fetchTokenInfoEmail(ctx context.Context, token string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, tokenInfoURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{Timeout: 10 * time.Second, Transport: auth.TunedTransport()}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("tokeninfo returned HTTP %d", resp.StatusCode)
	}
	var info struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&info); err != nil {
		return "", errors.New("could not parse tokeninfo response")
	}
	return strings.TrimSpace(info.Email), nil
}

// defaultAccountLookupEmail builds the named account's auth provider (the
// same construction as sign-in), captures its bearer token, and reads the
// tokeninfo email. Any failure is returned for the caller to ignore
// best-effort.
func defaultAccountLookupEmail(ctx context.Context, d *app.Deps, name string) (string, error) {
	dir, err := accountConfigDir(d)
	if err != nil {
		return "", err
	}
	provider, err := d.NewAuthProvider(dir, name)
	if err != nil {
		return "", err
	}
	client, err := provider.HTTPClient(ctx, d.EffectiveScopeMode(name).Scopes())
	if err != nil {
		return "", err
	}
	token, err := captureBearerToken(ctx, client)
	if err != nil {
		return "", err
	}
	return fetchTokenInfoEmail(ctx, token)
}

// effectiveAuthProvider resolves the invocation-global provider: the
// persistent --auth flag / COLAB_AUTH value root resolved into
// d.Config.AuthProvider (root.go), with the oauth2 default when unset
// (injected test deps commonly leave it zero, which auth.New also treats
// as oauth2). It is the fallback for a profile that does not exist yet
// (account add records it); per-profile resolution for existing profiles
// lives in app.resolveEffectiveAuth.
func effectiveAuthProvider(d *app.Deps) (auth.AuthProvider, error) {
	if d == nil || strings.TrimSpace(string(d.Config.AuthProvider)) == "" {
		return auth.DefaultAuthProvider, nil
	}
	return auth.ParseAuthProvider(string(d.Config.AuthProvider))
}

// profileAuthProvider returns a stored profile's Provider for
// clear-by-profile. An empty stored value means the oauth2 default (the
// same fallback account show displays for legacy profiles). An
// unparsable stored value cannot arise through account add validation;
// fall back to the effective global so removal can still proceed.
//
// The stored provider is authoritative at add time (accountAddCommand
// refuses a conflicting explicit --provider and records the effective
// provider), at clear time (here), and — since the P2-1 completion — for
// later invocations too: app.New and the factories resolve it via
// app.resolveEffectiveAuth unless --auth was explicitly changed.
func profileAuthProvider(d *app.Deps, p account.Profile) auth.AuthProvider {
	if strings.TrimSpace(p.Provider) == "" {
		return auth.DefaultAuthProvider
	}
	if parsed, err := auth.ParseAuthProvider(p.Provider); err == nil {
		return parsed
	}
	if eff, err := effectiveAuthProvider(d); err == nil {
		return eff
	}
	return auth.DefaultAuthProvider
}

// defaultAccountClearToken clears the named account's token using its
// stored profile provider, via the factory's profile override: an
// oauth2 profile's oauth_token:<name> entry is removed even when the
// invocation-global provider is adc (the package-level auth.ClearToken
// would short-circuit for adc and orphan it), while an adc profile's
// provider implements no TokenClearer and correctly clears nothing —
// ADC identities are the machine's shared gcloud identity, not a
// per-account store.
func defaultAccountClearToken(ctx context.Context, d *app.Deps, name string, profileProvider auth.AuthProvider) error {
	dir, err := accountConfigDir(d)
	if err != nil {
		return err
	}
	provider, err := d.NewAuthProviderForProfile(dir, name, profileProvider)
	if err != nil {
		return err
	}
	clearer, ok := provider.(auth.TokenClearer)
	if !ok {
		return nil
	}
	_, err = clearer.ClearToken(ctx)
	return err
}

func accountCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "account",
		Short: "Manage named Colab accounts and their isolated sessions",
		Args:  noArgs,
	}
	cmd.AddCommand(accountAddCommand(), accountListCommand(), accountUseCommand(),
		accountRemoveCommand(), accountShowCommand())
	return cmd
}

func accountAddCommand() *cobra.Command {
	var email, providerFlag string
	cmd := &cobra.Command{
		Use:   "add NAME",
		Short: "Add a named account and sign in",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			d := depsOf(cmd)
			name := strings.TrimSpace(args[0])
			if err := account.ValidateName(name); err != nil {
				return usagef("[colab] account add: %v", err)
			}
			// P2-1 (authoritative-at-add): the sign-in below runs under the
			// invocation-global provider (--auth/COLAB_AUTH resolved into
			// d.Config.AuthProvider by root), so the profile must record
			// that effective provider — not this subcommand flag's
			// oauth2 default. An explicitly set --provider that conflicts
			// with the effective provider is a usage error naming both,
			// rather than recording one provider and signing in under
			// another. An unset --provider simply records the effective
			// provider.
			effective, err := effectiveAuthProvider(d)
			if err != nil {
				return usagef("[colab] account add: %v", err)
			}
			if cmd.Flags().Changed("provider") {
				explicit, err := auth.ParseAuthProvider(providerFlag)
				if err != nil {
					return usagef("[colab] account add: %v", err)
				}
				if explicit != effective {
					return usagef("[colab] account add: --provider %q conflicts with the effective --auth provider %q (from --auth/COLAB_AUTH); drop --provider or set --auth/COLAB_AUTH to match it.", explicit.String(), effective.String())
				}
			}
			r, _, err := ensuredAccountRegistry(d)
			if err != nil {
				return err
			}
			if err := r.Add(account.Profile{
				Name: name, Email: strings.TrimSpace(email),
				Provider: effective.String(), Scopes: d.Config.Scopes.Scopes(),
			}); err != nil {
				return exitf(1, "[colab] account add: %s", logx.Redact(err.Error()))
			}
			if effective == auth.AuthADC {
				fmt.Fprintf(d.Stderr, "[colab] Account '%s' added. Sign-in uses the machine's shared gcloud ADC identity; no per-account ADC token is stored.\n", name)
			} else {
				fmt.Fprintf(d.Stderr, "[colab] Account '%s' added. Sign-in needs interactive OAuth consent, which is human-only; complete it in your own terminal if prompted.\n", name)
			}
			if err := accountSignIn(cmd.Context(), d, name); err != nil {
				if effective == auth.AuthADC {
					return exitf(1, "[colab] Account '%s' was added but sign-in did not complete (%s). Finish sign-in with the shared gcloud ADC identity in your own terminal, then run 'golab account use %s'.",
						name, logx.Redact(err.Error()), name)
				}
				return exitf(1, "[colab] Account '%s' was added but sign-in did not complete (%s). Finish the human-only OAuth consent in your own terminal, then run 'golab account use %s'.",
					name, logx.Redact(err.Error()), name)
			}
			// Best-effort Profile.Email from tokeninfo (D14): only when the
			// caller did not supply --email, and a lookup failure never
			// fails the add — the profile simply keeps an empty email.
			if strings.TrimSpace(email) == "" {
				if em, lErr := accountLookupEmail(cmd.Context(), d, name); lErr == nil && strings.TrimSpace(em) != "" {
					_ = r.Update(name, func(p *account.Profile) { p.Email = strings.TrimSpace(em) })
				}
			}
			fmt.Fprintf(d.Stderr, "[colab] Account '%s' signed in. Run 'golab account use %s' to make it active.\n", name, name)
			return nil
		},
	}
	cmd.Flags().StringVar(&email, "email", "", "Optional account email (may be filled after first sign-in)")
	cmd.Flags().StringVar(&providerFlag, "provider", string(auth.DefaultAuthProvider), "Credential provider: oauth2 or adc")
	return cmd
}

type accountListJSON struct {
	Active   string            `json:"active"`
	Accounts []account.Profile `json:"accounts"`
}

func accountListCommand() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List accounts",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			d := depsOf(cmd)
			r, _, err := ensuredAccountRegistry(d)
			if err != nil {
				return err
			}
			profiles, err := r.List()
			if err != nil {
				return err
			}
			active, err := r.Active()
			if err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(d.Stdout).Encode(accountListJSON{Active: active, Accounts: profiles})
			}
			for _, p := range profiles {
				marker := " "
				if p.Name == active {
					marker = "*"
				}
				fmt.Fprintf(d.Stdout, "%s %s", marker, p.Name)
				if p.Email != "" {
					fmt.Fprintf(d.Stdout, "  %s", p.Email)
				}
				if p.Provider != "" {
					fmt.Fprintf(d.Stdout, "  [%s]", p.Provider)
				}
				fmt.Fprintln(d.Stdout)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Emit the account list as JSON")
	return cmd
}

func accountUseCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "use NAME",
		Short: "Select the active account for later invocations",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			d := depsOf(cmd)
			name := strings.TrimSpace(args[0])
			if err := account.ValidateName(name); err != nil {
				return usagef("[colab] account use: %v", err)
			}
			r, _, err := ensuredAccountRegistry(d)
			if err != nil {
				return err
			}
			if _, err := r.Get(name); err != nil {
				return usagef("[colab] account use: %s", logx.Redact(err.Error()))
			}
			if err := r.SetActive(name); err != nil {
				return err
			}
			fmt.Fprintf(d.Stderr, "[colab] Active account set to '%s'. Override for one invocation with --account or GOLAB_ACCOUNT.\n", name)
			return nil
		},
	}
}

// accountLocalSessions lists the account's locally tracked sessions.
// Local-only: no control-plane request is made. A read failure is returned
// to the caller, never swallowed: removal must not silently delete a store
// it could not even list, because the warning about possibly-orphaned
// remote VMs depends on this read (P3-2).
func accountLocalSessions(d *app.Deps, configDir, name string) ([]string, error) {
	store, err := d.AccountSessionStore(configDir, name)
	if err != nil {
		return nil, err
	}
	sessions, err := store.List()
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(sessions))
	for n := range sessions {
		names = append(names, n)
	}
	sort.Strings(names)
	return names, nil
}

// accountHistoryBase returns the shared history base directory for
// cleanup, derived from the config dir (the accountConfigDir result at
// the call site), never from d.HistoryDir: d.HistoryDir points at
// history/<active>/ for a named active account, so basing removal of a
// different account on it would delete history/<active>/<name> and leave
// history/<name>/ behind (P2-2). RemoveLocalState joins the removed
// account's name onto this base itself.
func accountHistoryBase(dir string) string {
	return filepath.Join(dir, "history")
}

func accountRemoveCommand() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "remove NAME",
		Short: "Remove an account and its isolated credentials",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			d := depsOf(cmd)
			name := strings.TrimSpace(args[0])
			if err := account.ValidateName(name); err != nil {
				return usagef("[colab] account remove: %v", err)
			}
			r, _, err := ensuredAccountRegistry(d)
			if err != nil {
				return err
			}
			// Pre-validate (same outcomes as Registry.Remove) BEFORE touching
			// any credential, so a refused removal never clears a token.
			// The profile is captured here — before deletion — so token
			// clearing can use its stored Provider (clear-by-profile,
			// P2-1) rather than this invocation's global provider.
			profile, err := r.Get(name)
			if err != nil {
				if errors.Is(err, account.ErrNotFound) {
					return usagef("[colab] account remove: %s", logx.Redact(err.Error()))
				}
				return err
			}
			profileProvider := profileAuthProvider(d, profile)
			if active, err := r.Active(); err == nil && active == name && !force {
				return usagef("[colab] Account '%s' is active. Re-run with --force to remove it.", name)
			}
			if profiles, err := r.List(); err == nil && len(profiles) <= 1 {
				return usagef("[colab] Refusing to remove the last account.")
			}
			dir, err := accountConfigDir(d)
			if err != nil {
				return err
			}
			// 1. Inspect local sessions BEFORE clearing anything (P3-2):
			// the orphan warning must precede credential destruction, and
			// an unreadable store (e.g. corrupt sessions file) is a hard
			// stop unless --force — proceeding would delete a store whose
			// possible remote VMs were never disclosed, leaving the
			// profile's only trace gone. With --force the failure is
			// surfaced on stderr and removal proceeds.
			sessionNames, sessErr := accountLocalSessions(d, dir, name)
			if sessErr != nil && !force {
				return exitf(1, "[colab] Account '%s' was not removed because its local session store could not be read (%s). The profile and token are intact; repair or delete the store, or re-run with --force to remove the account anyway.", name, logx.Redact(sessErr.Error()))
			}
			if sessErr != nil {
				fmt.Fprintf(d.Stderr, "[colab] Warning: account '%s' local session store could not be read (%s); its remote VMs were not stopped and may be orphaned on the previous account. Proceeding because --force was given.\n",
					name, logx.Redact(sessErr.Error()))
			} else if len(sessionNames) > 0 {
				// Remote VMs are deliberately NOT stopped here (removal is
				// a local credential operation); the warning makes the
				// orphan risk explicit before anything is destroyed.
				fmt.Fprintf(d.Stderr, "[colab] Warning: account '%s' still has %d local session(s) (%s); their remote VMs were not stopped and may be orphaned on the previous account.\n",
					name, len(sessionNames), strings.Join(sessionNames, ", "))
			}
			// 2. Clear the token (H-07): if this fails the profile —
			// the only pointer to the account's credentials — stays intact.
			if err := accountClearToken(cmd.Context(), d, name, profileProvider); err != nil {
				return exitf(1, "[colab] Account '%s' was not removed because its token could not be cleared: %s", name, logx.Redact(err.Error()))
			}
			// 3. Remove the profile.
			switch err := r.Remove(name, force); {
			case errors.Is(err, account.ErrActive):
				return usagef("[colab] Account '%s' is active. Re-run with --force to remove it.", name)
			case errors.Is(err, account.ErrLast):
				return usagef("[colab] Refusing to remove the last account.")
			case errors.Is(err, account.ErrNotFound):
				return usagef("[colab] account remove: %s", logx.Redact(err.Error()))
			case err != nil:
				return err
			}
			// 4. Clean isolated local leftovers (session store + .bak/.lock,
			// settings, token file, per-account history).
			if err := account.RemoveLocalState(dir, accountHistoryBase(dir), name); err != nil {
				return exitf(1, "[colab] Account '%s' was removed but its local state could not be fully deleted: %s", name, logx.Redact(err.Error()))
			}
			fmt.Fprintf(d.Stderr, "[colab] Account '%s' removed.\n", name)
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "Remove the active account as well")
	return cmd
}

type accountShowJSON struct {
	account.Profile
	Active       bool   `json:"active"`
	SessionsFile string `json:"sessions_file"`
}

func accountShowCommand() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "show [NAME]",
		Short: "Show one account (default: active)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			d := depsOf(cmd)
			name := currentAccountName(d)
			if len(args) == 1 {
				name = strings.TrimSpace(args[0])
			}
			if err := account.ValidateName(name); err != nil {
				return usagef("[colab] account show: %v", err)
			}
			r, _, err := ensuredAccountRegistry(d)
			if err != nil {
				return err
			}
			p, err := r.Get(name)
			if err != nil {
				return usagef("[colab] account show: %s", logx.Redact(err.Error()))
			}
			active, err := r.Active()
			if err != nil {
				return err
			}
			dir, err := accountConfigDir(d)
			if err != nil {
				return err
			}
			sessionsFile := filepath.Join(dir, account.SessionsFileName(p.Name))
			// P3-4: for the active account, report the store this
			// invocation actually opened — an explicit --config /
			// COLAB_SESSIONS_FILE override (default account) would
			// otherwise be misreported as the derived path.
			if p.Name == currentAccountName(d) && d.Store != nil {
				sessionsFile = d.Store.Path()
			}
			view := accountShowJSON{
				Profile: p, Active: p.Name == active,
				SessionsFile: sessionsFile,
			}
			if asJSON {
				return json.NewEncoder(d.Stdout).Encode(view)
			}
			status := ""
			if view.Active {
				status = " (active)"
			}
			fmt.Fprintf(d.Stdout, "Name: %s%s\n", p.Name, status)
			email := p.Email
			if email == "" {
				email = "(not set)"
			}
			fmt.Fprintf(d.Stdout, "Email: %s\n", email)
			provider := p.Provider
			if provider == "" {
				provider = string(auth.DefaultAuthProvider)
			}
			fmt.Fprintf(d.Stdout, "Provider: %s\n", provider)
			fmt.Fprintf(d.Stdout, "Scopes: %s\n", strings.Join(p.Scopes, ", "))
			fmt.Fprintf(d.Stdout, "Created: %s\n", p.CreatedAt)
			fmt.Fprintf(d.Stdout, "Sessions: %s\n", view.SessionsFile)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Emit the account as JSON")
	return cmd
}

// RegisterAccountCommands is the integration hook for register.go.
func RegisterAccountCommands(root *cobra.Command) { root.AddCommand(accountCommand()) }
