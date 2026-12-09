//go:build windows

package sshx

import (
	"reflect"
	"testing"
)

// E7/P3-9: on Windows there is no SIGHUP, so installConsoleClose
// registers the teardown callback in the consoleHandlers map behind a
// single SetConsoleCtrlHandler callback. The registry contract under
// test: installing registers exactly this handler, and the returned
// stop function unregisters exactly it (other handlers, e.g. from a
// concurrent InstallTerminationSignals, are untouched). No real console
// event is fired — CI has no controllable console-close source.
func TestWindowsConsoleCloseHandlerRegistration(t *testing.T) {
	called := false
	fn := func() { called = true }
	fnPtr := reflect.ValueOf(fn).Pointer()

	countFn := func() int {
		consoleMu.Lock()
		defer consoleMu.Unlock()
		n := 0
		for h := range consoleHandlers {
			if reflect.ValueOf(consoleHandlers[h]).Pointer() == fnPtr {
				n++
			}
		}
		return n
	}

	if got := countFn(); got != 0 {
		t.Fatalf("handler registered %d times before install; want 0", got)
	}
	stop := installConsoleClose(fn)
	if got := countFn(); got == 0 {
		// SetConsoleCtrlHandler refused registration in this process
		// (e.g. no console attached): installConsoleClose deliberately
		// degrades to a no-op stop function, so there is no registry
		// contract to pin here.
		stop()
		t.Skip("console handler registration unavailable in this process")
	}
	if got := countFn(); got != 1 {
		t.Fatalf("handler registered %d times after install; want 1", got)
	}
	if called {
		t.Fatal("handler fired during registration")
	}

	stop()
	if got := countFn(); got != 0 {
		t.Fatalf("handler registered %d times after stop; want 0", got)
	}
	// Stopping twice is safe and remains unregistered.
	stop()
	if got := countFn(); got != 0 {
		t.Fatalf("handler registered %d times after second stop; want 0", got)
	}
}
