package vmstat

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"
)

// JSONBegin and JSONEnd delimit the structured result a snippet prints to
// stdout. They are plain ASCII so render.Sanitize never alters them.
const (
	JSONBegin = "__GOLAB_VMSTAT_BEGIN__"
	JSONEnd   = "__GOLAB_VMSTAT_END__"
)

// pyPrelude is shared by every snippet. _run is bounded by an explicit timeout
// and never uses a shell; callers that need a pipeline add shell=True with
// shlex.quote explicitly.
const pyPrelude = `import json, shlex, subprocess, os, sys
` + "_BEGIN = " + `"__GOLAB_VMSTAT_BEGIN__"` + "\n" +
	"_END = " + `"__GOLAB_VMSTAT_END__"` + `
def _run(argv, timeout=15):
    try:
        p = subprocess.run(argv, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=timeout)
        return p.returncode, p.stdout.decode("utf-8", "replace"), p.stderr.decode("utf-8", "replace")
    except subprocess.TimeoutExpired:
        return 124, "", "timeout"
    except FileNotFoundError:
        return 127, "", "not found"
    except Exception as e:
        return 1, "", type(e).__name__
def _emit(obj):
    print(_BEGIN)
    print(json.dumps(obj))
    print(_END)
`

// pyStringLiteral returns a round-trippable Python string literal. JSON
// string escaping is a subset of Python's, so the payload decode is safe.
func pyStringLiteral(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return `""`
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

// pyPayload declares _PAYLOAD by decoding user data at runtime. This is the
// single injection barrier: generated code only references decoded values.
func pyPayload(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		raw = []byte("{}")
	}
	return "_PAYLOAD = json.loads(" + pyStringLiteral(string(raw)) + ")\n"
}

// vmAbsPath makes a user-supplied VM path absolute from the VM root. Kernel
// snippets execute with cwd /content, but upload/cat/ls resolve relative paths
// against /, so a relative path must be prefixed with "/" before it reaches a
// snippet or the two planes disagree about which file it names. Absolute
// paths pass through unchanged.
func vmAbsPath(p string) string {
	if p == "" || path.IsAbs(p) {
		return p
	}
	return "/" + p
}

// AbsPath is the exported form of the VM-root mapping for callers outside
// this package (the CLI's `install -r`), so every plane resolves a relative
// VM path the same way instead of ad-hoc prefixing (CODE-05).
func AbsPath(p string) string { return vmAbsPath(p) }

// GrepSpec is the plain-value input to BuildGrepCode.
type GrepSpec struct {
	Pattern    string
	Path       string
	Glob       string
	IgnoreCase bool
	MaxMatches int
}

// BuildPSCode collects process table, GPU, memory and disk in ONE bounded
// kernel execution. nvidia-smi is optional: on CPU/TPU hosts its failure is
// recorded as gpu.available=false instead of failing the whole snapshot.
func BuildPSCode() string {
	return pyPrelude + `
def _procs():
    rc, out, err = _run(["ps", "-eo", "pid,pcpu,pmem,etime,cmd", "--sort=-pcpu"])
    rows = []
    for line in out.splitlines()[1:]:
        parts = line.strip().split(None, 4)
        if len(parts) == 5:
            rows.append({"pid": parts[0], "pcpu": parts[1], "pmem": parts[2], "etime": parts[3], "cmd": parts[4]})
        if len(rows) >= 200:
            break
    return rows
def _gpu():
    rc, out, err = _run(["nvidia-smi", "--query-gpu=index,name,utilization.gpu,memory.used,memory.total", "--format=csv,noheader"])
    if rc == 0:
        return {"available": True, "text": out.strip()}
    return {"available": False, "reason": (err or "unavailable").strip()}
def _mem():
    rc, out, err = _run(["free", "-m"])
    return out.strip() if rc == 0 else ""
def _disk():
    rc, out, err = _run(["df", "-h", "/content"])
    return out.strip() if rc == 0 else ""
_emit({"processes": _procs(), "gpu": _gpu(), "memory": _mem(), "disk": _disk()})
`
}

// BuildTailCode implements server-side tail. "initial" reads the last n lines
// and reports the current size as the offset; follow-up calls read exactly the
// byte range [offset, size) captured before the read, so bytes appended during
// the read are neither skipped nor duplicated. Output is capped at 1 MiB.
//
// NOTE: this is NOT byte-perfect under log rotation: if a file is truncated or
// replaced between polls the byte offset may point past the new end. That case
// is detected (offset > size) and the read restarts from byte zero.
func BuildTailCode(path string, n int, offset int64, initial bool) string {
	payload := map[string]any{"path": vmAbsPath(path), "n": n, "offset": offset, "initial": initial}
	return pyPrelude + pyPayload(payload) + `
p = _PAYLOAD
path = p["path"]; n = int(p["n"]); offset = int(p["offset"]); initial = bool(p["initial"])
try:
    size = os.path.getsize(path)
except OSError:
    size = -1
chunk = ""
err = ""
truncated = False
next_offset = size
if size >= 0:
    try:
        with open(path, "rb") as f:
            if initial:
                start = max(0, size - 1048576)
                f.seek(start)
                data = f.read(size - start)
                lines = data.splitlines()
                if start > 0 and lines:
                    lines = lines[1:]
                chunk = b"\n".join(lines[-n:] if n > 0 else []).decode("utf-8", "replace")
                next_offset = size
            else:
                start = offset if offset > 0 else 0
                if start > size:
                    start = 0
                f.seek(start)
                data = f.read(min(size - start, 1048576))
                truncated = (size - start) > len(data)
                chunk = data.decode("utf-8", "replace")
                next_offset = start + len(data)
    except OSError as e:
        err = type(e).__name__
_emit({"offset": next_offset, "truncated": truncated, "chunk": chunk[:1048576], "exists": size >= 0, "error": err})
`
}

// BuildGrepCode passes the pattern/path/glob as JSON-decoded data and quotes
// every token with shlex.quote before assembling a shell pipeline. "--" stops
// a pattern beginning with '-' from being read as a grep flag; head bounds the
// number of returned lines.
func BuildGrepCode(spec GrepSpec) string {
	payload := map[string]any{
		"pattern": spec.Pattern, "path": vmAbsPath(spec.Path), "glob": spec.Glob,
		"ignore_case": spec.IgnoreCase, "max_matches": spec.MaxMatches,
	}
	return pyPrelude + pyPayload(payload) + `
p = _PAYLOAD
argv = ["grep", "-R", "-n", "-I"]
if p["ignore_case"]:
    argv.append("-i")
if p["glob"]:
    argv.append("--include=" + p["glob"])
argv += ["--", p["pattern"], p["path"]]
cmd = " ".join(shlex.quote(a) for a in argv) + " | head -n " + str(int(p["max_matches"]))
try:
    pr = subprocess.run(cmd, shell=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=30)
    out = pr.stdout.decode("utf-8", "replace")
except subprocess.TimeoutExpired:
    out = ""
_emit({"matches": out[:1048576]})
`
}

// BuildDuCode runs `du -sh` per entry under path and bounds the entry count.
func BuildDuCode(path string, maxEntries int) string {
	payload := map[string]any{"path": vmAbsPath(path), "max_entries": maxEntries}
	return pyPrelude + pyPayload(payload) + `
p = _PAYLOAD
path = p["path"]; mx = int(p["max_entries"])
lines = []
try:
    names = sorted(os.listdir(path))[:mx]
except OSError:
    names = []
for nm in names:
    rc, out, err = _run(["du", "-sh", os.path.join(path, nm)])
    if rc == 0:
        lines.append(out.strip())
_emit({"lines": lines})
`
}

// BuildFindCode runs a bounded find (maxdepth + head) with a shell-quoted name.
func BuildFindCode(path, name string, maxResults int) string {
	payload := map[string]any{"path": vmAbsPath(path), "name": name, "max_results": maxResults}
	return pyPrelude + pyPayload(payload) + `
p = _PAYLOAD
argv = ["find", p["path"], "-maxdepth", "12", "-name", p["name"]]
cmd = " ".join(shlex.quote(a) for a in argv) + " | head -n " + str(int(p["max_results"]))
try:
    pr = subprocess.run(cmd, shell=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=30)
    out = pr.stdout.decode("utf-8", "replace")
except subprocess.TimeoutExpired:
    out = ""
_emit({"lines": out[:1048576]})
`
}

// BuildFetchCode downloads with `wget --https-only -c`, falls back to
// `curl --proto =https`, and optionally verifies a SHA-256 digest; on a
// mismatch the unverified destination is removed. The URL and destination
// arrive as JSON data; argv is used (no shell) so nothing is interpolated
// unquoted.
func BuildFetchCode(rawURL, dest, sha256 string, timeoutSeconds int) string {
	payload := map[string]any{
		"url": rawURL, "dest": vmAbsPath(dest), "sha256": sha256, "timeout": timeoutSeconds,
	}
	return pyPrelude + "import hashlib\n" + pyPayload(payload) + `
p = _PAYLOAD
url = p["url"]; dest = p["dest"]; want = p["sha256"]; tmo = int(p["timeout"])
rc, out, err = _run(["wget", "--https-only", "-c", "-O", dest, url], tmo)
if rc != 0:
    rc, out, err = _run(["curl", "-fL", "--proto", "=https", "--proto-redir", "=https", "-C", "-", "-o", dest, url], tmo)
ok = rc == 0
digest = ""
if ok and want:
    try:
        h = hashlib.sha256()
        with open(dest, "rb") as f:
            for chunk in iter(lambda: f.read(1 << 20), b""):
                h.update(chunk)
        digest = h.hexdigest()
        if digest.lower() != want.lower():
            ok = False
            err = "sha256 mismatch: got " + digest + ", want " + want
            try:
                os.remove(dest)
            except OSError:
                pass
    except OSError as e:
        ok = False
        err = str(e)
_emit({"ok": ok, "dest": dest, "sha256": digest, "error": err.strip()})
`
}

// ValidateFetchURL accepts only absolute https URLs with a host. Plain
// http is rejected: the download runs on the VM via wget/curl and an
// unauthenticated scheme would let the network substitute the payload.
// No caller exposes an explicit http opt-in, so there is no opt-in path;
// the generated snippet additionally enforces https-only in both tools.
func ValidateFetchURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Scheme != "https" {
		return errors.New("fetch: URL must be an absolute https URL with a host")
	}
	return nil
}

// ValidateSHA256 enforces a 64-character hex digest; empty means "no check".
func ValidateSHA256(s string) error {
	if s == "" {
		return nil
	}
	if len(s) != 64 {
		return errors.New("fetch: --sha256 must be 64 hexadecimal characters")
	}
	for _, c := range s {
		if !isHexDigit(c) {
			return errors.New("fetch: --sha256 must be 64 hexadecimal characters")
		}
	}
	return nil
}

func isHexDigit(c rune) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// --- models and envelope parsing --------------------------------------------

type Process struct {
	PID   string `json:"pid"`
	PCPU  string `json:"pcpu"`
	PMEM  string `json:"pmem"`
	ETime string `json:"etime"`
	Cmd   string `json:"cmd"`
}

type GPUInfo struct {
	Available bool   `json:"available"`
	Text      string `json:"text,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

type Snapshot struct {
	Processes []Process `json:"processes"`
	GPU       GPUInfo   `json:"gpu"`
	Memory    string    `json:"memory"`
	Disk      string    `json:"disk"`
}

type TailResult struct {
	// Offset is the next byte to read: the file size when the whole range
	// fit, or start+bytes-read when the 1 MiB cap truncated a burst.
	Offset int64 `json:"offset"`
	// Truncated reports that more bytes remain after Offset.
	Truncated bool   `json:"truncated,omitempty"`
	Chunk     string `json:"chunk"`
	Exists    bool   `json:"exists"`
	Error     string `json:"error"`
}

// LinesResult is the output of the listing snippets (du, find). Older fixtures
// carry "lines" as one newline-joined string, while the live du snippet emits
// a Python list. Accept both shapes and normalize to a single string so callers
// keep one representation and existing string fixtures stay valid.
type LinesResult struct {
	Lines string `json:"lines"`
}

func (l *LinesResult) UnmarshalJSON(data []byte) error {
	var wire struct {
		Lines json.RawMessage `json:"lines"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if len(wire.Lines) == 0 || string(wire.Lines) == "null" {
		l.Lines = ""
		return nil
	}
	var s string
	if err := json.Unmarshal(wire.Lines, &s); err == nil {
		l.Lines = s
		return nil
	}
	var parts []string
	if err := json.Unmarshal(wire.Lines, &parts); err != nil {
		return fmt.Errorf("vmstat: lines must be a string or array of strings: %w", err)
	}
	l.Lines = strings.Join(parts, "\n")
	return nil
}

type TextResult struct {
	Matches string `json:"matches"`
}

type FetchResult struct {
	OK     bool   `json:"ok"`
	Dest   string `json:"dest"`
	SHA256 string `json:"sha256"`
	Error  string `json:"error"`
}

// ExtractJSON returns the payload between the envelope markers, tolerating
// warnings before/after the markers. Markers must occupy a whole line: a user
// cell that merely prints the ASCII token inside a line can no longer spoof a
// fake envelope. The last closing marker is used so a warning containing the
// begin token cannot truncate a valid payload.
func ExtractJSON(out string) (string, error) {
	i := indexLine(out, JSONBegin)
	j := lastIndexLine(out, JSONEnd)
	if i < 0 || j < 0 || j <= i+len(JSONBegin) {
		return "", fmt.Errorf("vmstat: missing JSON envelope in kernel output")
	}
	return strings.TrimSpace(out[i+len(JSONBegin) : j]), nil
}

// indexLine reports the offset of marker only when it starts a line.
func indexLine(s, marker string) int {
	for from := 0; ; {
		i := strings.Index(s[from:], marker)
		if i < 0 {
			return -1
		}
		i += from
		if i == 0 || s[i-1] == '\n' {
			return i
		}
		from = i + 1
	}
}

// lastIndexLine reports the offset of the last marker that starts a line.
func lastIndexLine(s, marker string) int {
	for to := len(s); ; {
		i := strings.LastIndex(s[:to], marker)
		if i < 0 {
			return -1
		}
		if i == 0 || s[i-1] == '\n' {
			return i
		}
		to = i
		if to == 0 {
			return -1
		}
	}
}

func decode(out string, dst any) error {
	payload, err := ExtractJSON(out)
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(payload), dst); err != nil {
		return fmt.Errorf("vmstat: decode result: %w", err)
	}
	return nil
}

func ParseSnapshot(out string) (Snapshot, error) {
	var v Snapshot
	err := decode(out, &v)
	return v, err
}

func ParseTail(out string) (TailResult, error) {
	var v TailResult
	err := decode(out, &v)
	return v, err
}

func ParseLines(out string) (LinesResult, error) {
	var v LinesResult
	err := decode(out, &v)
	return v, err
}

func ParseMatches(out string) (TextResult, error) {
	var v TextResult
	err := decode(out, &v)
	return v, err
}

func ParseFetch(out string) (FetchResult, error) {
	var v FetchResult
	err := decode(out, &v)
	return v, err
}
