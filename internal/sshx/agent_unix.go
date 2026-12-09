//go:build !windows

package sshx

import (
	"context"
	"io"
	"net"
	"os"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// agentDialTimeout bounds connection establishment to SSH_AUTH_SOCK; the
// initial Signers() round trip is bounded separately by
// agentSignersTimeout (E3/P3-2).
const agentDialTimeout = 5 * time.Second

// dialSystemAgentSigners talks to the OpenSSH agent over SSH_AUTH_SOCK. It
// returns the agent signers and a closer for the underlying connection
// (the signers retain that connection for later signing, so the caller
// caches the closer for the process lifetime by default). The initial
// Signers() call is bounded by a read deadline (agentSignersTimeout)
// because a wedged endpoint that accepts and never replies would
// otherwise block forever; the deadline is cleared after a successful
// list so later signing operations on the shared connection do not
// inherit it. Any failure closes the connection and returns nil.
func dialSystemAgentSigners() ([]ssh.Signer, io.Closer) {
	sock := os.Getenv("SSH_AUTH_SOCK")
	if sock == "" {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), agentDialTimeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", sock)
	if err != nil {
		return nil, nil
	}
	if err := conn.SetReadDeadline(time.Now().Add(agentSignersTimeout)); err != nil {
		_ = conn.Close()
		return nil, nil
	}
	signers, err := agent.NewClient(conn).Signers()
	if err != nil {
		_ = conn.Close()
		return nil, nil
	}
	// Clear the bound: the signers retain this connection for the
	// process lifetime (like OpenSSH) and later signing operations must
	// not inherit the list deadline.
	_ = conn.SetReadDeadline(time.Time{})
	return signers, conn
}
