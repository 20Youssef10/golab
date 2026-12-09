package sshx

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"time"

	"golang.org/x/crypto/ssh"
)

// newSSHClientConfig builds the embedded client's config. Host keys are pinned
// with TOFU (see hostkey.go): the accept-any callback of ADR-005 silently lost
// its TLS guarantee for a user-supplied plaintext ProxyURL (defect §4.12). A
// nil callback is refused rather than falling back to x/crypto/ssh's
// InsecureIgnoreHostKey default.
func newSSHClientConfig(signers []ssh.Signer, hostKey ssh.HostKeyCallback) *ssh.ClientConfig {
	if hostKey == nil {
		hostKey = func(string, net.Addr, ssh.PublicKey) error {
			return errors.New("SSH host-key callback is not configured")
		}
	}
	return &ssh.ClientConfig{
		User:            "root",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signers...)},
		HostKeyCallback: hostKey,
		ClientVersion:   "SSH-2.0-golab",
		Timeout:         15 * time.Second,
	}
}

func runCommand(ctx context.Context, nc net.Conn, key KeyMaterial, cfg Config, piped bool) (int, error) {
	fd, hasFD := uintptr(0), false
	if f, ok := cfg.Stdin.(*os.File); ok {
		fd, hasFD = f.Fd(), true
	}
	return runSSH(ctx, nc, key, cfg, RemoteCommand(cfg.Command), !piped, fd, hasFD)
}

func (r *Runner) runInteractive(ctx context.Context, nc net.Conn, key KeyMaterial, cfg Config) (int, error) {
	fd := uintptr(0)
	rawOK := false
	// P3-4: a PTY is requested only when BOTH stdin and stdout are
	// terminals (mirroring runCommand's piped definition). Interactive
	// mode previously requested one unconditionally, so a piped stdin
	// (`echo hi | golab ssh`) got terminal output processing (ONLCR)
	// and merged remote stderr instead of byte-exact streams. TTY
	// detection goes through the Runner helpers so a nil override
	// auto-detects the process streams (and tests can force either
	// side) instead of treating nil as "terminal".
	tty := r.stdinTTY()
	wantPTY := tty && r.stdoutTTY()
	if f, ok := cfg.Stdin.(*os.File); ok && tty {
		if candidate, ok := rawFD(f); ok {
			fd, rawOK = candidate, true
		}
	}
	if rawOK {
		restoreVT := enableVirtualTerminal(fd)
		state, err := enterRawMode(fd)
		if err != nil {
			restoreVT()
			return 255, fmt.Errorf("raw terminal mode: %w", err)
		}
		// Terminal restore is registered in the Runner's gate, shared
		// with the second-signal escalation path (E1/P2-2): whichever
		// runs first — this defer on normal return (and on panic), or
		// the escalation callback composed in run — performs the
		// restore exactly once, in the original order (raw state first,
		// then VT modes). On Ctrl-C the signal handler in Runner.Run
		// cancels ctx, which unblocks the session and reaches this defer
		// too; console-close is covered by the Windows console handler
		// installed there. Residual: if the CLI root watcher's
		// os.Exit(130) wins its race against the escalation dispatch,
		// neither defer nor gate runs (see the composition site in run).
		r.terminalRestore.set(func() {
			_ = state.restore()
			restoreVT()
		})
		defer r.terminalRestore.restore()
	}
	// F-05: hasFD tracks "stdin is a raw-capable terminal" separately from the
	// fd value — os.Stdin.Fd() is 0 on Unix, so fd != 0 must never gate the
	// resize watcher. wantPTY is gated on both stdio sides being
	// terminals (P3-4, above); rawOK still requires a raw-capable stdin
	// file for the resize watcher.
	return runSSH(ctx, nc, key, cfg, RemoteInteractiveCommand(), wantPTY, fd, rawOK)
}

func runSSH(ctx context.Context, nc net.Conn, key KeyMaterial, cfg Config,
	command string, wantPTY bool, fd uintptr, hasFD bool) (int, error) {

	store := cfg.HostKeyStore
	if store == nil {
		var err error
		store, err = NewFileHostKeyStore("")
		if err != nil {
			return 255, fmt.Errorf("host-key store: %w", err)
		}
	}
	host, err := hostIdentity(cfg.ProxyURL)
	if err != nil {
		return 255, fmt.Errorf("host-key identity: %w", err)
	}
	cc, chans, reqs, err := ssh.NewClientConn(nc, host,
		newSSHClientConfig(key.Signers, tofuHostKeyCallback(store, host)))
	if err != nil {
		return 255, fmt.Errorf("SSH handshake failed: %w", err)
	}
	client := ssh.NewClient(cc, chans, reqs)
	defer client.Close()

	session, err := client.NewSession()
	if err != nil {
		return 255, fmt.Errorf("SSH session failed: %w", err)
	}
	defer session.Close()

	// DRIFT-07: honour ctx cancellation locally. session.Run blocks until the
	// remote command exits or its stdin/stdout copies finish; closing the
	// session and client interrupts those copies even when the connection
	// carries a different (e.g. background) context. done stops the watcher
	// on normal return so no goroutine outlives runSSH.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = session.Close()
			_ = client.Close()
		case <-done:
		}
	}()

	// E6: optional SSH-level keepalive. Off by default (mirroring
	// OpenSSH); when enabled, repeated failure closes the client so
	// the session unwinds via the same paths as a ctx cancellation.
	if cfg.KeepAliveInterval > 0 {
		go keepAliveLoop(client, cfg.KeepAliveInterval, done)
	}

	if wantPTY {
		width, height := 80, 24
		if hasFD {
			width, height = terminalSize(fd)
		}
		if err := session.RequestPty("xterm-256color", height, width, nil); err != nil {
			return 255, fmt.Errorf("pty-req failed: %w", err)
		}
		sendWindowChange(session, width, height)
		if hasFD {
			watcherCtx, stopWatcher := context.WithCancel(ctx)
			defer stopWatcher()
			sizes := make(chan windowSize, 1)
			go startResizeWatcherFn(watcherCtx, fd, sizes)
			go func() {
				for {
					select {
					case <-ctx.Done():
						return
					case <-done:
						return
					case sz := <-sizes:
						sendWindowChange(session, sz.width, sz.height)
					}
				}
			}()
		}
	}

	session.Stdin = cfg.Stdin
	session.Stdout = cfg.Stdout
	session.Stderr = cfg.Stderr

	err = session.Run(command)
	if err == nil {
		return 0, nil
	}
	var exitErr *ssh.ExitError
	if errors.As(err, &exitErr) {
		if exitErr.Signal() != "" {
			// OpenSSH reports a signal-killed remote command as 255.
			return 255, nil
		}
		return exitErr.ExitStatus(), nil
	}
	var missing *ssh.ExitMissingError
	if errors.As(err, &missing) {
		return 255, nil
	}
	return 255, err
}

// keepAliveName is the OpenSSH global-request keepalive name (E6).
const keepAliveName = "keepalive@openssh.com"

// maxKeepAliveFailures is the number of consecutive failed keepalive
// requests (transport error or a false reply) after which the client is
// closed: a single transient failure must not kill a healthy session,
// but a wedged or half-open peer must not hang it until a keypress.
const maxKeepAliveFailures = 2

// keepAliveLoop sends keepalive@openssh.com global requests with
// wantReply=true at interval cadence until done closes (runSSH exit) or
// repeated failure closes the client. A successful reply resets the
// failure count.
func keepAliveLoop(client *ssh.Client, interval time.Duration, done <-chan struct{}) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	failures := 0
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
		}
		ok, _, err := client.SendRequest(keepAliveName, true, nil)
		if err != nil || !ok {
			failures++
			if failures >= maxKeepAliveFailures {
				_ = client.Close()
				return
			}
			continue
		}
		failures = 0
	}
}

// sendWindowChange emits the initial and subsequent window-change requests.
func sendWindowChange(session *ssh.Session, width, height int) {
	_, _ = session.SendRequest("window-change", false,
		marshalUint32s(uint32(width), uint32(height), 0, 0))
}

func marshalUint32s(vals ...uint32) []byte {
	b := make([]byte, 4*len(vals))
	for i, v := range vals {
		binary.BigEndian.PutUint32(b[i*4:], v)
	}
	return b
}
