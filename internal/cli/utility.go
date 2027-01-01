package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/20Youssef10/golab/internal/app"
	"github.com/20Youssef10/golab/internal/history"
	"github.com/20Youssef10/golab/internal/platform"
	"github.com/20Youssef10/golab/internal/version"
)

const defaultFrontendHost = "https://colab.research.google.com"

func urlCommand() *cobra.Command {
	var name, host string
	var open bool
	cmd := &cobra.Command{
		Use:         "url",
		Annotations: map[string]string{noTTLEnforcementAnnotation: "true"},
		Short:       "Print a browser URL that connects to an existing session",
		Args:        noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			d := depsOf(cmd)
			if err := validateSessionName(name); err != nil {
				return err
			}
			// Validate --host before any session work or interpolation: the
			// value lands verbatim in a browser-opened URL (twice), so a
			// crafted scheme/path/query/userinfo must never reach it.
			hostClean, err := validateURLHost(host)
			if err != nil {
				return err
			}
			resolved, err := resolveSessionName(cmd.Context(), d, name)
			if err != nil {
				return sessionErr(name, err)
			}
			// CLI-09: same resolution rule as every other session command
			// (refreshes an expired proxy token instead of using a stale one).
			s, err := d.GetSession(cmd.Context(), resolved)
			if err != nil {
				return sessionErr(resolved, err)
			}
			backendPath := "/tun/m/" + s.Endpoint
			connect := fmt.Sprintf("%s/notebooks/empty.ipynb?dbu=%s#datalabBackendUrl=%s%s",
				hostClean, url.QueryEscape(backendPath), hostClean, backendPath)
			fmt.Fprintln(d.Stdout, connect)
			if open {
				openBrowser(connect)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&name, "session", "s", "", "Session name")
	cmd.Flags().StringVar(&host, "host", defaultFrontendHost, "Colab frontend origin")
	cmd.Flags().BoolVar(&open, "open", false, "Also open the URL in a browser")
	return cmd
}

// validateURLHost validates a user-supplied --host value before it is
// interpolated into the browser-opened connect URL. Accepted shapes: a
// bare hostname[:port], optionally prefixed with the exact frontend
// scheme "https://" (the compiled-in default and the documented custom
// origin form both carry it) and optionally followed only by slashes,
// which are trimmed. Everything else is a usage error: another scheme
// ("://" anywhere else), a path, query or fragment, userinfo ("@"),
// whitespace/control characters, or malformed hostname labels/port.
// Hostname labels are alphanumerics and hyphens (no leading/trailing
// hyphen); the port, when present, is numeric and in range. The returned
// value is the normalized origin to interpolate (scheme preserved when
// supplied, trailing slashes trimmed).
func validateURLHost(host string) (string, error) {
	invalid := func() (string, error) {
		return "", usagef("[colab] Invalid --host %q: want a bare hostname[:port] or https://hostname[:port].", host)
	}
	if host == "" {
		return invalid()
	}
	for i := 0; i < len(host); i++ {
		if host[i] <= ' ' || host[i] == 0x7f {
			return invalid()
		}
	}
	prefix := ""
	rest := host
	if strings.HasPrefix(rest, "https://") {
		prefix = "https://"
		rest = strings.TrimPrefix(rest, prefix)
	}
	if strings.Contains(rest, "://") {
		return invalid()
	}
	rest = strings.TrimRight(rest, "/")
	if rest == "" || strings.ContainsAny(rest, "/\\?#@") {
		return invalid()
	}
	hostPart := rest
	if i := strings.LastIndexByte(rest, ':'); i >= 0 {
		// At most one colon, introducing a numeric in-range port. (A
		// second colon would leave one inside the hostname part, whose
		// label charset then rejects it.)
		hostPart = rest[:i]
		port := rest[i+1:]
		if port == "" || !validPort(port) {
			return invalid()
		}
	}
	if !validHostname(hostPart) {
		return invalid()
	}
	return prefix + rest, nil
}

// validPort reports whether port is a decimal TCP port in [1, 65535].
func validPort(port string) bool {
	n := 0
	for i := 0; i < len(port); i++ {
		c := port[i]
		if c < '0' || c > '9' {
			return false
		}
		n = n*10 + int(c-'0')
		if n > 65535 {
			return false
		}
	}
	return n >= 1
}

// validHostname reports whether host is dot-separated labels of
// alphanumerics and hyphens, each 1-63 bytes, neither starting nor ending
// with a hyphen, at most 253 bytes overall.
func validHostname(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 {
			return false
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' {
				return false
			}
		}
	}
	return true
}

func logCommand() *cobra.Command {
	var name, eventType, output string
	var lines int
	var follow bool
	cmd := &cobra.Command{
		Use:         "log",
		Annotations: map[string]string{noTTLEnforcementAnnotation: "true"},
		Short:       "Manage and view session history logs",
		Args:        noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			d := depsOf(cmd)
			if err := validateSessionName(name); err != nil {
				return err
			}
			// [tier5] -f prints new events only; exporting a live stream is
			// meaningless, so refuse the contradictory combination.
			if follow && output != "" {
				return usagef("[colab] log: -f cannot be combined with --output.")
			}
			if name == "" {
				names, err := history.ListSessions(d.HistoryDir)
				if err != nil {
					return err
				}
				if len(names) == 0 {
					fmt.Fprintln(d.Stderr, "[colab] No session history found.")
					return nil
				}
				fmt.Fprintln(d.Stderr, "[colab] Sessions with history logs:")
				for _, n := range names {
					fmt.Fprintf(d.Stdout, "  %s\n", n)
				}
				return nil
			}
			l, err := history.NewAt(d.HistoryDir, name)
			if err != nil {
				return err
			}
			filter := func(events []history.Event) []history.Event {
				out := events
				if eventType != "" {
					filtered := make([]history.Event, 0, len(out))
					for _, e := range out {
						if e.EventType == eventType {
							filtered = append(filtered, e)
						}
					}
					out = filtered
				}
				if lines > 0 && len(out) > lines {
					out = out[len(out)-lines:]
				}
				return out
			}
			events, err := l.ReadContext(cmd.Context())
			if err != nil {
				return err
			}
			if len(events) == 0 && !follow {
				fmt.Fprintf(d.Stderr, "[colab] No history found for session '%s'.\n", name)
				return nil
			}
			shown := filter(events)
			if output != "" {
				format := strings.TrimPrefix(strings.ToLower(filepath.Ext(output)), ".")
				if format == "" {
					format = "txt"
				}
				data, err := history.ExportWithSession(shown, format, name)
				if err != nil {
					return errors.New(err.Error())
				}
				// Shared atomic write (SEC-07): overwriting an existing
				// export works on Windows (no pre-delete window).
				if err := platform.WriteFileAtomic(output, data, 0o600); err != nil {
					return err
				}
				return nil
			}
			for _, e := range shown {
				printHistoryEvent(d, e)
			}
			if !follow {
				return nil
			}
			seen := len(events)
			tick := func(ctx context.Context) error {
				all, err := l.ReadContext(ctx)
				if err != nil {
					return err
				}
				if len(all) <= seen {
					return nil
				}
				fresh := all[seen:]
				seen = len(all)
				for _, e := range fresh {
					if eventType != "" && e.EventType != eventType {
						continue
					}
					printHistoryEvent(d, e)
				}
				return nil
			}
			return watchLoopFn(cmd.Context(), defaultFollowInterval, 0, tick)
		},
	}
	cmd.Flags().StringVarP(&name, "session", "s", "", "Session name")
	cmd.Flags().IntVarP(&lines, "lines", "n", 0, "Number of recent events to show")
	cmd.Flags().StringVarP(&eventType, "type", "t", "", "Filter by event type")
	cmd.Flags().StringVarP(&output, "output", "o", "", "Export to FILE (.ipynb, .md, .txt, .jsonl)")
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "Print new events until interrupted") // [tier5]
	return cmd
}

func historyFields(e history.Event) map[string]any {
	m := map[string]any{}
	if len(e.Payload) > 0 {
		_ = json.Unmarshal(e.Payload, &m)
	}
	return m
}

func fieldString(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func printHistoryEvent(d *app.Deps, e history.Event) {
	ts := e.Timestamp.UTC().Format("2006-01-02 15:04:05")
	f := historyFields(e)
	switch e.EventType {
	case history.EventExecution:
		code := strings.TrimSpace(fieldString(f, "code"))
		first := strings.SplitN(code, "\n", 2)[0]
		runes := []rune(first)
		if len(runes) > 60 {
			first = string(runes[:60])
		}
		fmt.Fprintf(d.Stdout, "[%s] EXEC: %s...\n", ts, first)
	case history.EventFileOperation:
		target := fieldString(f, "path")
		if target == "" {
			target = fieldString(f, "remote")
		}
		fmt.Fprintf(d.Stdout, "[%s] FILE: %s %s\n", ts, fieldString(f, "op"), target)
	case history.EventAutomation:
		fmt.Fprintf(d.Stdout, "[%s] AUTO: %s\n", ts, fieldString(f, "op"))
	case history.EventStdinRequest:
		fmt.Fprintf(d.Stdout, "[%s] INPT: %s\n", ts, strings.TrimSpace(fieldString(f, "prompt")))
	case history.EventInputReply:
		fmt.Fprintf(d.Stdout, "[%s] RPLY: %s\n", ts, strings.TrimSpace(fieldString(f, "value")))
	default:
		fmt.Fprintf(d.Stdout, "[%s] EVENT: %s\n", ts, e.EventType)
	}
}

func versionCommand() *cobra.Command {
	return &cobra.Command{
		Use:         "version",
		Annotations: map[string]string{noTTLEnforcementAnnotation: "true"},
		Short:       "Show the version of the Colab CLI",
		Args:        noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			fmt.Fprintln(depsOf(cmd).Stdout, version.String())
			return nil
		},
	}
}

func helpCommand() *cobra.Command {
	return &cobra.Command{
		Use:         "help [COMMAND...]",
		Annotations: map[string]string{noTTLEnforcementAnnotation: "true"},
		Short:       "Show help for a command",
		RunE: func(cmd *cobra.Command, args []string) error {
			d := depsOf(cmd)
			root := cmd.Root()
			target := root
			if len(args) > 0 {
				// root.Find resolves the whole path ("account list" -> the
				// list subcommand) and reports any unconsumed remainder.
				// The rejection test is therefore "the found command is the
				// root, lookup failed, or args remain" — comparing
				// target.Name() to args[0] would reject every subcommand
				// path, since Name() is the LAST element ("list").
				found, remaining, err := root.Find(args)
				if err != nil || found == nil || found == root || len(remaining) > 0 {
					return exitf(2, "No such command '%s'.", args[0])
				}
				target = found
			}
			// Help() (not UsageString()) so the Long description is shown.
			// Render into a buffer and write through d.Stdout so the text
			// still honours the command's configured output stream (the
			// agentout wrapper under --output, the captured buffer in
			// tests) instead of cobra's own writer.
			var buf bytes.Buffer
			prevOut := target.OutOrStdout()
			target.SetOut(&buf)
			helpErr := target.Help()
			target.SetOut(prevOut)
			if helpErr != nil {
				return helpErr
			}
			fmt.Fprint(d.Stdout, buf.String())
			return nil
		},
	}
}

func completionCommand() *cobra.Command {
	return &cobra.Command{
		Use:       "completion bash|zsh|fish|powershell",
		Short:     "Generate shell completion scripts",
		Args:      exactArgs(1),
		ValidArgs: []string{"bash", "zsh", "fish", "powershell"},
		RunE: func(cmd *cobra.Command, args []string) error {
			d := depsOf(cmd)
			var buf bytes.Buffer
			switch args[0] {
			case "bash":
				_ = cmd.Root().GenBashCompletion(&buf)
			case "zsh":
				_ = cmd.Root().GenZshCompletion(&buf)
			case "fish":
				_ = cmd.Root().GenFishCompletion(&buf, true)
			case "powershell":
				_ = cmd.Root().GenPowerShellCompletion(&buf)
			default:
				return usagef("[colab] Unsupported shell %q.", args[0])
			}
			_, err := d.Stdout.Write(buf.Bytes())
			return err
		},
	}
}

func registerUtilityCommands(root *cobra.Command) {
	root.AddCommand(completionCommand())
	root.AddCommand(helpCommand())
	root.AddCommand(logCommand())
	root.AddCommand(urlCommand())
	root.AddCommand(versionCommand())
}

// launchBrowserFunc is a package variable so tests can stub it and assert that
// `url --open` launches exactly the URL it printed (and that the default does
// not). Production uses launchSystemBrowser.
var launchBrowserFunc = launchSystemBrowser

// browserLaunchCommand selects a launcher for the current host. lookPath and
// isWSL are parameters so the choice is testable without touching the real
// filesystem. Termux and WSL get their native launchers when available.
func browserLaunchCommand(target, goos string, isWSL bool, lookPath func(string) (string, error)) (string, []string) {
	if goos == "windows" {
		return "rundll32", []string{"url.dll,FileProtocolHandler", target}
	}
	if _, err := lookPath("termux-open-url"); err == nil {
		return "termux-open-url", []string{target}
	}
	if goos == "darwin" {
		return "open", []string{target}
	}
	if goos == "linux" && isWSL {
		if _, err := lookPath("wslview"); err == nil {
			return "wslview", []string{target}
		}
	}
	return "xdg-open", []string{target}
}

// detectWSL is a cheap, read-only probe; no environment-variable workarounds
// are introduced (AGENTS.md platform rules).
func detectWSL() bool {
	if goruntime.GOOS != "linux" {
		return false
	}
	b, err := os.ReadFile("/proc/version")
	if err != nil {
		return false
	}
	v := strings.ToLower(string(b))
	return strings.Contains(v, "microsoft") || strings.Contains(v, "wsl")
}

// launchSystemBrowser makes a best-effort, detached attempt to open the URL.
// It deliberately uses plain exec.Command (not CommandContext): this is a
// fire-and-forget launcher, so the timeout context would only strand the
// stdlib Cmd watcher goroutine when it fired (there is no waiter). Start()
// does not block the command, and with no Stdout/Stderr wired the launcher's
// output goes to os.DevNull — piped stdout stays byte-exact. On a headless
// host the caller has already printed the URL, so a false return is
// harmless; no URL (which may carry a token) is ever put in an error message.
func launchSystemBrowser(target string) bool {
	name, args := browserLaunchCommand(target, goruntime.GOOS, detectWSL(), exec.LookPath)
	if _, err := exec.LookPath(name); err != nil {
		return false
	}
	//nolint:noctx // detached fire-and-forget launcher: a context would only strand Cmd.watchCtx (see launchSystemBrowser).
	cmd := exec.Command(name, args...) // #nosec G204 -- fixed launcher, URL is an argument
	return cmd.Start() == nil
}

func openBrowser(target string) bool { return launchBrowserFunc(target) }
