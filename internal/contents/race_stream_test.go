package contents

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/20Youssef10/golab/internal/logx"
)

// H-10 (AUDIT-05): refreshTokenForChunk mutates the client's token and base
// URL while send reads them. Concurrent uploads sharing one client (the
// documented long-upload token-refresh shape) raced on those fields; this
// test hammers both sides and is run under -race.
func TestRefreshTokenConcurrentWithSends(t *testing.T) {
	srv := newTreeFake(t)
	srv.setDir("content", map[string]any{"name": "a.txt", "type": "file"})
	srv.mu.Lock()
	srv.files["content/a.txt"] = []byte("hi")
	srv.mu.Unlock()

	cfg := testConfig(srv.URL)
	var counter atomic.Int64
	cfg.RefreshToken = func(context.Context) (RefreshInfo, error) {
		n := counter.Add(1)
		return RefreshInfo{
			Token:   logx.NewSecret(fmt.Sprintf("tok-%d", n)),
			BaseURL: srv.URL,
		}, nil
	}
	cc := mustClient(t, cfg).(*client)

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				_ = cc.refreshTokenForChunk(context.Background())
			}
		}
	}()
	for i := 0; i < 40; i++ {
		if _, err := cc.List(context.Background(), "content"); err != nil {
			t.Fatalf("List during refresh: %v", err)
		}
	}
	close(stop)
	<-done
}

// H-10 (AUDIT-05): DownloadDir must stream file content to disk (mirroring
// ReadStream) instead of retaining whole decoded files in RAM (the
// P3-7 completion scanner streams or spools string content; see
// decodeModel's memory note). Externally this is a correctness guard over
// a multi-megabyte binary payload: the bytes on disk must match exactly,
// including NULs and non-UTF-8 octets. The tree fake marshals maps, so
// "content" precedes "format" on the wire and the spool path is exercised.
func TestDownloadDirStreamsLargeFile(t *testing.T) {
	srv := newTreeFake(t)
	srv.setDir("content/proj", map[string]any{"name": "big.bin", "type": "file"})
	want := make([]byte, 2<<20)
	for i := range want {
		want[i] = byte(i % 251)
	}
	srv.mu.Lock()
	srv.files["content/proj/big.bin"] = want
	srv.mu.Unlock()
	c := mustClient(t, testConfig(srv.URL))

	dest := filepath.Join(t.TempDir(), "out")
	n, err := c.DownloadDir(context.Background(), "content/proj", dest)
	if err != nil {
		t.Fatalf("DownloadDir: %v", err)
	}
	if n != 1 {
		t.Fatalf("count = %d, want 1", n)
	}
	assertFileBytes(t, filepath.Join(dest, "big.bin"), want)
}

// BUG-06 (zip audit): the per-request timeout must be scoped to a single
// send+read, not shared across the whole recursion. The fake server gates
// every response until released, and the test releases requests one at a
// time 600ms apart against a 2s per-request budget: each individual
// request completes in ~0ms once released (far inside its budget), but
// the cumulative tree takes >2s (beyond one budget). The old
// shared-context implementation failed the later children at the shared
// deadline; per-request scoping completes the whole tree. No server-side
// sleeping is involved: elapsed time is driven by the release pacing
// alone. Margins are wide (1.4s slack) because the pacing goroutine
// itself can be starved on loaded CI runners — the original 200ms/450ms
// pair (250ms slack) flaked on macos-latest (2026-12-09).
func TestDownloadDirPerRequestTimeoutNotWholeTree(t *testing.T) {
	const perRequestTimeout = 2 * time.Second
	gate := make(chan struct{}, 16)
	srv := newFakeContents(t, func(w http.ResponseWriter, r *http.Request) {
		<-gate // released by the test goroutine, one request at a time
		p := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/contents/"), "/")
		if p == "content/proj" {
			entries := []any{}
			for i := 1; i <= 4; i++ {
				entries = append(entries, map[string]any{"name": fmt.Sprintf("f%d.txt", i), "type": "file"})
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"name": "proj", "path": p, "type": "directory", "content": entries,
			})
			return
		}
		if strings.HasPrefix(p, "content/proj/") {
			writeJSON(w, http.StatusOK, map[string]any{
				"name": path.Base(p), "path": p, "type": "file", "format": "base64",
				"content": base64.StdEncoding.EncodeToString([]byte("x")),
			})
			return
		}
		writeJSON(w, http.StatusNotFound, map[string]any{"message": "not found"})
	})
	cc := mustClient(t, testConfig(srv.URL)).(*client)
	cc.requestTimeout = perRequestTimeout

	dest := filepath.Join(t.TempDir(), "out")
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case gate <- struct{}{}:
				select {
				case <-stop:
					return
				case <-time.After(600 * time.Millisecond):
				}
			case <-stop:
				return
			}
		}
	}()
	start := time.Now()
	n, err := cc.DownloadDir(context.Background(), "content/proj", dest)
	elapsed := time.Since(start)
	close(stop)
	wg.Wait()
	if err != nil {
		t.Fatalf("DownloadDir with per-request timeout: %v after %v", err, elapsed)
	}
	if n != 4 {
		t.Fatalf("count = %d, want 4 (elapsed %v)", n, elapsed)
	}
	// Sanity: cumulative time really did cross the shared-deadline point
	// (5 gated requests paced 600ms apart), so a whole-tree deadline
	// implementation could not have passed.
	if elapsed <= perRequestTimeout {
		t.Fatalf("elapsed %v did not cross the %v budget: pacing ineffective", elapsed, perRequestTimeout)
	}
	for i := 1; i <= 4; i++ {
		assertFileBytes(t, filepath.Join(dest, fmt.Sprintf("f%d.txt", i)), []byte("x"))
	}
}
