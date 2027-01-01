//go:build windows

package sshx

import (
	"golang.org/x/sys/windows"
)

const (
	enableVirtualTerminalInput  = 0x0200
	enableVirtualTerminalOutput = 0x0004
)

// enableVirtualTerminal turns on VT input/output for a Windows console and
// returns a function that restores the original modes on every exit path
// (doc 04 §4). On a non-console handle it is a no-op.
//
// The console is also switched to UTF-8 (code page 65001) for the session.
// The output code page is console-wide state that outlives this process's
// raw mode: left at 65001, it would change how the shell and every later
// program's output is decoded. The original code page is therefore captured
// first and restored by the returned function alongside the modes.
func enableVirtualTerminal(fd uintptr) func() {
	h := windows.Handle(fd)
	var inMode, outMode uint32
	if err := windows.GetConsoleMode(h, &inMode); err != nil {
		return func() {}
	}
	if err := windows.GetConsoleMode(windows.Handle(windows.Stdout), &outMode); err != nil {
		return func() {}
	}
	origCP, cpErr := windows.GetConsoleOutputCP()
	_ = windows.SetConsoleOutputCP(65001)
	_ = windows.SetConsoleMode(h, inMode|enableVirtualTerminalInput)
	_ = windows.SetConsoleMode(windows.Handle(windows.Stdout), outMode|enableVirtualTerminalOutput)
	return func() {
		_ = windows.SetConsoleMode(h, inMode)
		_ = windows.SetConsoleMode(windows.Handle(windows.Stdout), outMode)
		// Only restore a code page that was actually read; 0 means the
		// query failed and is not a valid code page to set.
		if cpErr == nil && origCP != 0 {
			_ = windows.SetConsoleOutputCP(origCP)
		}
	}
}
