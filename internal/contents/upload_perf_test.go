package contents

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Upload request-count baselines (wave-1 addendum: "uploading is too slow
// even for KB/MB files"). These count wire requests per operation against a
// fake Contents server so optimisation claims rest on measured counts, not
// impressions. Fakes only; no live VM.

func countRequests(reqs []recordedRequest, method, pathContains string) int {
	n := 0
	for _, r := range reqs {
		if r.method == method && strings.Contains(r.escapedPath, pathContains) {
			n++
		}
	}
	return n
}

// (a) A small file that fits in one request is exactly one PUT and no
// trailing verification GET (the single-shot fast path).
func TestUploadSmallFileSinglePutBaseline(t *testing.T) {
	srv := newFakeContents(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"type": "file"})
	})
	c := mustClient(t, testConfig(srv.URL))
	data := bytes.Repeat([]byte("k"), 2048) // 2 KiB
	if err := c.WriteStream(context.Background(), "content/small.txt", bytes.NewReader(data), DefaultChunkSize); err != nil {
		t.Fatalf("WriteStream small: %v", err)
	}
	reqs := srv.requests()
	puts := countRequests(reqs, http.MethodPut, "/api/contents/content/small.txt")
	gets := countRequests(reqs, http.MethodGet, "")
	t.Logf("small file (2KiB): PUTs=%d GETs=%d total=%d", puts, gets, len(reqs))
	if puts != 1 || gets != 0 {
		t.Fatalf("small upload = %d PUTs, %d GETs; want 1 PUT, 0 GETs", puts, gets)
	}
}

// (c) A multi-MB file still fits the 100 MiB request budget after base64
// expansion, so it is also a single PUT: chunk size only starts to matter
// beyond ~75 MiB.
func TestUploadMultiMBFileSinglePutBaseline(t *testing.T) {
	srv := newFakeContents(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"type": "file"})
	})
	c := mustClient(t, testConfig(srv.URL))
	data := make([]byte, 3<<20) // 3 MiB
	for i := range data {
		data[i] = byte(i % 253)
	}
	if err := c.WriteStream(context.Background(), "content/multi.bin", bytes.NewReader(data), DefaultChunkSize); err != nil {
		t.Fatalf("WriteStream multi-MB: %v", err)
	}
	reqs := srv.requests()
	puts := countRequests(reqs, http.MethodPut, "/api/contents/content/multi.bin")
	gets := countRequests(reqs, http.MethodGet, "")
	t.Logf("multi-MB file (3MiB): PUTs=%d GETs=%d total=%d", puts, gets, len(reqs))
	if puts != 1 || gets != 0 {
		t.Fatalf("multi-MB upload = %d PUTs, %d GETs; want 1 PUT, 0 GETs", puts, gets)
	}
}

// Chunked-path request counts scale as ceil(size/chunkSize) PUTs plus one
// verification GET. Shown at test scale with a lowered budget: raising the
// chunk size reduces PUTs on this path, but only files too large for one
// request (~75 MiB at the real budget) ever take it.
func TestUploadChunkedRequestCountsBaseline(t *testing.T) {
	srv := newFakeContents(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"type": "file"})
	})
	c := smallBudgetClient(t, testConfig(srv.URL), "content/blob.bin", 18)
	data := []byte("0123456789abcdefghijklmnopqrstuvwxyz") // 36 bytes
	if err := c.Write(context.Background(), "content/blob.bin", data, 10); err != nil {
		t.Fatalf("Write chunked: %v", err)
	}
	reqs := srv.requests()
	puts := countRequests(reqs, http.MethodPut, "/api/contents/content/blob.bin")
	gets := countRequests(reqs, http.MethodGet, "")
	t.Logf("chunked (36 bytes @10): PUTs=%d GETs=%d total=%d", puts, gets, len(reqs))
	if puts != 4 {
		t.Fatalf("chunked PUTs = %d, want 4 (ceil(36/10))", puts)
	}
	if gets != 1 {
		t.Fatalf("chunked GETs = %d, want 1 verification GET", gets)
	}
}

// (b) A folder upload issues one Mkdir PUT per directory (the base via
// ensureRemoteDir plus each subdirectory from the walk) and one PUT per
// file. There are no duplicated directory PUTs on the happy path; the cost
// is that every PUT waits for the previous one (see latency baseline).
func TestUploadDirRequestCountsBaseline(t *testing.T) {
	srv := newTreeFake(t)
	c := mustClient(t, testConfig(srv.URL))
	root := t.TempDir()
	for i := 0; i < 4; i++ {
		writeLocal(t, filepath.Join(root, fmt.Sprintf("f%d.txt", i)), "x")
	}
	writeLocal(t, filepath.Join(root, "sub1", "a.txt"), "x")
	writeLocal(t, filepath.Join(root, "sub2", "b.txt"), "x")
	if err := os.MkdirAll(filepath.Join(root, "empty"), 0o700); err != nil {
		t.Fatal(err)
	}

	n, err := c.UploadDir(context.Background(), root, "content/proj")
	if err != nil {
		t.Fatalf("UploadDir: %v", err)
	}
	if n != 6 {
		t.Fatalf("uploaded = %d, want 6", n)
	}
	// treeFake records PUT paths (files and mkdirs share the PUT method);
	// directory PUTs land in the dirs snapshot, file PUTs in the files one.
	_, dirs, putPaths := srv.snapshot()
	puts := len(putPaths)
	mkdirs := 0
	for _, p := range putPaths {
		if dirs[p] {
			mkdirs++
		}
	}
	t.Logf("folder (6 files, 3 subdirs + base): PUTs=%d (mkdirs=%d files=%d) calls=%d",
		puts, mkdirs, puts-mkdirs, srv.callCount())
	// One PUT per file (6) plus one Mkdir PUT per directory: base, sub1,
	// sub2, empty (4). Total 10 PUTs, and every call is one of those PUTs.
	if srv.callCount() != puts {
		t.Fatalf("calls = %d, PUTs = %d; want every call to be a PUT (no GETs on this path)", srv.callCount(), puts)
	}
	if puts != 10 || mkdirs != 4 {
		t.Fatalf("folder PUTs = %d (mkdirs %d), want 10 PUTs (4 mkdirs + 6 files)", puts, mkdirs)
	}
}

// slowUploadServer adds fixed per-request latency so wall-time scaling with
// request count is observable: sequential UploadDir must take roughly
// (requests x latency), which is the user-visible slowness through the
// runtime-proxy tunnel.
type slowUploadServer struct {
	*fakeContents
	delay    time.Duration
	inFlight atomic.Int32
	maxSeen  atomic.Int32
}

func newSlowUploadServer(t *testing.T, delay time.Duration) *slowUploadServer {
	t.Helper()
	s := &slowUploadServer{delay: delay}
	s.fakeContents = newFakeContents(t, func(w http.ResponseWriter, r *http.Request) {
		// Track real overlap so tests can prove concurrency directly
		// instead of relying on wall-clock ratios (runner-dependent).
		cur := s.inFlight.Add(1)
		for {
			old := s.maxSeen.Load()
			if cur <= old || s.maxSeen.CompareAndSwap(old, cur) {
				break
			}
		}
		time.Sleep(s.delay)
		s.inFlight.Add(-1)
		if r.Method == http.MethodPut {
			writeJSON(w, http.StatusCreated, map[string]any{"type": "file"})
			return
		}
		writeJSON(w, http.StatusNotFound, map[string]any{"message": "not found"})
	})
	return s
}

func writePerfTree(t *testing.T, filesPerDir int) string {
	t.Helper()
	root := t.TempDir()
	for d := 0; d < 3; d++ {
		for i := 0; i < filesPerDir; i++ {
			writeLocal(t, filepath.Join(root, fmt.Sprintf("d%d/f%d.txt", d, i)), "payload")
		}
	}
	return root
}

// With bounded concurrency (jobs=4) the same tree uploads in roughly
// (dirs + ceil(files/jobs)) request latencies instead of one per request,
// with identical request counts and contents.
func TestUploadDirJobsParallelSpeedsUp(t *testing.T) {
	srv := newSlowUploadServer(t, 60*time.Millisecond)
	c := mustClient(t, testConfig(srv.URL))
	root := writePerfTree(t, 3)

	start := time.Now()
	n, err := c.UploadDirJobs(context.Background(), root, "content/perf", 4)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("UploadDirJobs: %v", err)
	}
	if n != 9 {
		t.Fatalf("uploaded = %d, want 9", n)
	}
	reqs := srv.requests()
	t.Logf("parallel jobs=4: %d requests in %v", len(reqs), elapsed)
	if len(reqs) != 13 {
		t.Fatalf("requests = %d, want 13 (same as sequential)", len(reqs))
	}
	// Deterministic concurrency proof (not a wall-clock ratio, which is
	// runner-dependent — Apple Silicon CI showed only ~1.3x despite real
	// parallelism): the server must observe overlapping in-flight file
	// PUTs under jobs=4. The sequential baseline below records maxSeen=1
	// for contrast on the same server.
	if got := srv.maxSeen.Load(); got < 3 {
		t.Fatalf("parallel upload never overlapped: max in-flight = %d, want >= 3 (elapsed %v)", got, elapsed)
	}
	srv.maxSeen.Store(0)
	seqStart := time.Now()
	if _, err := c.UploadDir(context.Background(), root, "content/perf-seq"); err != nil {
		t.Fatalf("sequential UploadDir: %v", err)
	}
	seqElapsed := time.Since(seqStart)
	t.Logf("sequential jobs=1: %v (parallel %v); sequential max in-flight = %d", seqElapsed, elapsed, srv.maxSeen.Load())
	if got := srv.maxSeen.Load(); got != 1 {
		t.Fatalf("sequential upload overlapped (max in-flight %d); want exactly 1", got)
	}
}

// Parallel error semantics mirror sequential ones: the first failure stops
// new work from starting and is the error returned; in-flight uploads may
// finish or be cancelled, but queued files must not all be attempted.
func TestUploadDirJobsErrorStopsNewWork(t *testing.T) {
	var filePuts atomic.Int32
	srv := newFakeContents(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			writeJSON(w, http.StatusNotFound, map[string]any{"message": "not found"})
			return
		}
		var body struct {
			Type string `json:"type"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Type == "directory" {
			writeJSON(w, http.StatusCreated, map[string]any{"type": "directory"})
			return
		}
		filePuts.Add(1)
		if strings.Contains(r.URL.Path, "bad") {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"message": "boom"})
			return
		}
		// Hold good PUTs briefly so the bad file's error deterministically
		// propagates (recordErr cancels the job context) before any worker
		// can start a queued file beyond the in-flight batch. Without this
		// gate the assertion below races goroutine scheduling: on a fast
		// loopback server the other workers can drain all 12 tiny files
		// before the failing worker is scheduled to report its error
		// (observed flake on macos-latest CI, 2026-12-09). With the gate,
		// attempted is bounded by bad + in-flight jobs (1 + 3).
		time.Sleep(50 * time.Millisecond)
		writeJSON(w, http.StatusOK, map[string]any{"type": "file"})
	})
	c := mustClient(t, testConfig(srv.URL))
	root := t.TempDir()
	writeLocal(t, filepath.Join(root, "bad.txt"), "bad")
	for i := 0; i < 11; i++ {
		writeLocal(t, filepath.Join(root, fmt.Sprintf("good%02d.txt", i)), "ok")
	}

	_, err := c.UploadDirJobs(context.Background(), root, "content/errproj", 4)
	if err == nil {
		t.Fatal("want error from failing bad.txt upload")
	}
	attempted := filePuts.Load()
	t.Logf("file PUTs attempted before stop: %d of 12 (err=%v)", attempted, err)
	if attempted >= 12 {
		t.Fatalf("all 12 files attempted despite early failure; new work was not stopped")
	}
}

// Baseline: with 60ms of artificial per-request latency a 9-file/3-dir tree
// (1 base + 3 subdir Mkdirs + 9 file PUTs = 13 requests) takes at least
// ~13 x 60ms sequentially. This documents the pre-parallel behaviour; the
// parallel variant test asserts the bounded-concurrency improvement.
func TestUploadDirSequentialLatencyBaseline(t *testing.T) {
	srv := newSlowUploadServer(t, 60*time.Millisecond)
	c := mustClient(t, testConfig(srv.URL))
	root := writePerfTree(t, 3)

	start := time.Now()
	n, err := c.UploadDir(context.Background(), root, "content/perf")
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("UploadDir: %v", err)
	}
	if n != 9 {
		t.Fatalf("uploaded = %d, want 9", n)
	}
	reqs := srv.requests()
	t.Logf("sequential: %d requests in %v", len(reqs), elapsed)
	if len(reqs) != 13 {
		t.Fatalf("requests = %d, want 13 (1 base + 3 subdir mkdirs + 9 files)", len(reqs))
	}
	if elapsed < 600*time.Millisecond {
		t.Fatalf("sequential upload took %v; want >= 600ms at 60ms/request x 13 (latency-bound baseline)", elapsed)
	}
}
