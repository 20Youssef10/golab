//go:build windows

package sshx

import (
	"io"
	"net"
	"time"

	pageant "github.com/davidmz/go-pageant"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// dialSystemAgentSigners consults the Windows OpenSSH agent named pipe and
// then Pageant (doc 04 §2, ADR-005). It returns the signers and, when the
// named pipe supplied any, a closer for that pipe connection (the pipe
// signers retain it for later signing); Pageant signers need no closer.
// The pipe's synchronous ReadFile cannot honour read deadlines
// (npipe_windows.go), so its initial Signers() call is bounded by running
// it on a goroutine and closing the pipe on timeout — closing also
// terminates the agent pipeline readLoop (E3/P3-2). Any pipe failure
// closes the pipe and contributes no signers.
func dialSystemAgentSigners() ([]ssh.Signer, io.Closer) {
	var out []ssh.Signer
	var closer io.Closer
	if conn, err := dialNamedPipe(`\\.\pipe\openssh-ssh-agent`); err == nil {
		if signers, ok := boundedPipeSigners(conn); ok {
			out = append(out, signers...)
			closer = conn
		}
	}
	if pageant.Available() {
		if signers, err := pageant.New().Signers(); err == nil {
			out = append(out, signers...)
		}
	}
	return out, closer
}

// boundedPipeSigners runs the agent Signers() call for conn, giving up
// after agentSignersTimeout. On timeout or error it closes conn (which
// also terminates the pipeline readLoop blocked in ReadFile) and reports
// failure; the blocked goroutine then exits on its own. On success the
// caller owns conn through the returned signers.
func boundedPipeSigners(conn net.Conn) ([]ssh.Signer, bool) {
	type result struct {
		signers []ssh.Signer
		err     error
	}
	ch := make(chan result, 1)
	go func() {
		signers, err := agent.NewClient(conn).Signers()
		ch <- result{signers: signers, err: err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			_ = conn.Close()
			return nil, false
		}
		return r.signers, true
	case <-time.After(agentSignersTimeout):
		_ = conn.Close()
		return nil, false
	}
}
