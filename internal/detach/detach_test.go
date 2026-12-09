package detach

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	osexec "os/exec"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Upstream analogue: docs/09 detach contract + ADR-001 detached runs. These
// tests pin the payload-safety and remote-path invariants before any CLI wiring.

func TestRunDirUsesPOSIXPathAndValidatesID(t *testing.T) {
	if got, want := RunDir("run-abc123"), "/content/.golab/runs/run-abc123"; got != want {
		t.Fatalf("RunDir = %q, want %q", got, want)
	}
	if got, want := RemoteFile("run-abc123", "log"), "/content/.golab/runs/run-abc123/log"; got != want {
		t.Fatalf("RemoteFile = %q, want %q", got, want)
	}
	for _, id := range []string{"run-abc123", "run-0123456789abcdef", "a", "RUN_X-1"} {
		if !ValidID(id) {
			t.Fatalf("ValidID(%q) = false, want true", id)
		}
	}
	for _, id := range []string{"", "../etc", "a/b", "a b", "a;b", "run-../../../x"} {
		if ValidID(id) {
			t.Fatalf("ValidID(%q) = true, want false", id)
		}
	}
}

func TestLauncherUsesDetachedSessionAndNeverSplicesUserStrings(t *testing.T) {
	malicious := "print('ok')\n'; import os; os.system('touch /tmp/pwned') #"
	script := []byte(malicious)
	args := []string{"--flag", "a b", "'; echo pwn"}
	env := map[string]string{"API_KEY": "s3cr3t with spaces", "MODE": "fast"}

	r := Record{ID: "run-abc123", Session: "s1", Script: "job.py", StartedAt: time.Unix(1, 0).UTC(), TTL: "1h"}
	src, err := BuildLauncher(r, script, args, env)
	if err != nil {
		t.Fatal(err)
	}

	// The remote child must be detached from the launching cell's session.
	for _, want := range []string{"start_new_session=True", "meta.json", "log", "exit"} {
		if !strings.Contains(src, want) {
			t.Fatalf("launcher lacks %q:\n%s", want, src)
		}
	}
	// No user-controlled string is ever spliced into generated Python source.
	if strings.Contains(src, malicious) || strings.Contains(src, "s3cr3t with spaces") ||
		strings.Contains(src, "echo pwn") {
		t.Fatalf("launcher splices user text into source:\n%s", src)
	}

	// Everything the child needs round-trips through the base64 JSON payload.
	p, err := buildPayload(r, script, args, env)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := base64.StdEncoding.DecodeString(p.Script)
	if err != nil || !bytes.Equal(decoded, script) {
		t.Fatalf("script payload round-trip failed: %q / %v", decoded, err)
	}
	if !reflectEqual(p.Argv, append([]string{"job.py"}, args...)) {
		t.Fatalf("argv payload = %v", p.Argv)
	}
	if p.Env["API_KEY"] != env["API_KEY"] || p.Env["MODE"] != env["MODE"] {
		t.Fatalf("env payload = %v", p.Env)
	}
	metaJSON, err := base64.StdEncoding.DecodeString(p.Meta)
	if err != nil || !json.Valid(metaJSON) {
		t.Fatalf("meta payload is not valid JSON: %q / %v", metaJSON, err)
	}
	var meta Record
	if err := json.Unmarshal(metaJSON, &meta); err != nil || meta.ID != r.ID || meta.TTL != "1h" {
		t.Fatalf("meta payload round-trip failed: %+v / %v", meta, err)
	}
	if !strings.Contains(src, base64.StdEncoding.EncodeToString(mustJSON(t, p))) {
		t.Fatalf("launcher does not embed the encoded payload:\n%s", src)
	}
}

func TestManifestRoundTripAndCorruption(t *testing.T) {
	dir := t.TempDir()
	p := ManifestPath(dir)
	if !strings.HasSuffix(p, "detached-runs.json") {
		t.Fatalf("unexpected manifest path %q", p)
	}
	m, err := LoadManifest(p) // missing file is an empty manifest
	if err != nil || len(m.Runs) != 0 {
		t.Fatalf("LoadManifest(missing) = %+v / %v", m, err)
	}
	m.Schema = ManifestSchema
	m.Runs["run-abc"] = Record{ID: "run-abc", Session: "s1", Script: "job.py", StartedAt: time.Unix(2, 0).UTC(), TTL: "30m"}
	if err := SaveManifest(p, m); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(p)
	// Windows reports 0666 for writable files; privacy comes from NTFS ACLs.
	if err != nil || (goruntime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0) {
		t.Fatalf("manifest must be 0600, got %v / %v", info, err)
	}
	got, err := LoadManifest(p)
	if err != nil || len(got.Runs) != 1 || got.Runs["run-abc"].TTL != "30m" {
		t.Fatalf("LoadManifest = %+v / %v", got, err)
	}
	if err := os.WriteFile(p, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadManifest(p); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("corrupt manifest error = %v, want ErrCorrupt", err)
	}
}

func TestNewIDIsValidAndDistinct(t *testing.T) {
	a, b := NewID(), NewID()
	if !ValidID(a) || !ValidID(b) || a == b {
		t.Fatalf("NewID() = %q, %q", a, b)
	}
}

func reflectEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// ADR-001: --ttl is enforced remotely. The launcher must write an absolute
// deadline into meta.json and start a bounded watchdog on the VM. All values
// reach it through the JSON/base64 payload; none is spliced into Python source.
func TestLauncherSchedulesRemoteTTLWatchdog(t *testing.T) {
	r := Record{
		ID: "run-watch", Session: "s1", Script: "job.py",
		StartedAt: time.Unix(1_800_000_000, 0).UTC(), TTL: "1h",
	}
	script := []byte("print('x')\n")
	src, err := BuildLauncher(r, script, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"watchdog.py", "ttl-reason", TTLExceeded, TTLExitCode, "killpg", "start_new_session=True"} {
		if !strings.Contains(src, want) {
			t.Fatalf("launcher lacks %q:\n%s", want, src)
		}
	}

	p, err := buildPayload(r, script, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// meta.json carries the absolute deadline, not just the duration string.
	metaBytes, err := base64.StdEncoding.DecodeString(p.Meta)
	if err != nil {
		t.Fatal(err)
	}
	var meta map[string]any
	if err := json.Unmarshal(metaBytes, &meta); err != nil {
		t.Fatal(err)
	}
	deadline, ok := meta["deadline_at"].(string)
	if !ok || deadline == "" {
		t.Fatalf("meta.json has no absolute deadline: %s", metaBytes)
	}
	if _, err := time.Parse(time.RFC3339, deadline); err != nil {
		t.Fatalf("deadline_at %q is not RFC3339: %v", deadline, err)
	}

	// The payload still carries the numeric deadline/interval, and the
	// watchdog no longer reads it at runtime (F-09): BuildLauncher embeds
	// those numbers in the watchdog source it writes, so the runner can
	// delete payload.b64 right after reading it without racing the watchdog.
	raw := mustJSON(t, p)
	var values map[string]any
	if err := json.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	if _, ok := values["deadline"].(float64); !ok {
		t.Fatalf("payload has no numeric deadline: %s", raw)
	}
	if iv, ok := values["watch_interval"].(float64); !ok || iv <= 0 {
		t.Fatalf("payload has no positive watch_interval: %s", raw)
	}
	if !strings.Contains(src, base64.StdEncoding.EncodeToString(raw)) {
		t.Fatalf("launcher does not embed the encoded payload:\n%s", src)
	}
	// The watchdog body itself is a JSON-quoted Python string literal, never
	// assembled from user text.
	if !strings.Contains(src, `\n_R = sys.argv[1]\n`) {
		t.Fatalf("watchdog source is not quoted:\n%s", src)
	}
	// F-09: the embedded watchdog deadline is the payload's numeric deadline.
	if want := "_deadline = " + strconv.FormatInt(p.Deadline, 10); !strings.Contains(src, want) {
		t.Fatalf("launcher watchdog lacks embedded %q:\n%s", want, src)
	}
	// F-09: the embedded runner unlinks the payload after reading it.
	if !strings.Contains(src, "os.unlink(_payload)") {
		t.Fatalf("launcher runner does not unlink payload.b64:\n%s", src)
	}
}

func TestRecordDeadlinePrefersAbsoluteAndFallsBack(t *testing.T) {
	explicit := time.Date(2026, 11, 27, 4, 0, 0, 0, time.UTC)
	r := Record{ID: "run-dl", StartedAt: explicit.Add(-2 * time.Hour), TTL: "1h", DeadlineAt: explicit}
	if d, ok := r.Deadline(); !ok || !d.Equal(explicit) {
		t.Fatalf("Deadline() = %v, %v; want explicit deadline", d, ok)
	}
	r.DeadlineAt = time.Time{}
	if d, ok := r.Deadline(); !ok || !d.Equal(explicit.Add(-time.Hour)) {
		t.Fatalf("fallback Deadline() = %v, %v; want StartedAt+TTL", d, ok)
	}
	for _, legacy := range []Record{
		{TTL: "1h"},                           // no start time
		{StartedAt: time.Now(), TTL: "bogus"}, // unparseable TTL
		{StartedAt: time.Now(), TTL: "-1m"},   // non-positive TTL
	} {
		if _, ok := legacy.Deadline(); ok {
			t.Fatalf("legacy record %+v must have no deadline", legacy)
		}
	}
}

// requirePython returns a real Python interpreter for the remote-source
// tests, skipping when none answers. Windows' python3/python shims can exist
// on PATH yet exit 1 without running anything (Store alias), and a cold
// interpreter start on a loaded runner can exceed a tight budget, so probe
// --version first: skip only when no real interpreter answers; the logic
// itself is what is under test, not host python provisioning.
func requirePython(t *testing.T) string {
	t.Helper()
	py, err := osexec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	if goruntime.GOOS == "windows" {
		if alt, altErr := osexec.LookPath("python"); altErr == nil {
			py = alt
		} else {
			t.Skip("no usable python interpreter on Windows")
		}
	}
	if out, probeErr := osexec.Command(py, "--version").CombinedOutput(); probeErr != nil || !strings.Contains(string(out), "Python") {
		t.Skipf("no usable python interpreter (%s): %v %s", py, probeErr, out)
	}
	return py
}

// P2 (AUDIT-05 Track 4): the remote watchdog must exit as soon as the job's
// exit marker exists, instead of sleeping until the absolute deadline. The
// deadline here is an hour out, so a watchdog that only checks the marker
// after the deadline cannot finish within the test timeout.
func TestWatchdogExitsEarlyWhenExitMarkerExists(t *testing.T) {
	py := requirePython(t)
	dir := t.TempDir()
	deadline := time.Now().Add(time.Hour).Unix()
	if err := os.WriteFile(filepath.Join(dir, "pid"), []byte("999999"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "exit"), []byte("0"), 0o600); err != nil {
		t.Fatal(err)
	}
	// F-09: the watchdog's deadline/interval are embedded numbers; it reads
	// no payload.b64 (there is deliberately none in this directory).
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := osexec.CommandContext(ctx, py, "-c", watchdogSourceFor(deadline, 0.05), dir)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("watchdog did not exit promptly after the exit marker appeared (out=%s): %v", out, err)
	}
	if err != nil {
		t.Fatalf("watchdog failed: %v (out=%s)", err, out)
	}
}

// F-09: the VM-side runner deletes payload.b64 right after reading it, having
// already applied the env map and decoded the script in memory. The env
// value must still reach the user script, and the exit marker is written.
func TestRunnerDeletesPayloadAfterReading(t *testing.T) {
	py := requirePython(t)
	dir := t.TempDir()
	envOut := filepath.Join(dir, "envout")
	script := []byte("import os\n" +
		"with open(" + string(mustJSON(t, envOut)) + ", 'w') as _f:\n" +
		"    _f.write(os.environ.get('API_KEY', ''))\n")
	r := Record{
		ID: "run-del", Session: "s1", Script: "job.py",
		StartedAt: time.Now().UTC(), TTL: "1h", DeadlineAt: time.Now().Add(time.Hour).UTC(),
	}
	p, err := buildPayload(r, script, nil, map[string]string{"API_KEY": "s3cr3t-value"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "payload.b64"),
		[]byte(base64.StdEncoding.EncodeToString(mustJSON(t, p))), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := osexec.CommandContext(ctx, py, "-c", runnerSource, dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("runner failed: %v (out=%s)", err, out)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "payload.b64")); !os.IsNotExist(statErr) {
		t.Fatalf("payload.b64 still exists after runner start (stat err = %v)", statErr)
	}
	exitB, err := os.ReadFile(filepath.Join(dir, "exit"))
	if err != nil || string(exitB) != "0" {
		t.Fatalf("exit marker = %q, err = %v; want 0", exitB, err)
	}
	envB, err := os.ReadFile(envOut)
	if err != nil || string(envB) != "s3cr3t-value" {
		t.Fatalf("user script saw env = %q, err = %v; want the payload value", envB, err)
	}
}
