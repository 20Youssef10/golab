package app

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/20Youssef10/golab/internal/account"
	"github.com/20Youssef10/golab/internal/platform"
	"github.com/20Youssef10/golab/internal/state"
)

// SessionEnvVar is the environment override for the default session [tier5].
const SessionEnvVar = "GOLAB_SESSION"

// AccountEnvVar is the environment override for the active account. It applies
// to one invocation; `golab account use` persists the choice for later runs.
const AccountEnvVar = "GOLAB_ACCOUNT"

// ConfiguredAccountName resolves the active account from an explicit flag
// value first, then the environment. The empty result means "read the
// registry's persisted active profile".
func ConfiguredAccountName(explicit string) string {
	if v := strings.TrimSpace(explicit); v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv(AccountEnvVar))
}

// CurrentAccountName is the profile this invocation is acting on. Injected
// test deps often have no resolved Account, so the env and then the
// registry's persisted active profile are the fallbacks — the same
// precedence New uses (flag > GOLAB_ACCOUNT > registry active, P3-6).
// A registry that cannot be read falls back to default rather than failing
// a display-only lookup. This is the app-level accessor moved here from
// cli's currentAccountName (B-12 step 4) so extracted command families can
// resolve the active account without importing package cli; cli's
// currentAccountName is now a thin wrapper delegating to this method.
func (d *Deps) CurrentAccountName() string {
	if d != nil {
		if v := strings.TrimSpace(d.Account); v != "" {
			return v
		}
	}
	if v := ConfiguredAccountName(""); v != "" {
		return v
	}
	if d == nil {
		return account.DefaultName
	}
	r := d.Accounts
	if r == nil {
		dir := d.ConfigDir
		if dir == "" {
			var err error
			dir, err = platform.ConfigDir()
			if err != nil {
				return account.DefaultName
			}
		}
		var err error
		r, err = account.New(filepath.Join(dir, account.FileName))
		if err != nil {
			return account.DefaultName
		}
	}
	if active, err := r.Active(); err == nil && strings.TrimSpace(active) != "" {
		return active
	}
	return account.DefaultName
}

// ConfiguredSessionName resolves a session name from, in order: an explicit
// value (the -s flag), the GOLAB_SESSION environment variable, and the
// settings.json default_session written by `golab use NAME` [tier5].
//
// The empty result means nothing was configured and the caller applies its
// unique-session fallback. Only a locked, local settings read is performed;
// no token material is ever involved. A corrupt settings file aborts instead
// of silently resetting the user's configured default.
func ConfiguredSessionName(explicit string, settings *state.SettingsStore) (string, error) {
	if v := strings.TrimSpace(explicit); v != "" {
		return v, nil
	}
	if v := strings.TrimSpace(os.Getenv(SessionEnvVar)); v != "" {
		return v, nil
	}
	if settings == nil {
		return "", nil
	}
	s, err := settings.Load()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(s.DefaultSession), nil
}
