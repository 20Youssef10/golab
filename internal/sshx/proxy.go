package sshx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/20Youssef10/golab/internal/logx"
)

// bridgeShutdownGrace bounds how long bridgeProxy waits, after cancelling,
// for the copy goroutines to finish. Closing the conn unblocks both copies
// except a stdin-to-conn copy blocked reading an unowned stdin (or a
// conn-to-stdout copy blocked writing a full stdout pipe): neither can be
// interrupted by closing the conn, so waiting indefinitely would hang past
// SIGINT/SIGTERM/SIGHUP until SIGKILL (audit 2026-12-09 P1-1 / B-01).
const bridgeShutdownGrace = time.Second

// bridgeProxy is the OpenSSH ProxyCommand stdio bridge. It is a byte pump: no
// framing, no PTY, no SSH handshake of our own. Stdout is the raw SSH byte
// stream; diagnostics go to stderr.
func bridgeProxy(ctx context.Context, nc net.Conn, cfg Config) int {
	var wg sync.WaitGroup
	var once sync.Once
	closeConn := func() {
		once.Do(func() { _ = nc.Close() })
	}
	report := func(dir string, err error) {
		if err == nil || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
			return
		}
		fmt.Fprintf(cfg.Stderr, "[colab] bridge %s: %s\n", dir, logx.Redact(err.Error()))
	}

	wg.Add(2)
	go func() {
		defer wg.Done()
		_, err := io.Copy(cfg.Stdout, nc)
		report("read", err)
		closeConn()
	}()
	go func() {
		defer wg.Done()
		defer closeConn()
		_, err := io.Copy(nc, cfg.Stdin)
		report("write", err)
	}()

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		closeConn()
		select {
		case <-done:
		case <-time.After(bridgeShutdownGrace):
			// A copy is still blocked on an unowned reader/writer.
			// Abandon it rather than hang: in CLI use the process is
			// exiting, so the blocked goroutine dies with it; the
			// goroutine exits on its own if the reader/writer ever
			// unblocks. Suppressing its late diagnostic relies on
			// report's ctx.Err() check above.
		}
	}
	return 0
}
