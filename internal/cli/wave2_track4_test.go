package cli

// Wave-2 P2 / Track-4 (AUDIT-05 §3 items 1–2): sync .golabignore + nested
// remote walk + "." local + checkpointed manifest, help <parent> <sub>,
// global --output json pass-through, logs -f bounded kernel tail and
// cancellation, deterministic ordering (status/attach/ResolveSession/reap),
// download-to-directory, wait probe deadlines, fetch timeout semantics.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/20Youssef10/golab/internal/app"
	"github.com/20Youssef10/golab/internal/colabapi"
	"github.com/20Youssef10/golab/internal/contents"
	"github.com/20Youssef10/golab/internal/detach"
	"github.com/20Youssef10/golab/internal/state"
	"github.com/20Youssef10/golab/internal/testutil/fakekernel"
	"github.com/20Youssef10/golab/internal/vmstat"
)

// --- AUDIT P2.1 / Track 4.1: sync -------------------------------------------

func TestWave2GolabIgnoreMatching(t *testing.T) {
	ign := parseGolabIgnore([]byte(initGolabIgnore))
	cases := []struct {
		rel   string
		isDir bool
		want  bool
	}{
		{".git/config", false, true},
		{"sub/.git/config", false, true},
		{"a/b.pyc", false, true},
		{"__pycache__/x.py", false, true},
		{"sub/__pycache__/x.py", false, true},
		{"x_output.ipynb", false, true},
		{"sub/x_output.ipynb", false, true},
		{".venv/lib/python.py", false, true},
		{"sub/venv/lib.py", false, true},
		{"node_modules/pkg/index.js", false, true},
		{"dist/out.bin", false, true},
		{"a.txt", false, false},
		{"keep/nested.txt", false, false},
		{"mydist/out.bin", false, false},
		{"src/distutils.py", false, false},
		{".ipynb_checkpoints/nb.ipynb", false, true},
		{"nb.ipynb", false, false},
	}
	for _, tc := range cases {
		if got := ign.ignored(tc.rel, tc.isDir); got != tc.want {
			t.Errorf("ignored(%q, isDir=%v) = %v, want %v", tc.rel, tc.isDir, got, tc.want)
		}
	}

	neg := parseGolabIgnore([]byte("# comment\n\n*.log\n!keep.log\n/rootonly.txt\nbuild/**\n"))
	negCases := []struct {
		rel  string
		want bool
	}{
		{"x.log", true},
		{"keep.log", false},
		{"sub/keep.log", false},
		{"rootonly.txt", true},
		{"sub/rootonly.txt", false},
		{"build/a/b.txt", true},
		{"buildfile.txt", false},
	}
	for _, tc := range negCases {
		if got := neg.ignored(tc.rel, false); got != tc.want {
			t.Errorf("negation ignored(%q) = %v, want %v", tc.rel, got, tc.want)
		}
	}
}

func TestWave2SyncHonoursGolabignoreBothSides(t *testing.T) {
	h, fc, local := setupSyncSession(t)
	if err := os.WriteFile(filepath.Join(local, ".golabignore"), []byte(initGolabIgnore), 0o600); err != nil {
		t.Fatal(err)
	}
	writeLocal(t, local, "a.txt", "alpha\n")
	writeLocal(t, local, "keep/nested.txt", "nested\n")
	writeLocal(t, local, "junk.pyc", "pyc\n")
	writeLocal(t, local, "sub/b.pyc", "pyc2\n")
	writeLocal(t, local, "x_output.ipynb", "{}\n")
	writeLocal(t, local, ".venv/lib.py", "venv\n")
	writeLocal(t, local, "node_modules/pkg/index.js", "js\n")
	// A remote-only file that the ignore rules also exclude from downloads.
	fc.addFile("remote/skip_output.ipynb", "remote\n")
	fc.dirs["remote"] = []string{"skip_output.ipynb"}

	if code := runNewCommand(t, h, "sync", "--apply", "-s", "s1", local, "remote"); code != 0 {
		t.Fatalf("sync exit = %d; stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
	}
	if got := fc.file("remote/a.txt"); got != "alpha\n" {
		t.Errorf("remote a.txt = %q", got)
	}
	if got := fc.file("remote/keep/nested.txt"); got != "nested\n" {
		t.Errorf("remote keep/nested.txt = %q", got)
	}
	for _, ignored := range []string{
		"remote/junk.pyc", "remote/sub/b.pyc", "remote/x_output.ipynb",
		"remote/.venv/lib.py", "remote/node_modules/pkg/index.js",
	} {
		if fc.hasFile(ignored) {
			t.Errorf("ignored local file was uploaded: %s", ignored)
		}
	}
	if _, err := os.Stat(filepath.Join(local, "skip_output.ipynb")); !os.IsNotExist(err) {
		t.Errorf("ignored remote file was downloaded (stat err %v)", err)
	}
	if !fc.hasFile("remote/skip_output.ipynb") {
		t.Error("ignored remote file was deleted")
	}
}

func TestWave2SyncCollectsNestedRemoteSubdirectories(t *testing.T) {
	h, fc, local := setupSyncSession(t)
	fc.addFile("remote/top.txt", "top\n")
	fc.addFile("remote/sub/deep.txt", "deep\n")
	fc.dirs["remote"] = []string{"top.txt", "sub/"}
	fc.dirs["remote/sub"] = []string{"deep.txt"}

	if code := runNewCommand(t, h, "sync", "--apply", "-s", "s1", local, "remote"); code != 0 {
		t.Fatalf("sync exit = %d; stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
	}
	for rel, want := range map[string]string{"top.txt": "top\n", "sub/deep.txt": "deep\n"} {
		b, err := os.ReadFile(filepath.Join(local, filepath.FromSlash(rel)))
		if err != nil || string(b) != want {
			t.Errorf("local %s = %q, err=%v", rel, b, err)
		}
	}

	// Second run must see the nested file as in-sync, not as a new upload.
	h.stdout.Reset()
	h.stderr.Reset()
	if code := runNewCommand(t, h, "sync", "--apply", "-s", "s1", local, "remote"); code != 0 {
		t.Fatalf("second sync exit = %d; stderr=%s", code, h.stderr.String())
	}
	if !strings.Contains(h.stdout.String(), "skip sub/deep.txt") {
		t.Fatalf("second sync did not treat nested file as in sync:\n%s", h.stdout.String())
	}
}

// stubSyncClient fails the Nth WriteStream so checkpoint-on-partial-failure
// can be observed at the manifest level.
type stubSyncClient struct {
	contents.Client
	writes  []string
	failOn  int // 1-based WriteStream call that fails; 0 = never
	content map[string]string
}

func (s *stubSyncClient) List(context.Context, string) (*contents.Model, error) {
	return &contents.Model{Type: "directory"}, nil
}

func (s *stubSyncClient) WriteStream(_ context.Context, remote string, src io.Reader, _ int) error {
	b, err := io.ReadAll(src)
	if err != nil {
		return err
	}
	s.writes = append(s.writes, remote)
	if s.failOn > 0 && len(s.writes) == s.failOn {
		return errors.New("injected write failure")
	}
	s.content[remote] = string(b)
	return nil
}

func (s *stubSyncClient) ReadStream(context.Context, string, io.Writer) (*contents.Model, error) {
	return &contents.Model{Type: "file"}, nil
}

func (s *stubSyncClient) Delete(context.Context, string) error { return nil }

func TestWave2SyncPartialFailureCheckpointsManifest(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	local := t.TempDir()
	writeLocal(t, local, "a.txt", "alpha\n")
	writeLocal(t, local, "b.txt", "beta\n")
	stub := &stubSyncClient{failOn: 2, content: map[string]string{}}
	var out bytes.Buffer
	d := &app.Deps{Stdout: &out}

	err := runSync(context.Background(), d, stub, "s1", local, "remote",
		syncOptions{direction: "both"})
	if err == nil {
		t.Fatal("runSync succeeded despite the injected second-write failure")
	}
	if got := stub.content["remote/a.txt"]; got != "alpha\n" {
		t.Fatalf("first action was not applied: remote/a.txt = %q", got)
	}
	manifestPath, err := syncManifestPath("s1", "remote")
	if err != nil {
		t.Fatal(err)
	}
	m, err := loadSyncManifest(context.Background(), manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Files["a.txt"]; !ok {
		t.Fatalf("manifest lacks checkpointed a.txt after partial failure: %v", m.Files)
	}
	if _, ok := m.Files["b.txt"]; ok {
		t.Fatalf("manifest wrongly records failed b.txt: %v", m.Files)
	}
}

func TestWave2SyncDotAsLocal(t *testing.T) {
	h, fc, local := setupSyncSession(t)
	writeLocal(t, local, "a.txt", "alpha\n")
	t.Chdir(local)
	if code := runNewCommand(t, h, "sync", "--apply", "-s", "s1", ".", "remote"); code != 0 {
		t.Fatalf("sync . exit = %d; stderr=%s", code, h.stderr.String())
	}
	if got := fc.file("remote/a.txt"); got != "alpha\n" {
		t.Fatalf("remote a.txt = %q", got)
	}
}

// --- help <parent> <subcommand> ----------------------------------------------

func TestWave2HelpParentSubcommand(t *testing.T) {
	h := newHarness(t)
	if code := h.run(t, "", "help", "account", "list"); code != 0 {
		t.Fatalf("help account list exit = %d; stderr=%q", code, h.stderr.String())
	}
	if !strings.Contains(h.stdout.String(), "list") {
		t.Fatalf("help account list output lacks the subcommand:\n%s", h.stdout.String())
	}
	if code := h.run(t, "", "help", "sync"); code != 0 {
		t.Fatalf("help sync exit = %d; stderr=%q", code, h.stderr.String())
	}
	if !strings.Contains(h.stdout.String(), "Sync a local directory") {
		t.Fatalf("help sync lacks Long text:\n%s", h.stdout.String())
	}
	if code := h.run(t, "", "help", "account", "bogus"); code != 2 {
		t.Fatalf("help account bogus exit = %d, want 2; stderr=%q", code, h.stderr.String())
	}
}

// --- global --output json pass-through ---------------------------------------

func TestWave2GlobalJSONPassesThroughSubcommandJSON(t *testing.T) {
	h := newHarness(t)
	code := h.run(t, "", "--output", "json", "budget", "--json", "--max-balance", "10", "--max-hourly", "10")
	if code != 0 {
		t.Fatalf("exit = %d; stderr=%s stdout=%s", code, h.stderr.String(), h.stdout.String())
	}
	raw := h.stdout.String()
	if strings.Contains(raw, `"events"`) || strings.Contains(raw, "golab/1") {
		t.Fatalf("subcommand JSON was wrapped in agentout events: %s", raw)
	}
	var decision map[string]any
	if err := json.Unmarshal([]byte(raw), &decision); err != nil {
		t.Fatalf("stdout is not one JSON document: %v (%s)", err, raw)
	}
	if _, ok := decision["allowed"]; !ok {
		t.Fatalf("decision JSON lacks 'allowed': %s", raw)
	}
}

func TestWave2GlobalJSONStillWrapsTextCommands(t *testing.T) {
	h := newHarness(t)
	code := h.run(t, "", "--output", "json", "budget", "--max-balance", "10", "--max-hourly", "10")
	if code != 0 {
		t.Fatalf("exit = %d; stderr=%s stdout=%s", code, h.stderr.String(), h.stdout.String())
	}
	var doc struct {
		Schema string `json:"schema"`
		Events []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"events"`
	}
	if err := json.Unmarshal(h.stdout.Bytes(), &doc); err != nil {
		t.Fatalf("stdout is not a golab/1 document: %v (%s)", err, h.stdout.String())
	}
	if doc.Schema != "golab/1" || len(doc.Events) == 0 || !strings.Contains(doc.Events[0].Text, "[budget]") {
		t.Fatalf("unexpected structured document: %+v", doc)
	}
}

// --- logs -f bounded kernel tail ---------------------------------------------

func logsTailScript(t *testing.T, h *testHarness, results ...vmstat.TailResult) {
	t.Helper()
	h.kernel.Script(statusIdle(), replyOK()) // /content prelude from newVMRunner
	for _, r := range results {
		h.kernel.Script(vmEnvelopeStream(r), statusIdle(), replyOK())
	}
}

func TestWave2LogsFollowChecksExitBeforeSleeping(t *testing.T) {
	h := newHarness(t)
	fc := newFakeContents(t)
	h.putSession(t, "s1")
	h.attachContents(t, fc)
	writeManifest(t, h, detach.Record{ID: "run-exitfirst", Session: "s1", Script: "job.py", StartedAt: time.Now().UTC(), TTL: "1h"})
	base := "content/.golab/runs/run-exitfirst"
	body := "done\n"
	fc.addFile(base+"/log", body)
	fc.addFile(base+"/exit", "0")
	logsTailScript(t, h, vmstat.TailResult{Offset: int64(len(body)), Chunk: "", Exists: true})

	start := time.Now()
	code := h.run(t, "", "logs", "run-exitfirst", "-f", "--interval", "3s", "--max", "30")
	if code != 0 {
		t.Fatalf("logs -f exit = %d; stderr=%s", code, h.stderr.String())
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("logs -f slept a full interval before checking exit (%s)", elapsed)
	}
	if got := strings.Count(h.stdout.String(), "done"); got != 1 {
		t.Fatalf("log printed %d times, want 1: %q", got, h.stdout.String())
	}
}

func TestWave2LogsFollowUsesBoundedKernelTail(t *testing.T) {
	h := newHarness(t)
	fc := newFakeContents(t)
	h.putSession(t, "s1")
	h.attachContents(t, fc)
	writeManifest(t, h, detach.Record{ID: "run-tail", Session: "s1", Script: "job.py", StartedAt: time.Now().UTC(), TTL: "1h"})
	base := "content/.golab/runs/run-tail"
	fc.addFile(base+"/log", "hello\n") // no exit file yet
	logsTailScript(t, h,
		vmstat.TailResult{Offset: 12, Chunk: "world\n", Exists: true},
		vmstat.TailResult{Offset: 12, Chunk: "", Exists: true},
	)

	code := h.run(t, "", "logs", "run-tail", "-f", "--interval", "1ms", "--max", "2")
	if code != 0 {
		t.Fatalf("logs -f exit = %d; stderr=%s", code, h.stderr.String())
	}
	if got := h.stdout.String(); got != "hello\nworld\n" {
		t.Fatalf("follow output = %q, want incremental %q", got, "hello\nworld\n")
	}
	execs := h.kernel.Executions()
	if len(execs) != 3 { // prelude + 2 bounded polls; no full re-download via contents
		t.Fatalf("kernel executions = %d, want prelude + 2 polls", len(execs))
	}
	poll := execs[1].Code
	if !strings.Contains(poll, "f.seek(start)") {
		t.Fatalf("follow poll is not a bounded byte-range read:\n%s", poll)
	}
	if !strings.Contains(poll, `\"offset\":6`) {
		t.Fatalf("follow poll did not start at the printed offset:\n%s", poll)
	}
}

func TestWave2LogsFollowCancelExitsZero(t *testing.T) {
	h := newHarness(t)
	fc := newFakeContents(t)
	h.putSession(t, "s1")
	h.attachContents(t, fc)
	writeManifest(t, h, detach.Record{ID: "run-cancel", Session: "s1", Script: "job.py", StartedAt: time.Now().UTC(), TTL: "1h"})
	base := "content/.golab/runs/run-cancel"
	fc.addFile(base+"/log", "start\n") // no exit file; --until-exit bounds only by cancel
	results := make([]vmstat.TailResult, 0, 200)
	for i := range 200 {
		results = append(results, vmstat.TailResult{Offset: int64(6 + (i + 1)), Chunk: "x\n", Exists: true})
	}
	logsTailScript(t, h, results...)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(500*time.Millisecond, cancel)
	code := h.runCtx(ctx, "", "logs", "run-cancel", "-f", "--until-exit", "--interval", "10ms")
	if code != 0 {
		t.Fatalf("logs -f on user cancel exit = %d, want 0 (like tail -f); stderr=%s", code, h.stderr.String())
	}
}

// --- deterministic ordering ----------------------------------------------------

func TestWave2StatusOrderDeterministic(t *testing.T) {
	h := newHarness(t)
	for _, name := range []string{"zeta", "alpha", "mid"} {
		h.assignAndStore(t, name, colabapi.AssignRequest{NotebookHash: randomNBH(t)})
	}
	if code := h.run(t, "", "status"); code != 0 {
		t.Fatalf("status exit = %d; stderr=%s", code, h.stderr.String())
	}
	out := h.stdout.String()
	ia, im, iz := strings.Index(out, "alpha"), strings.Index(out, "mid"), strings.Index(out, "zeta")
	if ia < 0 || im < 0 || iz < 0 || !(ia < im && im < iz) {
		t.Fatalf("status order alpha=%d mid=%d zeta=%d:\n%s", ia, im, iz, out)
	}
}

func TestWave2AttachRefreshOrderDeterministic(t *testing.T) {
	h := newHarness(t)
	for _, name := range []string{"zeta", "alpha", "mid"} {
		if err := h.deps.Store.Put(state.Session{Name: name, Endpoint: "ep-" + name, URL: "https://x"}); err != nil {
			t.Fatal(err)
		}
	}
	if code := h.run(t, "", "attach", "--refresh"); code != 0 {
		t.Fatalf("attach --refresh exit = %d; stderr=%s", code, h.stderr.String())
	}
	errOut := h.stderr.String()
	ia := strings.Index(errOut, "Session 'alpha'")
	im := strings.Index(errOut, "Session 'mid'")
	iz := strings.Index(errOut, "Session 'zeta'")
	if ia < 0 || im < 0 || iz < 0 || !(ia < im && im < iz) {
		t.Fatalf("attach --refresh missing-order alpha=%d mid=%d zeta=%d:\n%s", ia, im, iz, errOut)
	}
}

func TestWave2ResolveSessionAmbiguityListSorted(t *testing.T) {
	t.Setenv("GOLAB_SESSION", "")
	h := newHarness(t)
	for _, name := range []string{"zeta", "alpha", "mid"} {
		h.assignAndStore(t, name, colabapi.AssignRequest{NotebookHash: randomNBH(t)})
	}
	_, err := h.deps.ResolveSession(context.Background(), "")
	if err == nil {
		t.Fatal("ResolveSession with three sessions succeeded")
	}
	if !strings.Contains(err.Error(), "[alpha mid zeta]") {
		t.Fatalf("ambiguity list not sorted: %v", err)
	}
}

func TestWave2ReapLocalPruneFailureReportedAndExitCode(t *testing.T) {
	h, _, _ := reapFixture(t)
	// Force PruneSession to fail after the store delete: the per-session
	// history path exists as a directory, so its append must fail.
	if err := os.Mkdir(filepath.Join(h.deps.HistoryDir, "stale.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	code := h.run(t, "", "reap", "--older-than", "0", "--yes", "--json")
	if code != 1 {
		t.Fatalf("reap with failing local prune exit = %d, want 1; stderr=%s stdout=%s",
			code, h.stderr.String(), h.stdout.String())
	}
	var report struct {
		Failed []struct {
			Endpoint    string `json:"endpoint"`
			RuntimeName string `json:"runtime_name"`
		} `json:"failed"`
		Pruned []string `json:"pruned"`
	}
	if err := json.Unmarshal(h.stdout.Bytes(), &report); err != nil {
		t.Fatalf("reap JSON: %v (%s)", err, h.stdout.String())
	}
	if len(report.Failed) != 1 {
		t.Fatalf("report.Failed = %+v, want exactly the local prune failure", report.Failed)
	}
	failed := report.Failed[0]
	if failed.Endpoint != "stale" && failed.RuntimeName != "stale" {
		t.Fatalf("report.Failed does not name the local record: %+v", failed)
	}
	for _, p := range report.Pruned {
		if p == "stale" {
			t.Fatalf("failed prune still reported as pruned: %v", report.Pruned)
		}
	}
	if !strings.Contains(h.stderr.String(), "Failed to prune") {
		t.Fatalf("stderr lacks the prune failure: %s", h.stderr.String())
	}
}

// --- download destination -------------------------------------------------------

func TestWave2DownloadToExistingDirectory(t *testing.T) {
	h := newHarness(t)
	h.putSession(t, "s1")
	fc := newFakeContents(t)
	h.attachContents(t, fc)
	fc.addFile("remote.txt", "remote bytes")

	dir := t.TempDir()
	if code := h.run(t, "", "download", "-s", "s1", "remote.txt", dir); code != 0 {
		t.Fatalf("download to dir exit = %d; stderr=%s", code, h.stderr.String())
	}
	b, err := os.ReadFile(filepath.Join(dir, "remote.txt"))
	if err != nil || string(b) != "remote bytes" {
		t.Fatalf("downloaded = %q, err=%v", b, err)
	}

	dir2 := t.TempDir()
	if code := h.run(t, "", "download", "-s", "s1", "remote.txt", dir2+"/"); code != 0 {
		t.Fatalf("download to trailing-separator dir exit = %d; stderr=%s", code, h.stderr.String())
	}
	b, err = os.ReadFile(filepath.Join(dir2, "remote.txt"))
	if err != nil || string(b) != "remote bytes" {
		t.Fatalf("downloaded (trailing sep) = %q, err=%v", b, err)
	}
}

// --- wait deadlines --------------------------------------------------------------

func TestWave2WaitProbeGetsDeadlineContext(t *testing.T) {
	h := newHarness(t)
	h.putSession(t, "s1")
	s := waitSession(t, h, "s1")
	orig := waitProbeFn
	defer func() { waitProbeFn = orig }()
	var deadline time.Time
	var hasDeadline bool
	waitProbeFn = func(ctx context.Context, _ *app.Deps, _ *state.Session, _ string) (bool, error) {
		deadline, hasDeadline = ctx.Deadline()
		return true, nil
	}
	start := time.Now()
	if err := waitFor(context.Background(), h.deps, s, "idle", 2*time.Second, time.Millisecond); err != nil {
		t.Fatalf("waitFor = %v", err)
	}
	if !hasDeadline {
		t.Fatal("probe received the parent context without a deadline")
	}
	if rem := deadline.Sub(start); rem < 1500*time.Millisecond || rem > 2500*time.Millisecond {
		t.Fatalf("probe deadline is %s out, want ~2s (--timeout)", rem)
	}
}

func TestWave2WaitIdleTimeoutHonoursBudget(t *testing.T) {
	// No deadline on the context: the historical 5s per-probe cap.
	if got := waitIdleTimeout(context.Background()); got != 5*time.Second {
		t.Fatalf("no-deadline idle timeout = %s, want 5s", got)
	}
	// A 2s overall budget bounds the idle probe to the remaining time,
	// not a hardcoded 5s that would overrun --timeout.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	got := waitIdleTimeout(ctx)
	if got <= 0 || got > 2*time.Second {
		t.Fatalf("idle timeout under 2s budget = %s, want (0, 2s]", got)
	}
}

// --- fetch timeout -----------------------------------------------------------------

func TestWave2FetchTimeoutSeconds(t *testing.T) {
	cases := []struct {
		in   float64
		want int
	}{
		{0, fetchNoLimitSeconds},
		{0.4, 1},
		{0.5, 1},
		{1.2, 2},
		{600, 600},
	}
	for _, tc := range cases {
		if got := fetchTimeoutSeconds(tc.in); got != tc.want {
			t.Errorf("fetchTimeoutSeconds(%v) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestWave2FetchZeroTimeoutMeansNoLimit(t *testing.T) {
	h := newHarness(t)
	h.putSession(t, "s1")
	h.kernel.Script(statusIdle(), replyOK())
	h.kernel.Script(vmEnvelopeStream(vmstat.FetchResult{OK: true, Dest: "/content/x.bin"}), statusIdle(), replyOK())
	code := h.run(t, "", "fetch", "-s", "s1", "https://example.com/x.bin", "/content/x.bin", "--timeout", "0")
	if code != 0 {
		t.Fatalf("fetch --timeout 0 exit = %d, want 0 (no limit); stderr=%s", code, h.stderr.String())
	}
	snippet := h.kernel.Executions()[1].Code
	if !strings.Contains(snippet, `\"timeout\":2147483647`) {
		t.Fatalf("no-limit fetch did not pass an effectively unbounded timeout:\n%s", snippet)
	}
	_ = fakekernel.Status
}
