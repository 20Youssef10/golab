package account

import (
	"errors"
	"os"
	"path/filepath"
)

// HistoryDirFor returns the history directory for an account under the
// shared history base. Named accounts get history/<account>/; the default
// account keeps the flat base directory (legacy layout).
func HistoryDirFor(base, name string) string {
	if safeName(name) == DefaultName {
		return base
	}
	return filepath.Join(base, safeName(name))
}

// RemoveLocalState deletes a removed account's isolated local state:
// its session store (+ .bak/.lock siblings), settings file (+ siblings),
// fallback token file (+ lock) and per-account history directory. It never
// touches remote (Colab-side) resources and never deletes the default
// account's legacy files (sessions.json/settings.json/the flat history
// base), which are shared single-user state. Missing files are not errors;
// the first real removal failure is returned after attempting the rest.
func RemoveLocalState(configDir, historyDir, name string) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	if safeName(name) == DefaultName {
		return nil
	}
	var firstErr error
	remove := func(p string) {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
			firstErr = err
		}
	}
	store := filepath.Join(configDir, SessionsFileName(name))
	remove(store)
	remove(store + ".bak")
	remove(store + ".lock")
	settings := filepath.Join(configDir, SettingsFileName(name))
	remove(settings)
	remove(settings + ".bak")
	remove(settings + ".lock")
	token := filepath.Join(configDir, TokenFileName(name))
	remove(token)
	remove(token + ".lock")
	if historyDir != "" {
		if err := os.RemoveAll(filepath.Join(historyDir, name)); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
