package detach

import (
	"context"
	osexec "os/exec"
	"strings"
	"testing"
	"time"
)

// BE-48: payload.b64 carries the run's Env map. The launcher must create it
// owner-only from the first byte (it is unlinked by the runner only later),
// rather than with the umask default of a bare open(..., 'w').
func TestLauncherCreatesPayloadOwnerOnly(t *testing.T) {
	r := Record{ID: "run-mode", Session: "s1", Script: "job.py",
		StartedAt: time.Now().UTC(), TTL: "1h", DeadlineAt: time.Now().Add(time.Hour).UTC()}
	src, err := BuildLauncher(r, []byte("pass\n"), nil, map[string]string{"API_KEY": "s3cr3t"})
	if err != nil {
		t.Fatal(err)
	}
	openLine := "os.open(os.path.join(_R, " + pyString(PayloadFile) + "), os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)"
	if !strings.Contains(src, openLine) {
		t.Fatalf("launcher does not create payload.b64 with os.open(..., 0o600):\n%s", src)
	}
	if strings.Contains(src, "with open(os.path.join(_R, "+pyString(PayloadFile)+"), 'w')") {
		t.Fatalf("launcher still writes payload.b64 with a bare open(..., 'w'):\n%s", src)
	}

	// Execute just the payload-writing statements against a temp directory
	// and check the resulting mode, so the generated Python is proven, not
	// only matched.
	py := requirePython(t)
	lines := strings.Split(src, "\n")
	start := -1
	for i, ln := range lines {
		if strings.Contains(ln, openLine) {
			start = i
			break
		}
	}
	end := -1
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "    _f.write(") {
			end = i
			break
		}
	}
	if start < 0 || end < 0 {
		t.Fatalf("could not locate the payload write block in the launcher")
	}
	dir := t.TempDir()
	prog := "import base64, os, sys\n_R = sys.argv[1]\n" + strings.Join(lines[start:end+1], "\n") +
		"\nprint(oct(os.stat(os.path.join(_R, 'payload.b64')).st_mode & 0o777))\n"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := osexec.CommandContext(ctx, py, "-c", prog, dir).CombinedOutput()
	if err != nil {
		t.Fatalf("payload write block failed: %v (out=%s)", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != "0o600" {
		t.Fatalf("payload.b64 mode = %s; want 0o600", got)
	}
}
