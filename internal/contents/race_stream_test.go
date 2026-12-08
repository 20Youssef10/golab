package contents

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"path"
	"path/filepath"
	"strings"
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
// ReadStream) instead of decoding whole files into RAM. Externally this is
// a correctness guard over a multi-megabyte binary payload: the bytes on
// disk must match exactly, including NULs and non-UTF-8 octets.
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
// send+read, not shared across the whole recursion. With ~100ms of latency
// per request and a 2.5s budget, a parent directory plus four files takes
// well over the budget in total yet each individual request fits easily;
// the old shared-context implementation failed at the budget because the
// parent's deadline was inherited by every descendant. Margins are wide:
// the property under test is budget-vs-total, not local timer precision
// (loaded CI runners overshoot small budgets by hundreds of ms).
func TestDownloadDirPerRequestTimeoutNotWholeTree(t *testing.T) {
	srv := newFakeContents(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(100 * time.Millisecond)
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
	cc.requestTimeout = 2500 * time.Millisecond

	dest := filepath.Join(t.TempDir(), "out")
	start := time.Now()
	n, err := cc.DownloadDir(context.Background(), "content/proj", dest)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("DownloadDir with per-request timeout: %v after %v", err, elapsed)
	}
	if n != 4 {
		t.Fatalf("count = %d, want 4 (elapsed %v)", n, elapsed)
	}
	for i := 1; i <= 4; i++ {
		assertFileBytes(t, filepath.Join(dest, fmt.Sprintf("f%d.txt", i)), []byte("x"))
	}
}
