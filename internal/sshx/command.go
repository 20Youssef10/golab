package sshx

import (
	shellquote "github.com/kballard/go-shellquote"
)

// Mode is the SSH mode tag sent in the second colab-client-agent query value.
type Mode string

const (
	ModeInteractive Mode = "interactive"
	ModeProxy       Mode = "proxy"
	ModeCmd         Mode = "cmd"
)

// NormalizeMode maps unknown modes to proxy, as upstream does for its hidden
// --colab-internal-mode option.
func NormalizeMode(mode Mode) Mode {
	switch mode {
	case ModeInteractive, ModeCmd, ModeProxy:
		return mode
	default:
		return ModeProxy
	}
}

// CommandLine renders CMD for the remote shell. One argument is a shell line
// (as with OpenSSH); several are POSIX-quoted into an exact argv (upstream
// shlex.join).
func CommandLine(cmd []string) string {
	switch len(cmd) {
	case 0:
		return ""
	case 1:
		return cmd[0]
	default:
		return shellquote.Join(cmd...)
	}
}

// RemoteInteractiveCommand lands the login shell in Colab's working dir.
const remoteInteractiveCommand = "cd /content 2>/dev/null; exec ${SHELL:-/bin/bash} -l"

// RemoteInteractiveCommand is the remote command for an interactive session.
func RemoteInteractiveCommand() string { return remoteInteractiveCommand }

// RemoteCommand builds the remote command for `colab ssh -- CMD`.
func RemoteCommand(cmd []string) string {
	return "cd /content 2>/dev/null; " + CommandLine(cmd)
}
