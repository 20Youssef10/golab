package sshx

import (
	"strings"
	"testing"

	shellquote "github.com/kballard/go-shellquote"
)

// Ports upstream tests/test_ssh_cmd.py::test_ssh_cmd_forwards_argv_and_exit_code
// (quoting half): one argument is a shell line, N arguments are POSIX-quoted argv.
func TestCommandLineQuoting(t *testing.T) {
	cases := []struct {
		cmd  []string
		want string
	}{
		{[]string{"ls / | wc -l"}, "ls / | wc -l"},
		{[]string{"python", "-c", "print(1)"}, `python -c print\(1\)`},
		{[]string{"echo", "-i", "--rm"}, "echo -i --rm"},
		{[]string{"ls", "*.py", "$HOME"}, `ls \*.py \$HOME`},
	}
	for _, tc := range cases {
		if got := CommandLine(tc.cmd); got != tc.want {
			t.Errorf("CommandLine(%q) = %q; want %q", tc.cmd, got, tc.want)
		}
	}
	// N-argument output must round-trip through a POSIX shell parser.
	cmd := []string{"grep", "-i", "foo bar", "a'b", "$(touch /tmp/pwned)"}
	got, err := shellquote.Split(CommandLine(cmd))
	if err != nil {
		t.Fatalf("shellquote.Split: %v", err)
	}
	if strings.Join(got, "\x00") != strings.Join(cmd, "\x00") {
		t.Fatalf("round trip = %q; want %q", got, cmd)
	}
}

// Ports upstream tests/test_ssh_workdir.py::test_default_remote_dir_is_content
// and tests/test_ssh_cmd.py::test_ssh_without_cmd_builds_interactive_argv.
func TestRemoteCommands(t *testing.T) {
	if got := RemoteInteractiveCommand(); got != "cd /content 2>/dev/null; exec ${SHELL:-/bin/bash} -l" {
		t.Fatalf("interactive command = %q", got)
	}
	if got := RemoteCommand([]string{"echo hi"}); got != "cd /content 2>/dev/null; echo hi" {
		t.Fatalf("cmd command = %q", got)
	}
	if got := RemoteCommand([]string{"ls", "$HOME"}); got != `cd /content 2>/dev/null; ls \$HOME` {
		t.Fatalf("cmd argv = %q", got)
	}
}

func TestNormalizeMode(t *testing.T) {
	for _, tc := range []struct{ in, want Mode }{
		{ModeInteractive, ModeInteractive},
		{ModeCmd, ModeCmd},
		{ModeProxy, ModeProxy},
		{"interactive&colab-runtime-proxy-token=evil", ModeProxy},
		{"", ModeProxy},
	} {
		if got := NormalizeMode(tc.in); got != tc.want {
			t.Errorf("NormalizeMode(%q) = %q; want %q", tc.in, got, tc.want)
		}
	}
}
