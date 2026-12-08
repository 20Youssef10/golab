package vmstat

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

// Ports the Tier-2 "see inside the VM" contract: all user-controlled input
// travels to the kernel as JSON-decoded DATA (the install trick), never as
// spliced source. Every generated snippet must carry the JSON envelope markers
// so the CLI can extract structured output even when IPython emits warnings.

func TestBuildPSCodeCollectsAllSectionsInOneSnippet(t *testing.T) {
	code := BuildPSCode()
	for _, want := range []string{
		JSONBegin, JSONEnd,
		`"ps"`, "pid,pcpu,pmem,etime,cmd", "--sort=-pcpu",
		`"nvidia-smi"`, "--query-gpu=", "--format=csv,noheader",
		`"free", "-m"`, `"df", "-h", "/content"`,
		"subprocess.run", "timeout=",
	} {
		if !strings.Contains(code, want) {
			t.Fatalf("ps snippet missing %q:\n%s", want, code)
		}
	}
	// CPU/TPU must degrade gracefully: nvidia-smi failures are captured, not
	// fatal to the whole collection.
	if !strings.Contains(code, `"available": False`) {
		t.Fatalf("ps snippet has no CPU/TPU fallback:\n%s", code)
	}
}

func TestBuildTailCodeUsesByteOffsetAndBoundsOutput(t *testing.T) {
	code := BuildTailCode("/content/app.log", 10, 4096, false)
	for _, want := range []string{
		JSONBegin, "json.loads", "4096", "1048576",
		"open(path, \"rb\")", "f.seek(start)", "size - start",
	} {
		if !strings.Contains(code, want) {
			t.Fatalf("tail snippet missing %q:\n%s", want, code)
		}
	}
	// The offset is data, never spliced as source: only inside the JSON payload.
	if !strings.Contains(code, "json.loads(") {
		t.Fatalf("tail offset was not passed as JSON data:\n%s", code)
	}
	initial := BuildTailCode("/content/app.log", 10, 0, true)
	for _, want := range []string{"initial", "true", "lines[-n:]", "splitlines()"} {
		if !strings.Contains(initial, want) {
			t.Fatalf("initial tail snippet missing %q:\n%s", want, initial)
		}
	}
}

func TestBuildGrepCodeDecodesPatternAsDataAndShellQuotes(t *testing.T) {
	spec := GrepSpec{Pattern: "x'; import os; os.system('touch /tmp/pwn'); y='", Path: "/content", IgnoreCase: true, Glob: "*.py", MaxMatches: 7}
	code := BuildGrepCode(spec)
	for _, want := range []string{
		JSONBegin, "json.loads", "shlex.quote", `"grep"`, `"--"`, "head -n ", "shell=True",
	} {
		if !strings.Contains(code, want) {
			t.Fatalf("grep snippet missing %q:\n%s", want, code)
		}
	}
	// The dangerous pattern may only appear inside the JSON string literal,
	// never as a bare Python statement.
	if strings.Contains(code, "\nos.system(") || strings.Contains(code, "\nimport os;") {
		t.Fatalf("user input was spliced as code:\n%s", code)
	}
	if !strings.Contains(code, `p["ignore_case"]`) || !strings.Contains(code, `p["max_matches"]`) ||
		!strings.Contains(code, `\"max_matches\":7`) {
		t.Fatalf("grep flags not encoded as data:\n%s", code)
	}
}

func TestBuildDuAndFindAreBounded(t *testing.T) {
	du := BuildDuCode("/content", 25)
	for _, want := range []string{JSONBegin, "json.loads", `"du", "-sh"`, "[:mx]", "os.listdir"} {
		if !strings.Contains(du, want) {
			t.Fatalf("du snippet missing %q:\n%s", want, du)
		}
	}
	find := BuildFindCode("/content", "*.log", 50)
	for _, want := range []string{JSONBegin, "json.loads", `"find"`, `"-maxdepth"`, "head -n ", "shlex.quote"} {
		if !strings.Contains(find, want) {
			t.Fatalf("find snippet missing %q:\n%s", want, find)
		}
	}
}

func TestBuildFetchCodeHasWgetCurlFallbackAndSHA(t *testing.T) {
	code := BuildFetchCode("https://example.com/data.bin", "/content/data.bin", strings.Repeat("a", 64), 600)
	for _, want := range []string{
		JSONBegin, "json.loads", `"wget", "--https-only", "-c"`, `"curl"`, `"--proto", "=https"`, "hashlib.sha256", "timeout=",
	} {
		if !strings.Contains(code, want) {
			t.Fatalf("fetch snippet missing %q:\n%s", want, code)
		}
	}
}

func TestValidateFetchURLRejectsNonHTTP(t *testing.T) {
	// SEC-04: fetch runs wget/curl on the VM, so plain http is rejected by
	// default. No caller exposes an explicit http opt-in flag, so there is
	// no opt-in path to exercise here.
	for _, bad := range []string{"", "ftp://example.com/x", "file:///etc/passwd", "http://", "://broken", "https://", "http://127.0.0.1:8080/a?b=c", "http://example.com/x"} {
		if err := ValidateFetchURL(bad); err == nil {
			t.Fatalf("ValidateFetchURL(%q) unexpectedly accepted", bad)
		}
	}
	for _, good := range []string{"https://example.com/x"} {
		if err := ValidateFetchURL(good); err != nil {
			t.Fatalf("ValidateFetchURL(%q) rejected: %v", good, err)
		}
	}
}

func TestValidateSHA256(t *testing.T) {
	if err := ValidateSHA256(""); err != nil {
		t.Fatalf("empty sha should be allowed: %v", err)
	}
	if err := ValidateSHA256(strings.Repeat("a", 64)); err != nil {
		t.Fatalf("valid sha rejected: %v", err)
	}
	if err := ValidateSHA256(strings.Repeat("a", 63)); err == nil {
		t.Fatal("short sha accepted")
	}
	if err := ValidateSHA256(strings.Repeat("z", 64)); err == nil {
		t.Fatal("non-hex sha accepted")
	}
}

func envelope(obj any) string {
	b, _ := json.Marshal(obj)
	return JSONBegin + "\n" + string(b) + "\n" + JSONEnd
}

func TestParseSnapshotRoundTrip(t *testing.T) {
	out := envelope(Snapshot{
		Processes: []Process{{PID: "1", PCPU: "0.3", PMEM: "1.2", ETime: "01:02", Cmd: "python"}},
		GPU:       GPUInfo{Available: true, Text: "0, Tesla, 5%, 100MiB"},
		Memory:    "Mem: 1000 200", Disk: "Filesystem /content",
	})
	snap, err := ParseSnapshot(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Processes) != 1 || snap.Processes[0].Cmd != "python" || !snap.GPU.Available || snap.Memory == "" || snap.Disk == "" {
		t.Fatalf("bad snapshot: %+v", snap)
	}
}

func TestParseSnapshotWithWarningsAroundEnvelope(t *testing.T) {
	out := "/usr/bin/python: warning\n" + envelope(Snapshot{GPU: GPUInfo{Available: false, Reason: "not found"}})
	snap, err := ParseSnapshot(out)
	if err != nil {
		t.Fatal(err)
	}
	if snap.GPU.Available || snap.GPU.Reason != "not found" {
		t.Fatalf("bad gpu fallback: %+v", snap.GPU)
	}
}

func TestParseCommandsRejectMissingEnvelope(t *testing.T) {
	for _, parse := range []func(string) error{
		func(s string) error { _, e := ParseSnapshot(s); return e },
		func(s string) error { _, e := ParseTail(s); return e },
		func(s string) error { _, e := ParseLines(s); return e },
		func(s string) error { _, e := ParseMatches(s); return e },
		func(s string) error { _, e := ParseFetch(s); return e },
	} {
		if err := parse("no envelope here"); err == nil {
			t.Fatal("missing envelope accepted")
		}
	}
}

func TestParseTailAndFetch(t *testing.T) {
	tail, err := ParseTail(envelope(TailResult{Offset: 99, Chunk: "hello\n", Exists: true}))
	if err != nil || tail.Offset != 99 || tail.Chunk != "hello\n" || !tail.Exists {
		t.Fatalf("parse tail: %+v %v", tail, err)
	}
	fetch, err := ParseFetch(envelope(FetchResult{OK: true, Dest: "/content/x", SHA256: "abc"}))
	if err != nil || !fetch.OK || fetch.Dest != "/content/x" || fetch.SHA256 != "abc" {
		t.Fatalf("parse fetch: %+v %v", fetch, err)
	}
	lines, err := ParseLines(envelope(LinesResult{Lines: "4.0K\t/content/a\n"}))
	if err != nil || lines.Lines == "" {
		t.Fatalf("parse lines: %+v %v", lines, err)
	}
	matches, err := ParseMatches(envelope(TextResult{Matches: "/content/a.py:1:hit\n"}))
	if err != nil || matches.Matches == "" {
		t.Fatalf("parse matches: %+v %v", matches, err)
	}
}

// codePayload decodes the JSON data literal that pyPayload embeds in a
// snippet, so tests assert on the values actually sent to the kernel rather
// than on coincidental substrings of generated source.
func codePayload(t *testing.T, code string) map[string]any {
	t.Helper()
	const prefix = "_PAYLOAD = json.loads("
	i := strings.Index(code, prefix)
	if i < 0 {
		t.Fatalf("snippet has no JSON payload:\n%s", code)
	}
	rest := code[i+len(prefix):]
	j := strings.Index(rest, ")\n")
	if j < 0 {
		t.Fatalf("snippet has no payload terminator:\n%s", code)
	}
	lit := rest[:j]
	raw, err := strconv.Unquote(lit)
	if err != nil {
		t.Fatalf("payload literal %q is not a Go string: %v", lit, err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("payload %q is not JSON: %v", raw, err)
	}
	return m
}

// Ports the live Tier-2 finding: `du` emits a Python list of lines, so
// LinesResult must accept the array shape as well as the older string shape.
func TestParseLinesAcceptsArrayAndStringShapes(t *testing.T) {
	arr := envelope(map[string][]string{"lines": {"4.0K\t/content/a", "8.0K\t/content/b"}})
	got, err := ParseLines(arr)
	if err != nil {
		t.Fatalf("array-shaped lines rejected: %v (%s)", err, arr)
	}
	if want := "4.0K\t/content/a\n8.0K\t/content/b"; got.Lines != want {
		t.Fatalf("array lines = %q, want %q", got.Lines, want)
	}
	str := envelope(map[string]string{"lines": "4.0K\t/content/a\n"})
	got, err = ParseLines(str)
	if err != nil || got.Lines != "4.0K\t/content/a\n" {
		t.Fatalf("string-shaped lines regressed: %+v %v", got, err)
	}
	// A wrong shape (object) must still fail rather than silently decode.
	if _, err := ParseLines(envelope(map[string]any{"lines": map[string]string{"a": "b"}})); err == nil {
		t.Fatal("object-shaped lines accepted")
	}
}

// Live e2e: upload/cat address files from the VM root (`/sample.txt`) while
// kernel snippets run with cwd `/content`. A relative user path must therefore
// be sent as VM-root-absolute; already-absolute paths are untouched.
func TestBuildInspectionPathsNormalizeRelativeToVMRoot(t *testing.T) {
	builders := []struct {
		name  string
		key   string
		build func(string) string
	}{
		{"tail", "path", func(p string) string { return BuildTailCode(p, 2, 0, true) }},
		{"grep", "path", func(p string) string { return BuildGrepCode(GrepSpec{Pattern: "x", Path: p}) }},
		{"du", "path", func(p string) string { return BuildDuCode(p, 25) }},
		{"find", "path", func(p string) string { return BuildFindCode(p, "*.log", 5) }},
	}
	for _, b := range builders {
		t.Run(b.name+"/relative", func(t *testing.T) {
			if got := codePayload(t, b.build("sample.txt"))[b.key]; got != "/sample.txt" {
				t.Fatalf("%s payload %s = %v, want /sample.txt", b.name, b.key, got)
			}
		})
		t.Run(b.name+"/absolute", func(t *testing.T) {
			if got := codePayload(t, b.build("/x/y"))[b.key]; got != "/x/y" {
				t.Fatalf("%s payload %s = %v, want /x/y", b.name, b.key, got)
			}
		})
	}
}

// BUG-04 (zip audit): Python's lines[-0:] is lines[0:], so a request for
// zero lines must not emit the whole file. The follow-up (non-initial) read
// must also be bounded to 1 MiB instead of reading size-start unbounded.
func TestBuildTailCodeZeroLinesAndBoundedFollow(t *testing.T) {
	initial := BuildTailCode("/content/app.log", 0, 0, true)
	for _, want := range []string{"n > 0", "lines[-n:]"} {
		if !strings.Contains(initial, want) {
			t.Fatalf("zero-line tail snippet missing %q:\n%s", want, initial)
		}
	}
	if got := codePayload(t, initial)["n"]; got != float64(0) {
		t.Fatalf("tail payload n = %v, want 0", got)
	}
	follow := BuildTailCode("/content/app.log", 10, 4096, false)
	if !strings.Contains(follow, "min(size - start, 1048576)") {
		t.Fatalf("follow tail read is not bounded to 1 MiB:\n%s", follow)
	}
}

// BUG-05 + SEC-04 (zip audit): a SHA-256 mismatch must produce an explicit
// got/want error and remove the unverified destination, and both downloaders
// must be restricted to https.
func TestBuildFetchCodeRemovesUnverifiedAndForcesHTTPS(t *testing.T) {
	code := BuildFetchCode("https://example.com/x", "/content/x", strings.Repeat("a", 64), 60)
	for _, want := range []string{
		`"--https-only"`,
		`"--proto", "=https"`,
		"sha256 mismatch: got ",
		`", want "`,
		"os.remove(dest)",
	} {
		if !strings.Contains(code, want) {
			t.Fatalf("fetch snippet missing %q:\n%s", want, code)
		}
	}
}

// Follow-up live finding: fetch DEST is a user path too. A relative dest must
// land at /fetched.html so `cat -s S fetched.html` finds it; absolute dests
// stay untouched.
func TestBuildFetchCodeNormalizesRelativeDestToVMRoot(t *testing.T) {
	rel := codePayload(t, BuildFetchCode("https://example.com/x", "fetched.html", "", 60))
	if got := rel["dest"]; got != "/fetched.html" {
		t.Fatalf("relative fetch dest = %v, want /fetched.html", got)
	}
	abs := codePayload(t, BuildFetchCode("https://example.com/x", "/x/y", "", 60))
	if got := abs["dest"]; got != "/x/y" {
		t.Fatalf("absolute fetch dest = %v, want /x/y", got)
	}
}
