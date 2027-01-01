package cli

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/20Youssef10/golab/internal/app"
	"github.com/20Youssef10/golab/internal/logx"
	"github.com/20Youssef10/golab/internal/state"
)

// configKind is the value type of a supported settings key [tier5].
type configKind int

const (
	configBool configKind = iota
	configTriBool
	configString
)

// configKey describes one key of settings.json. Every write goes through
// state.SettingsStore (lock + temp + fsync + rename) and every printed value
// passes through logx.Redact: config must never become a token-printing tool.
type configKey struct {
	name  string
	kind  configKind
	get   func(state.Settings) string
	set   func(*state.Settings, string) error
	unset func(*state.Settings)
}

func boolConfigKey(name string, def bool, get func(state.Settings) bool, set func(*state.Settings, bool)) configKey {
	return configKey{
		name: name, kind: configBool,
		get: func(s state.Settings) string { return strconv.FormatBool(get(s)) },
		set: func(s *state.Settings, v string) error {
			b, err := parseConfigBool(v, name)
			if err != nil {
				return err
			}
			set(s, b)
			return nil
		},
		unset: func(s *state.Settings) { set(s, def) },
	}
}

// stringConfigKey builds a key whose unset restores the Python default.
func stringConfigKey(name string, def string, get func(state.Settings) string, set func(*state.Settings, string)) configKey {
	return configKey{
		name: name, kind: configString, get: get,
		set:   func(s *state.Settings, v string) error { set(s, v); return nil },
		unset: func(s *state.Settings) { set(s, def) },
	}
}

// triBoolConfigKey builds a nullable capability-probe key.
func triBoolConfigKey(name string, get func(state.Settings) *bool, set func(*state.Settings, *bool)) configKey {
	return configKey{
		name: name, kind: configTriBool,
		get: func(s state.Settings) string {
			v := get(s)
			if v == nil {
				return "unset"
			}
			return strconv.FormatBool(*v)
		},
		set: func(s *state.Settings, v string) error {
			b, err := parseConfigBool(v, name)
			if err != nil {
				return err
			}
			set(s, &b)
			return nil
		},
		unset: func(s *state.Settings) { set(s, nil) },
	}
}

// configKeys is the complete supported key set. Aliases are accepted on the
// command line but are not printed by `config list`.
func configKeys() []configKey {
	def := state.DefaultSettings()
	return []configKey{
		boolConfigKey("use_public_api", def.UsePublicAPI,
			func(s state.Settings) bool { return s.UsePublicAPI },
			func(s *state.Settings, b bool) { s.UsePublicAPI = b }),
		boolConfigKey("enable_update_check", def.EnableUpdateCheck,
			func(s state.Settings) bool { return s.EnableUpdateCheck },
			func(s *state.Settings, b bool) { s.EnableUpdateCheck = b }),
		// UPD-01: update_url is READ-ONLY. The updater's release source is
		// pinned in code (D-9: no settings field may redirect an update), so
		// a value written here was accepted and then silently ignored. The
		// key stays readable/unsettable for JSON compatibility with settings
		// files shared with the Python CLI; `set` explains the refusal and
		// never echoes the rejected value (it may be secret-shaped).
		{
			name: "update_url", kind: configString,
			get: func(s state.Settings) string { return s.UpdateURL },
			set: func(s *state.Settings, v string) error {
				return usagef("[colab] update_url is read-only: the update source is pinned to api.github.com in this build and a custom value would be ignored. Unset it to restore the default.")
			},
			unset: func(s *state.Settings) { s.UpdateURL = def.UpdateURL },
		},
		triBoolConfigKey("public_api_supported",
			func(s state.Settings) *bool { return s.PublicAPISupported },
			func(s *state.Settings, v *bool) { s.PublicAPISupported = v }),
		triBoolConfigKey("tunnel_api_supported",
			func(s state.Settings) *bool { return s.TunnelAPISupported },
			func(s *state.Settings, v *bool) { s.TunnelAPISupported = v }),
		// CLI-05: default_session is a session NAME, so it gets the same
		// validation as `golab use`; an arbitrary string used to be persisted
		// and then silently never matched.
		{
			name: "default_session", kind: configString,
			get: func(s state.Settings) string { return s.DefaultSession },
			set: func(s *state.Settings, v string) error {
				if strings.TrimSpace(v) != "" {
					if err := state.ValidateName(v); err != nil {
						return fmt.Errorf("default_session: %w", err)
					}
				}
				s.DefaultSession = v
				return nil
			},
			unset: func(s *state.Settings) { s.DefaultSession = "" },
		},
	}
}

var configAliases = map[string]string{
	"update_check": "enable_update_check",
}

func findConfigKey(name string) (configKey, bool) {
	if canonical, ok := configAliases[strings.ToLower(name)]; ok {
		name = canonical
	}
	for _, k := range configKeys() {
		if k.name == strings.ToLower(name) {
			return k, true
		}
	}
	return configKey{}, false
}

func parseConfigBool(v, key string) (bool, error) {
	b, err := strconv.ParseBool(strings.TrimSpace(v))
	if err != nil {
		return false, usagef("[colab] config: invalid boolean %q for %s.", v, key)
	}
	return b, nil
}

func configUnknownKey(name string) error {
	return usagef("[colab] config: unknown key %q. Run 'golab config list' for supported keys.", name)
}

func configGet(d *app.Deps, rawName string) error {
	k, ok := findConfigKey(rawName)
	if !ok {
		return configUnknownKey(rawName)
	}
	settings, err := d.SettingsStore.Load()
	if err != nil {
		return errors.New("config: " + err.Error())
	}
	fmt.Fprintln(d.Stdout, logx.Redact(k.get(settings)))
	return nil
}

func configSet(d *app.Deps, rawName, value string) error {
	k, ok := findConfigKey(rawName)
	if !ok {
		return configUnknownKey(rawName)
	}
	// P3-1: the mutation+save below happens inside SettingsStore.Update
	// under one lock. This preliminary Load is not the snapshot being
	// written: it preserves the distinct load-failure message and the
	// load-before-set ordering (a set validation error is reported only
	// after a successful load, and nothing is written when it fails).
	if _, err := d.SettingsStore.Load(); err != nil {
		return errors.New("config: " + err.Error())
	}
	probe := state.DefaultSettings()
	if err := k.set(&probe, value); err != nil {
		return err
	}
	if err := d.SettingsStore.Update(func(s *state.Settings) {
		_ = k.set(s, value)
	}); err != nil {
		return errors.New("config: could not save settings: " + err.Error())
	}
	// The value is deliberately not echoed: it may be a secret-bearing URL.
	fmt.Fprintf(d.Stderr, "[colab] config: set %s\n", k.name)
	return nil
}

func configUnset(d *app.Deps, rawName string) error {
	k, ok := findConfigKey(rawName)
	if !ok {
		return configUnknownKey(rawName)
	}
	// P3-1: preliminary Load only for the distinct load-failure message;
	// the unset+save is atomic inside Update (see configSet).
	if _, err := d.SettingsStore.Load(); err != nil {
		return errors.New("config: " + err.Error())
	}
	if err := d.SettingsStore.Update(func(s *state.Settings) {
		k.unset(s)
	}); err != nil {
		return errors.New("config: could not save settings: " + err.Error())
	}
	fmt.Fprintf(d.Stderr, "[colab] config: unset %s\n", k.name)
	return nil
}

func configList(d *app.Deps) error {
	settings, err := d.SettingsStore.Load()
	if err != nil {
		return errors.New("config: " + err.Error())
	}
	keys := configKeys()
	sort.Slice(keys, func(i, j int) bool { return keys[i].name < keys[j].name })
	for _, k := range keys {
		fmt.Fprintf(d.Stdout, "%s=%s\n", k.name, logx.Redact(k.get(settings)))
	}
	return nil
}

func configCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Read and write local settings.json",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return configList(depsOf(cmd))
		},
	}
	get := &cobra.Command{
		Use: "get KEY", Short: "Print one settings value", Args: exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return configGet(depsOf(cmd), args[0])
		},
	}
	set := &cobra.Command{
		Use: "set KEY VALUE", Short: "Set one settings value", Args: exactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return configSet(depsOf(cmd), args[0], args[1])
		},
	}
	unset := &cobra.Command{
		Use: "unset KEY", Short: "Reset one value to its default", Args: exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return configUnset(depsOf(cmd), args[0])
		},
	}
	list := &cobra.Command{
		Use: "list", Short: "Print all settings values", Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return configList(depsOf(cmd))
		},
	}
	path := &cobra.Command{
		Use: "path", Short: "Print the settings.json path", Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			d := depsOf(cmd)
			fmt.Fprintln(d.Stdout, logx.Redact(d.SettingsStore.Path()))
			return nil
		},
	}
	cmd.AddCommand(get, set, unset, list, path)
	return cmd
}

// RegisterConfigCommands is the integration hook for the shared register.go.
func RegisterConfigCommands(root *cobra.Command) { root.AddCommand(configCommand()) }
