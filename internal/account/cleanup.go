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
// touches remote (Colab-side) resources. Missing files are not errors;
// the first real removal failure is returned after attempting the rest.
//
// The default account is cleaned exactly like a named account (P3-3):
// sessions.json/settings.json/the fallback token file are removed and the
// flat history files directly under the history base are deleted, so a
// later re-added default profile starts empty instead of resurrecting the
// previous incarnation's sessions (proxy tokens included), settings and
// history. Named accounts' history/<name>/ subdirectories inside the same
// base are NOT touched. The registry's last-account guard in Remove is
// what keeps this from ever running on the sole remaining profile through
// the CLI.
func RemoveLocalState(configDir, historyDir, name string) error {
	if err := ValidateName(name); err != nil {
		return err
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
		if safeName(name) == DefaultName {
			// The default account's history is the flat base directory
			// itself: delete its own files, never the named accounts'
			// subdirectories sharing the base.
			entries, err := os.ReadDir(historyDir)
			if err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
				firstErr = err
			}
			for _, e := range entries {
				if e.IsDir() {
					continue
				}
				remove(filepath.Join(historyDir, e.Name()))
			}
		} else if err := os.RemoveAll(filepath.Join(historyDir, safeName(name))); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
