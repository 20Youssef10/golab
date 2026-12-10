package sshx

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/20Youssef10/golab/internal/logx"
	"github.com/20Youssef10/golab/internal/platform"
)

// Config is the plain-value input to Runner. It deliberately has no session
// store or CLI dependency: the caller resolves the session and auto-create.
type Config struct {
	// ProxyURL is the runtime proxy base URL (https://… or http://… for tests).
	ProxyURL string
	// Token is the data-plane runtime proxy token.
	Token logx.Secret
	// Mode selects interactive / cmd / proxy (unknown ⇒ proxy).
	Mode Mode
	// Identity is --identity (a .pub or private key path); empty discovers keys.
	Identity string
	// Command is `[-- CMD…]`: one word is a shell line, many are POSIX argv.
	Command []string

	// Stdin/Stdout/Stderr default to the process streams. In proxy mode stdout
	// is the raw SSH byte stream; all diagnostics go to stderr.
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer

	// StdinTTY/StdoutTTY override platform TTY detection (nil ⇒ auto-detect).
	// `-- CMD` uses a PTY only when BOTH are terminals.
	StdinTTY  *bool
	StdoutTTY *bool

	// Teardown is the --rm callback. sshx accepts a function rather than
	// importing internal/state. Diagnostics from it are written to Stderr.
	Teardown func(context.Context) error

	// ClientAgent defaults to DefaultClientAgent(). HandshakeTimeout bounds the
	// WebSocket upgrade (default 30 s). HTTPClient overrides the default one.
	ClientAgent      string
	HandshakeTimeout time.Duration
	HTTPClient       *http.Client

	// Logger defaults to logx.Logger().
	Logger *slog.Logger

	// HostKeyStore supplies TOFU host-key persistence for the embedded SSH
	// client. When nil, a file store in the config dir is used. It is an
	// interface of plain values so sshx stays free of state/CLI dependencies.
	HostKeyStore HostKeyStore

	// OnSecondSignal, when set, is invoked exactly once when a second
	// termination signal arrives while a run is in progress (E1/P2-2).
	// The caller owns forceful exit in that case, so sshx never calls
	// signal.Reset — which would unregister every Notify channel for
	// those signals, including the caller's own watcher. When nil
	// (stand-alone library use), a second signal instead restores the
	// default disposition so a further signal kills the process.
	OnSecondSignal func()

	// KeepAliveInterval, when > 0, sends keepalive@openssh.com global
	// requests at this cadence during an embedded session (E6); two
	// consecutive failures close the client so a wedged session unwinds
	// through the ctx watcher instead of hanging until the next
	// keypress. Zero (the default) disables keepalives entirely —
	// OpenSSH's own default is also off, and some servers/proxies
	// dislike wantReply global requests. The CLI does not set it.
	KeepAliveInterval time.Duration

	// ExpectedHostKey is the user-supplied expected SHA256 fingerprint from
	// --accept-host-key (with or without the SHA256: prefix). Empty means plain
	// TOFU. It never disables verification: New wraps the store so the expected
	// value is checked against the live key at handshake BEFORE it is recorded,
	// and against the stored pin on later uses. No env var sets this field.
	ExpectedHostKey string
}

// Runner executes one SSH connection. Construct a fresh Runner per command.
type Runner struct {
	cfg    Config
	logger *slog.Logger
	// terminalRestore is the exactly-once gate for interactive raw-mode
	// (and Windows VT) restoration, shared by runInteractive's defer and
	// the second-signal escalation path (E1/P2-2). A value field: the
	// zero value is ready, and a Runner is never copied after New. It is
	// re-armed (reset) at the start of every run, so sequential reuse of
	// one Runner does not strand the gate spent (P3-9); concurrent runs
	// on one Runner remain unsupported.
	terminalRestore restoreGate
}

// New validates and fills in defaults.
func New(cfg Config) (*Runner, error) {
	if cfg.Stdin == nil {
		cfg.Stdin = os.Stdin
	}
	if cfg.Stdout == nil {
		cfg.Stdout = os.Stdout
	}
	if cfg.Stderr == nil {
		cfg.Stderr = os.Stderr
	}
	if cfg.ClientAgent == "" {
		cfg.ClientAgent = DefaultClientAgent()
	}
	if cfg.HandshakeTimeout <= 0 {
		cfg.HandshakeTimeout = 30 * time.Second
	}
	if cfg.Logger == nil {
		cfg.Logger = logx.Logger()
	}
	if cfg.ExpectedHostKey != "" {
		expected, err := NormalizeHostKeyFingerprint(cfg.ExpectedHostKey)
		if err != nil {
			return nil, err
		}
		base := cfg.HostKeyStore
		if base == nil {
			base, err = NewFileHostKeyStore("")
			if err != nil {
				return nil, err
			}
		}
		cfg.HostKeyStore = &expectedHostKeyStore{inner: base, expected: expected}
	}
	return &Runner{cfg: cfg, logger: cfg.Logger}, nil
}

func (r *Runner) stdinTTY() bool {
	if r.cfg.StdinTTY != nil {
		return *r.cfg.StdinTTY
	}
	return platform.IsStdinTTY()
}

func (r *Runner) stdoutTTY() bool {
	if r.cfg.StdoutTTY != nil {
		return *r.cfg.StdoutTTY
	}
	return platform.IsStdoutTTY()
}
