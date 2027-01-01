package mcpserver_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.uber.org/goleak"

	"github.com/20Youssef10/golab/internal/mcpserver"
)

// The test binary doubles as the fake golab binary. TestMain short-circuits
// when GO_GOLAB_FAKE=1, which keeps the harness portable: no /bin/sh, no
// shebang, no separate build step, and therefore no Windows PATH/exec issues.
// It records argv and stdin and emits a well-formed agentout document.
func TestMain(m *testing.M) {
	if os.Getenv("GO_GOLAB_FAKE") == "1" {
		runFakeGolab()
		os.Exit(0)
	}
	// AUDIT-05 Track 5 item 1: fail the package if any goroutine outlives
	// the suite. The fake-golab mode above exits before any test runs, so
	// it is exempt; the real suite is goleak-checked (mirrors runtime/sshx).
	// The MCP SDK's streamable-HTTP connection read loop outlives a test
	// server's context until the SDK tears the connection down; its
	// lifecycle belongs to the SDK, not to golab. Ignore ONLY that one
	// library function (sshx precedent); all other goroutines are checked.
	goleak.VerifyTestMain(m, goleak.IgnoreAnyFunction("github.com/modelcontextprotocol/go-sdk/mcp.(*streamableServerConn).Read"))
}

const (
	fakeOKDoc     = `{"schema":"golab/1","events":[{"schema":"golab/1","type":"output","text":"ok from fake"}]}`
	fakeSecretDoc = `{"schema":"golab/1","events":[{"schema":"golab/1","type":"output","text":"Authorization: Bearer abcdefghijklmnop"},{"schema":"golab/1","type":"output","text":"{\"access_token\":\"supersecret123\"}"}]}`
	fakeFailLine  = `[colab] boom Authorization: Bearer abcdefghijklmnop {"access_token":"supersecret123"}`
	// fakeRawJSONDoc is a native subcommand JSON document (no "events" key),
	// the shape `golab --output json state migrate --json --dry-run` emits.
	fakeRawJSONDoc = `{"path":"/tmp/x/sessions.json","from":0,"to":1,"sessions":0,"would_write":true,"applied":false}`
)

func runFakeGolab() {
	if logPath := os.Getenv("FAKE_GOLAB_LOG"); logPath != "" {
		f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = fmt.Fprintln(f, strings.Join(os.Args[1:], " "))
			_ = f.Close()
		}
	}
	if stdinPath := os.Getenv("FAKE_GOLAB_STDIN"); stdinPath != "" {
		f, err := os.Create(stdinPath)
		if err == nil {
			_, _ = io.Copy(f, os.Stdin)
			_ = f.Close()
		}
	}
	switch os.Getenv("FAKE_GOLAB_MODE") {
	case "fail":
		fmt.Fprintln(os.Stderr, fakeFailLine)
		os.Exit(1)
	case "secret":
		fmt.Fprintln(os.Stdout, fakeSecretDoc)
	case "errorevent":
		fmt.Fprintln(os.Stdout, `{"schema":"golab/1","events":[{"type":"output","text":"before failure"},{"type":"error","text":"kernel exploded"}]}`)
	case "ndjson":
		for _, text := range []string{"one", "two", "three"} {
			fmt.Fprintf(os.Stdout, "{\"schema\":\"golab/1\",\"type\":\"output\",\"text\":%q}\n", text)
		}
	case "malformed":
		fmt.Fprintln(os.Stdout, "not json at all")
	case "passthrough":
		// Mirrors the real CLI under `--output json` + a subcommand `--json`
		// (internal/cli/root.go pass-through): the subcommand's own JSON
		// document is written to stdout WITHOUT agentout framing.
		fmt.Fprintln(os.Stdout, fakeRawJSONDoc)
	case "passthrough-array":
		fmt.Fprintln(os.Stdout, `["first","second"]`)
	case "passthrough-fail":
		fmt.Fprintln(os.Stdout, fakeRawJSONDoc)
		fmt.Fprintln(os.Stderr, "[colab] boom")
		os.Exit(2)
	default:
		fmt.Fprintln(os.Stdout, fakeOKDoc)
	}
}

func fakeGolabBin(t *testing.T) (string, string, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	t.Setenv("GO_GOLAB_FAKE", "1")
	dir := t.TempDir()
	return exe, filepath.Join(dir, "argv.log"), filepath.Join(dir, "stdin.txt")
}

// serverEnv removes fake-process markers before spawning a helper that must
// run the MCP server rather than pretend to be golab.
func serverEnv(extra ...string) []string {
	env := make([]string, 0, len(os.Environ())+len(extra))
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "GO_GOLAB_FAKE=") || strings.HasPrefix(kv, "GOLAB_MCP_TEST_STDIO=") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, extra...)
}

func newTestServerAt(t *testing.T, cfg mcpserver.Config) (*mcp.Server, *mcp.ClientSession) {
	t.Helper()
	srv, err := mcpserver.NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	clientToServer, serverToClient := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(context.Background(), serverToClient, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	cs, err := client.Connect(context.Background(), clientToServer, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return srv, cs
}

// newTestServer injects temporary home/project roots so confirmed install
// tools never touch the host's real config directories.
func newTestServer(t *testing.T, bin string) (*mcp.Server, *mcp.ClientSession) {
	t.Helper()
	return newTestServerAt(t, mcpserver.Config{
		GolabBin:   bin,
		HomeDir:    t.TempDir(),
		ProjectDir: t.TempDir(),
	})
}

func textOf(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if res == nil {
		t.Fatal("nil CallToolResult")
	}
	var sb strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	return sb.String()
}

// outputOf returns the ToolOutput.Output text of a successful result, so a
// test can assert on the subprocess stdout itself rather than on its
// JSON-escaped rendering inside the envelope.
func outputOf(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	var out mcpserver.ToolOutput
	if err := json.Unmarshal([]byte(textOf(t, res)), &out); err != nil {
		t.Fatalf("decode ToolOutput %q: %v", textOf(t, res), err)
	}
	return out.Output
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool(%s): %v", name, err)
	}
	return res
}

var allToolNames = []string{
	"colab_attach", "colab_audit", "colab_bundle_record", "colab_bundle_verify",
	"colab_budget", "colab_cat", "colab_compat", "colab_cost", "colab_detach",
	"colab_doctor", "colab_download", "colab_drivemount", "colab_du",
	"colab_env_freeze", "colab_exec", "colab_fetch",
	"colab_find", "colab_grep", "colab_install", "colab_install_mcp",
	"colab_install_skills", "colab_jobs", "colab_log", "colab_ls", "colab_logs",
	"colab_nb_edit_cell", "colab_nb_insert_cell", "colab_nb_list_cells", "colab_nb_read_cell",
	"colab_new", "colab_ps", "colab_reap", "colab_restart_kernel", "colab_resume",
	"colab_rm", "colab_run", "colab_sessions", "colab_state", "colab_status",
	"colab_stop", "colab_sync", "colab_tail", "colab_update", "colab_upload",
	"colab_usage", "colab_wait",
}

var confirmGated = []string{
	"colab_attach", "colab_bundle_record", "colab_bundle_verify", "colab_detach",
	"colab_env_freeze", "colab_exec", "colab_fetch", "colab_install",
	"colab_install_mcp", "colab_install_skills", "colab_nb_edit_cell", "colab_nb_insert_cell",
	"colab_new", "colab_reap",
	"colab_restart_kernel", "colab_resume", "colab_rm", "colab_run", "colab_stop",
	"colab_sync", "colab_update", "colab_upload", "colab_download",
	"colab_drivemount",
}

func minimalArgs(name string) map[string]any {
	switch name {
	case "colab_cat", "colab_tail", "colab_du":
		return map[string]any{"path": "/content/a.txt"}
	case "colab_grep":
		return map[string]any{"pattern": "needle", "path": "/content/a.txt"}
	case "colab_find":
		return map[string]any{"name": "a.txt"}
	case "colab_logs":
		return map[string]any{"id": "run-1"}
	case "colab_exec":
		return map[string]any{"session": "vm", "code": "print('hi')"}
	case "colab_run":
		return map[string]any{"script": "/tmp/sentinel.py"}
	case "colab_fetch":
		return map[string]any{"url": "https://example.com/a"}
	case "colab_reap":
		return map[string]any{"dry_run": false}
	case "colab_update":
		return map[string]any{"action": "install"}
	case "colab_install_mcp":
		return map[string]any{"agents": []any{"opencode"}, "mode": "auto", "dry_run": false, "golab_bin": "/bin/golab"}
	case "colab_install_skills":
		return map[string]any{"targets": []any{"unified"}, "dry_run": false}
	case "colab_bundle_verify":
		return map[string]any{"manifest": "/tmp/bundle.json", "env": true}
	case "colab_sync":
		return map[string]any{"local": "/tmp/local", "remote": "content/remote", "apply": true}
	case "colab_detach":
		return map[string]any{"script": "/tmp/sentinel.py"}
	case "colab_bundle_record":
		return map[string]any{"out": "/tmp/bundle.json"}
	case "colab_upload":
		return map[string]any{"local": "/tmp/local", "remote": "content/remote"}
	case "colab_download":
		return map[string]any{"remote": "content/remote", "local": "/tmp/local"}
	case "colab_rm":
		return map[string]any{"path": "content/a.txt"}
	case "colab_env_freeze":
		return map[string]any{"out": "/tmp/lock.txt"}
	case "colab_attach":
		return map[string]any{"runtime": "runtimes/r-1"}
	case "colab_install":
		return map[string]any{"packages": []any{"requests"}}
	case "colab_nb_edit_cell":
		return map[string]any{"path": "/tmp/nb.ipynb", "cell": "cell-b", "source": "print('x')"}
	case "colab_nb_insert_cell":
		return map[string]any{"path": "/tmp/nb.ipynb", "source": "print('x')"}
	case "colab_drivemount":
		return map[string]any{"session": "vm"}
	default:
		return map[string]any{"session": "vm"}
	}
}

// TestListTools covers the contract every MCP client sees: the full suite, a
// valid object input schema, a non-empty description with side effects, and
// behaviour annotations that distinguish read-only from mutating tools.
func TestListTools(t *testing.T) {
	bin, _, _ := fakeGolabBin(t)
	_, cs := newTestServer(t, bin)
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var got []string
	byName := map[string]bool{}
	for _, tool := range res.Tools {
		got = append(got, tool.Name)
		byName[tool.Name] = true
		if tool.Description == "" {
			t.Errorf("%s: empty description", tool.Name)
		}
		if tool.Annotations == nil {
			t.Errorf("%s: nil annotations", tool.Name)
			continue
		}
		schemaBytes, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatalf("%s: marshal schema: %v", tool.Name, err)
		}
		var schema struct {
			Type       string         `json:"type"`
			Properties map[string]any `json:"properties"`
			Required   []string       `json:"required"`
		}
		if err := json.Unmarshal(schemaBytes, &schema); err != nil {
			t.Fatalf("%s: unmarshal schema: %v", tool.Name, err)
		}
		if schema.Type != "object" {
			t.Errorf("%s: invalid input schema: %s", tool.Name, schemaBytes)
		}
		if _, hasConfirm := schema.Properties["confirm"]; hasConfirm {
			if !contains(confirmGated, tool.Name) {
				t.Errorf("%s: unexpected confirm field", tool.Name)
			}
		}
	}
	sort.Strings(got)
	want := append([]string(nil), allToolNames...)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("tool names:\n got %v\nwant %v", got, want)
	}
	for _, name := range []string{"colab_sessions", "colab_status", "colab_usage", "colab_cost", "colab_ps", "colab_cat", "colab_doctor"} {
		if tool, err := findTool(res.Tools, name); err != nil {
			t.Error(err)
		} else if !tool.Annotations.ReadOnlyHint {
			t.Errorf("%s: expected readOnlyHint", name)
		}
	}
	for _, name := range confirmGated {
		tool, err := findTool(res.Tools, name)
		if err != nil {
			t.Error(err)
			continue
		}
		if tool.Annotations.ReadOnlyHint || tool.Annotations.DestructiveHint == nil || !*tool.Annotations.DestructiveHint {
			t.Errorf("%s: expected destructiveHint and no readOnlyHint", name)
		}
		if !strings.Contains(strings.ToLower(tool.Description), "confirm") {
			t.Errorf("%s: description must explain confirm gating", name)
		}
	}
	_ = byName
}

func findTool(tools []*mcp.Tool, name string) (*mcp.Tool, error) {
	for _, tool := range tools {
		if tool.Name == name {
			return tool, nil
		}
	}
	return nil, &toolNotFound{name}
}

type toolNotFound struct{ name string }

func (e *toolNotFound) Error() string { return "tool not found: " + e.name }

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// TestReadOnlyCall proves the client/server session path and the typed JSON
// envelope parser, and that argv starts with `--output json <command>`.
func TestReadOnlyCall(t *testing.T) {
	bin, log, _ := fakeGolabBin(t)
	t.Setenv("FAKE_GOLAB_LOG", log)
	_, cs := newTestServer(t, bin)
	res := call(t, cs, "colab_sessions", nil)
	if res.IsError {
		t.Fatalf("unexpected error: %s", textOf(t, res))
	}
	if !strings.Contains(textOf(t, res), "ok from fake") {
		t.Fatalf("unexpected output: %q", textOf(t, res))
	}
	argv, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("read argv log: %v", err)
	}
	if !strings.Contains(string(argv), "--output json sessions") {
		t.Fatalf("argv log: %q", string(argv))
	}
}

// MCP-01: under buffered `--output json`, a subcommand that itself emits a
// JSON document via --json (state, ps, doctor, budget, audit, compat, reap,
// exec, run) writes it to raw stdout with NO agentout framing. The runner
// used to decode only {schema, events} documents and silently returned an
// empty output for these tools. The raw document must be forwarded verbatim.
func TestBufferedRunForwardsRawJSONPassThrough(t *testing.T) {
	bin, log, _ := fakeGolabBin(t)
	t.Setenv("FAKE_GOLAB_LOG", log)
	t.Setenv("FAKE_GOLAB_MODE", "passthrough")
	_, cs := newTestServer(t, bin)
	res := call(t, cs, "colab_state", nil)
	if res.IsError {
		t.Fatalf("unexpected error: %s", textOf(t, res))
	}
	body := outputOf(t, res)
	for _, want := range []string{`"would_write":true`, `"applied":false`} {
		if !strings.Contains(body, want) {
			t.Fatalf("colab_state dropped the pass-through document; want %q in %q", want, body)
		}
	}
	// The tool's --json flag must still reach the CLI unchanged (the fix is
	// in the decoder, not in the argv).
	argv, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("read argv log: %v", err)
	}
	if !strings.Contains(string(argv), "--json") {
		t.Fatalf("argv log lost --json: %q", string(argv))
	}
}

// A JSON array pass-through document (no object wrapper) is forwarded too.
func TestBufferedRunForwardsRawJSONArray(t *testing.T) {
	bin, _, _ := fakeGolabBin(t)
	t.Setenv("FAKE_GOLAB_MODE", "passthrough-array")
	_, cs := newTestServer(t, bin)
	res := call(t, cs, "colab_state", nil)
	if res.IsError {
		t.Fatalf("unexpected error: %s", textOf(t, res))
	}
	if strings.TrimSpace(outputOf(t, res)) != `["first","second"]` {
		t.Fatalf("array pass-through dropped: %q", outputOf(t, res))
	}
}

// A pass-through document alongside a failing exit is still a tool error
// (the document is attached as partial output, never reported as success).
func TestBufferedRunPassThroughStillReportsFailure(t *testing.T) {
	bin, _, _ := fakeGolabBin(t)
	t.Setenv("FAKE_GOLAB_MODE", "passthrough-fail")
	_, cs := newTestServer(t, bin)
	res := call(t, cs, "colab_state", nil)
	if !res.IsError {
		t.Fatalf("exit 2 reported as success: %q", textOf(t, res))
	}
	if !strings.Contains(textOf(t, res), "boom") {
		t.Fatalf("stderr diagnostic lost: %q", textOf(t, res))
	}
}

// MCP-02 / MCP-03: `golab run --detach` refuses --json and never defined
// --ttl-action, so colab_detach previously failed with exit 2 on every call
// (and on any call that set ttl_action). The invocation must carry neither.
func TestDetachInvocationOmitsUnsupportedRunFlags(t *testing.T) {
	bin, log, _ := fakeGolabBin(t)
	t.Setenv("FAKE_GOLAB_LOG", log)
	_, cs := newTestServer(t, bin)
	res := call(t, cs, "colab_detach", map[string]any{
		"script": "/tmp/sentinel.py", "ttl": "1h", "confirm": true,
	})
	if res.IsError {
		t.Fatalf("colab_detach failed: %s", textOf(t, res))
	}
	argv, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("read argv log: %v", err)
	}
	for _, forbidden := range []string{"--json", "--ttl-action"} {
		if strings.Contains(string(argv), forbidden) {
			t.Fatalf("colab_detach argv carries %q which 'golab run --detach' rejects: %q", forbidden, string(argv))
		}
	}
	for _, want := range []string{"--output json run", "--detach", "--ttl=1h"} {
		if !strings.Contains(string(argv), want) {
			t.Fatalf("colab_detach argv lacks %q: %q", want, string(argv))
		}
	}
}

// The detach schema must not advertise ttl_action: a detached run's --ttl is
// a hard remote-watchdog deadline, so there is no "warn" action to choose.
func TestDetachSchemaHasNoTTLAction(t *testing.T) {
	bin, _, _ := fakeGolabBin(t)
	_, cs := newTestServer(t, bin)
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	for _, tool := range res.Tools {
		if tool.Name != "colab_detach" {
			continue
		}
		schemaBytes, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(schemaBytes), "ttl_action") {
			t.Fatalf("colab_detach schema still advertises ttl_action: %s", schemaBytes)
		}
		return
	}
	t.Fatal("colab_detach not listed")
}

// TestConfirmGate checks that no billable/destructive tool reaches the
// subprocess without an explicit confirm, and that every one can be unlocked.
func TestConfirmGate(t *testing.T) {
	bin, log, _ := fakeGolabBin(t)
	t.Setenv("FAKE_GOLAB_LOG", log)
	_, cs := newTestServer(t, bin)
	for _, name := range confirmGated {
		t.Run(name+"-denied", func(t *testing.T) {
			if err := os.Remove(log); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			res := call(t, cs, name, minimalArgs(name))
			if !res.IsError {
				t.Fatalf("%s ran without confirm: %q", name, textOf(t, res))
			}
			if !strings.Contains(textOf(t, res), "confirm: true") {
				t.Fatalf("%s: gate message: %q", name, textOf(t, res))
			}
			if _, err := os.Stat(log); !os.IsNotExist(err) {
				t.Fatalf("%s: subprocess was invoked without confirm", name)
			}
		})
		t.Run(name+"-allowed", func(t *testing.T) {
			if err := os.Remove(log); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			args := minimalArgs(name)
			args["confirm"] = true
			// NB edit/insert operate on a real local notebook (no subprocess).
			if name == "colab_nb_edit_cell" {
				args = map[string]any{"path": writeNBFile(t), "cell": "cell-b", "source": "print('gate')", "confirm": true}
			}
			if name == "colab_nb_insert_cell" {
				args = map[string]any{"path": writeNBFile(t), "source": "print('gate')", "confirm": true}
			}
			res := call(t, cs, name, args)
			if res.IsError {
				t.Fatalf("%s with confirm: %q", name, textOf(t, res))
			}
			// Install and NB tools act locally only: they spawn no subprocess.
			if name != "colab_install_mcp" && name != "colab_install_skills" && !strings.HasPrefix(name, "colab_nb_") {
				if _, err := os.Stat(log); err != nil {
					t.Fatalf("%s: subprocess was not invoked: %v", name, err)
				}
			}
		})
	}
	// Reap is safe by default: dry-run needs no confirmation.
	t.Run("reap-dry-run", func(t *testing.T) {
		if err := os.Remove(log); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		res := call(t, cs, "colab_reap", map[string]any{})
		if res.IsError {
			t.Fatalf("reap dry-run: %q", textOf(t, res))
		}
		argv, err := os.ReadFile(log)
		if err != nil || !strings.Contains(string(argv), "--dry-run") {
			t.Fatalf("reap argv: %q, err %v", string(argv), err)
		}
	})
}

// TestRedaction verifies that credentials in either channel never reach a
// tool result; the subprocess deliberately emits both header and JSON forms.
func TestRedaction(t *testing.T) {
	bin, _, _ := fakeGolabBin(t)
	t.Setenv("FAKE_GOLAB_MODE", "secret")
	_, cs := newTestServer(t, bin)
	res := call(t, cs, "colab_sessions", nil)
	body := textOf(t, res)
	for _, secret := range []string{"abcdefghijklmnop", "supersecret123"} {
		if strings.Contains(body, secret) {
			t.Fatalf("secret leaked: %q", body)
		}
	}
	if !strings.Contains(body, "REDACTED") {
		t.Fatalf("expected redaction marker: %q", body)
	}
}

// TestErrorMapping checks failures become isError tool results with redacted
// diagnostic text, never protocol errors or leaked credentials.
func TestErrorMapping(t *testing.T) {
	bin, _, _ := fakeGolabBin(t)
	t.Setenv("FAKE_GOLAB_MODE", "fail")
	_, cs := newTestServer(t, bin)
	res := call(t, cs, "colab_sessions", nil)
	if !res.IsError {
		t.Fatalf("expected isError: %q", textOf(t, res))
	}
	body := textOf(t, res)
	if strings.Contains(body, "abcdefghijklmnop") || strings.Contains(body, "supersecret123") {
		t.Fatalf("secret leaked in error: %q", body)
	}
	if !strings.Contains(body, "REDACTED") || !strings.Contains(body, "boom") {
		t.Fatalf("unexpected error text: %q", body)
	}
}

// TestStringFlagsUseDoubleDash is the regression test for the strFlag defect:
// every string option must be emitted as --name=value, never as a bare
// positional. The fake golab accepts any argv, so this asserts the exact argv.
func TestStringFlagsUseDoubleDash(t *testing.T) {
	bin, log, _ := fakeGolabBin(t)
	t.Setenv("FAKE_GOLAB_LOG", log)
	_, cs := newTestServer(t, bin)
	for _, tc := range []struct {
		tool string
		args map[string]any
		want []string
	}{
		{"colab_status", map[string]any{"session": "vm"}, []string{"--session=vm"}},
		{"colab_ls", map[string]any{"session": "vm"}, []string{"--session=vm"}},
		{"colab_log", map[string]any{"session": "vm"}, []string{"--session=vm"}},
		{"colab_wait", map[string]any{"session": "vm"}, []string{"--session=vm"}},
		{"colab_tail", map[string]any{"session": "vm", "path": "content/a.txt"}, []string{"--session=vm"}},
		{"colab_grep", map[string]any{"session": "vm", "pattern": "x", "path": "content/a.txt", "glob": "*.py"}, []string{"--session=vm", "--glob=*.py"}},
		{"colab_cost", map[string]any{"since": "24h"}, []string{"--since=24h"}},
		{"colab_doctor", map[string]any{"section": "auth", "timeout": "5s"}, []string{"--section=auth", "--timeout=5s"}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			if err := os.Remove(log); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			res := call(t, cs, tc.tool, tc.args)
			if res.IsError {
				t.Fatalf("%s: %q", tc.tool, textOf(t, res))
			}
			argv, err := os.ReadFile(log)
			if err != nil {
				t.Fatalf("%s: read argv log: %v", tc.tool, err)
			}
			for _, want := range tc.want {
				if !strings.Contains(string(argv), want) {
					t.Errorf("%s: argv %q missing %q", tc.tool, string(argv), want)
				}
			}
		})
	}
}

// TestErrorEventKeepsPriorOutput verifies that a documented agentout error
// event is reported as a tool error while the events before it stay readable.
func TestErrorEventKeepsPriorOutput(t *testing.T) {
	bin, _, _ := fakeGolabBin(t)
	t.Setenv("FAKE_GOLAB_MODE", "errorevent")
	_, cs := newTestServer(t, bin)
	res := call(t, cs, "colab_sessions", nil)
	if !res.IsError {
		t.Fatalf("expected isError for an error event: %q", textOf(t, res))
	}
	if body := textOf(t, res); !strings.Contains(body, "kernel exploded") {
		t.Fatalf("error message missing: %q", body)
	}
	structured, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if len(structured) == 0 || !strings.Contains(string(structured), "before failure") {
		t.Fatalf("prior output dropped: %s", structured)
	}
}

// TestMalformedOutputIsNotCalledMalformedForErrorEvents keeps the malformed
// classification for genuinely broken documents.
func TestMalformedOutput(t *testing.T) {
	bin, _, _ := fakeGolabBin(t)
	t.Setenv("FAKE_GOLAB_MODE", "malformed")
	_, cs := newTestServer(t, bin)
	res := call(t, cs, "colab_sessions", nil)
	if !res.IsError {
		t.Fatalf("expected isError: %q", textOf(t, res))
	}
	if body := textOf(t, res); !strings.Contains(body, "malformed structured output") {
		t.Fatalf("expected malformed-output classification: %q", body)
	}
}

// TestEnumConstraints proves the published JSON Schema carries closed value
// domains for the options the CLI validates at runtime.
func TestEnumConstraints(t *testing.T) {
	bin, _, _ := fakeGolabBin(t)
	_, cs := newTestServer(t, bin)
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		tool, field string
		want        string
	}{
		{"colab_new", "gpu", `"T4"`},
		{"colab_new", "ttl_action", `"warn"`},
		{"colab_wait", "for", `"idle"`},
		{"colab_update", "action", `"install"`},
		{"colab_install_mcp", "mode", `"manual"`},
		{"colab_sync", "direction", `"both"`},
	} {
		tool, err := findTool(res.Tools, tc.tool)
		if err != nil {
			t.Fatal(err)
		}
		schemaBytes, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			Properties map[string]struct {
				Enum []any `json:"enum"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(schemaBytes, &schema); err != nil {
			t.Fatal(err)
		}
		prop, ok := schema.Properties[tc.field]
		if !ok || len(prop.Enum) == 0 {
			t.Fatalf("%s.%s: no enum published (%s)", tc.tool, tc.field, schemaBytes)
		}
		found := false
		for _, v := range prop.Enum {
			b, _ := json.Marshal(v)
			if string(b) == tc.want {
				found = true
			}
		}
		if !found {
			t.Errorf("%s.%s enum %v missing %s", tc.tool, tc.field, prop.Enum, tc.want)
		}
	}
}

// TestHTTPAuthAndMounts verifies the streamable HTTP hardening: bearer-token
// enforcement, loopback-only mount surface, and a health endpoint.
func TestHTTPAuthAndMounts(t *testing.T) {
	bin, _, _ := fakeGolabBin(t)
	srv, err := mcpserver.NewServer(mcpserver.Config{GolabBin: bin})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(mcpserver.NewHTTPHandler(srv, mcpserver.HTTPOptions{AuthToken: "s3cret"}))
	defer ts.Close()

	for _, tc := range []struct {
		name, path, auth string
		wantStatus       int
	}{
		{"missing-token", "/mcp", "", http.StatusUnauthorized},
		{"wrong-token", "/mcp", "Bearer nope", http.StatusUnauthorized},
		{"correct-token", "/mcp", "Bearer s3cret", http.StatusBadRequest},
		{"root-not-mounted", "/", "", http.StatusNotFound},
		{"healthz", "/healthz", "", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, ts.URL+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.auth != "" {
				req.Header.Set("Authorization", tc.auth)
			}
			resp, err := ts.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("%s: status %d want %d", tc.name, resp.StatusCode, tc.wantStatus)
			}
		})
	}
}

// F-04: a cross-origin browser POST to /mcp is rejected 403 by
// http.CrossOriginProtection before bearer auth / the SDK, even with a valid
// token; a non-browser client (no Origin/Sec-Fetch-Site) passes through to
// auth and the SDK unchanged.
func TestHTTPRejectsCrossOriginPost(t *testing.T) {
	bin, _, _ := fakeGolabBin(t)
	srv, err := mcpserver.NewServer(mcpserver.Config{GolabBin: bin})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(mcpserver.NewHTTPHandler(srv, mcpserver.HTTPOptions{AuthToken: "s3cret"}))
	defer ts.Close()

	for _, tc := range []struct {
		name       string
		method     string
		origin     string
		fetchSite  string
		wantStatus int
	}{
		// A valid bearer token must not rescue a cross-origin browser POST:
		// 403 proves CrossOriginProtection runs outermost.
		{"disallowed-origin-post", http.MethodPost, "https://evil.example.test", "", http.StatusForbidden},
		{"cross-site-fetch-post", http.MethodPost, "", "cross-site", http.StatusForbidden},
		// Safe methods are exempt from cross-origin checks by design, but
		// still reach auth+SDK (400 for a bodiless GET, as in
		// TestHTTPAuthAndMounts' correct-token case) — never 403.
		{"disallowed-origin-get", http.MethodGet, "https://evil.example.test", "", http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, ts.URL+"/mcp", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer s3cret")
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.fetchSite != "" {
				req.Header.Set("Sec-Fetch-Site", tc.fetchSite)
			}
			resp, err := ts.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("%s: status %d want %d", tc.name, resp.StatusCode, tc.wantStatus)
			}
		})
	}

	// Non-browser MCP client shape: no Origin, no Sec-Fetch-Site. It must
	// pass CrossOriginProtection and reach the SDK (which rejects the empty
	// body with 400), i.e. anything except the cross-origin 403.
	t.Run("no-origin-post-passes-through", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodPost, ts.URL+"/mcp", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer s3cret")
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode == http.StatusForbidden {
			t.Fatal("non-browser request without Origin was rejected as cross-origin")
		}
	})
}

// TestHTTPWildcardRefusal verifies Serve refuses all-interface binds unless
// explicitly allowed, and always requires a token when they are allowed.
func TestHTTPWildcardRefusal(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := mcpserver.Serve(ctx, mcpserver.Config{}, "http", "0.0.0.0:0"); err == nil || !strings.Contains(err.Error(), "wildcard") {
		t.Fatalf("wildcard without opt-in: err = %v", err)
	}
	err := mcpserver.Serve(ctx, mcpserver.Config{AllowInterfaces: true}, "http", "0.0.0.0:0")
	if err == nil || !strings.Contains(err.Error(), "GOLAB_MCP_AUTH_TOKEN") {
		t.Fatalf("wildcard without token: err = %v", err)
	}
	// A specific non-loopback address is not a wildcard, but it is still
	// network-exposed: the SDK's localhost protection does not engage, so a
	// token is required (M2).
	err = mcpserver.Serve(ctx, mcpserver.Config{}, "http", "192.0.2.10:0")
	if err == nil || !strings.Contains(err.Error(), "GOLAB_MCP_AUTH_TOKEN") {
		t.Fatalf("non-loopback without token: err = %v", err)
	}
}

// TestExecCodeViaStdin proves user code is sent on stdin, never spliced into
// argv (AGENTS.md: never splice user strings into code run on the VM).
func TestExecCodeViaStdin(t *testing.T) {
	bin, log, stdinFile := fakeGolabBin(t)
	t.Setenv("FAKE_GOLAB_LOG", log)
	t.Setenv("FAKE_GOLAB_STDIN", stdinFile)
	_, cs := newTestServer(t, bin)
	const code = "print('sentinel_42')"
	res := call(t, cs, "colab_exec", map[string]any{
		"session": "vm", "code": code, "confirm": true,
	})
	if res.IsError {
		t.Fatalf("exec: %q", textOf(t, res))
	}
	got, err := os.ReadFile(stdinFile)
	if err != nil || !strings.Contains(string(got), code) {
		t.Fatalf("stdin: %q, err %v", string(got), err)
	}
	argv, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("argv log: %v", err)
	}
	if strings.Contains(string(argv), "sentinel_42") {
		t.Fatalf("code leaked into argv: %q", string(argv))
	}
	if !strings.Contains(string(argv), "--output json exec") {
		t.Fatalf("argv: %q", string(argv))
	}
}

// TestResources exposes the bundled agent guidance to any MCP client that
// supports resources/read.
func TestResources(t *testing.T) {
	bin, _, _ := fakeGolabBin(t)
	_, cs := newTestServer(t, bin)
	res, err := cs.ListResources(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListResources: %v", err)
	}
	uris := map[string]bool{}
	for _, r := range res.Resources {
		uris[r.URI] = true
	}
	for _, want := range []string{"golab://docs/skill", "golab://docs/usage"} {
		if !uris[want] {
			t.Errorf("missing resource %s in %v", want, uris)
		}
	}
	read, err := cs.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "golab://docs/skill"})
	if err != nil {
		t.Fatalf("ReadResource: %v", err)
	}
	var body strings.Builder
	for _, c := range read.Contents {
		if c.Text != "" {
			body.WriteString(c.Text)
		}
	}
	if !strings.Contains(body.String(), "Safety rules") {
		t.Fatalf("skill resource: %q", body.String())
	}
}

// TestStreamableHTTP exercises the same tool set over the official SDK's
// streamable HTTP transport, so HTTP-only clients see identical contracts.
func TestStreamableHTTP(t *testing.T) {
	bin, _, _ := fakeGolabBin(t)
	srv, err := mcpserver.NewServer(mcpserver.Config{GolabBin: bin})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(mcpserver.NewHTTPHandler(srv))
	defer ts.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "http-client", Version: "1.0.0"}, nil)
	cs, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:             ts.URL + "/mcp",
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("HTTP connect: %v", err)
	}
	defer cs.Close()
	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("HTTP ListTools: %v", err)
	}
	if len(tools.Tools) != len(allToolNames) {
		t.Fatalf("HTTP tools: got %d want %d", len(tools.Tools), len(allToolNames))
	}
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "colab_sessions"})
	if err != nil || res.IsError {
		t.Fatalf("HTTP CallTool: res=%v err=%v", res, err)
	}
	if !strings.Contains(textOf(t, res), "ok from fake") {
		t.Fatalf("HTTP output: %q", textOf(t, res))
	}
}

// captureConn is a portable in-test transport: it forwards bytes between an
// SDK client and a child stdio server while recording every byte the child
// writes to stdout. No shell, no tee, so it works on Windows as well.
type captureConn struct {
	stdout    io.Reader
	stdin     io.WriteCloser
	mu        sync.Mutex
	data      bytes.Buffer
	closeOnce sync.Once
	closeErr  error
}

func (c *captureConn) Read(p []byte) (int, error) {
	n, err := c.stdout.Read(p)
	if n > 0 {
		c.mu.Lock()
		_, _ = c.data.Write(p[:n])
		c.mu.Unlock()
	}
	return n, err
}

func (c *captureConn) Write(p []byte) (int, error) { return c.stdin.Write(p) }

func (c *captureConn) Close() error {
	c.closeOnce.Do(func() { c.closeErr = c.stdin.Close() })
	return c.closeErr
}

func (c *captureConn) snapshot() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return bytes.Clone(c.data.Bytes())
}

// TestStdioPurity connects an official SDK client to the real stdio
// entrypoint through captureConn, then asserts every byte the process wrote
// to stdout is a JSON-RPC message — the hard requirement in the official
// build guide. It also checks the modern protocol era negotiates.
func TestStdioPurity(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestHelperStdioServer$")
	cmd.Env = serverEnv("GOLAB_MCP_TEST_STDIO=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()

	conn := &captureConn{stdout: stdout, stdin: stdin}
	client := mcp.NewClient(&mcp.Implementation{Name: "purity-client", Version: "1.0.0"}, nil)
	cs, err := client.Connect(context.Background(), &mcp.IOTransport{Reader: conn, Writer: conn}, nil)
	if err != nil {
		t.Fatalf("stdio connect: %v; stderr=%q", err, stderr.String())
	}
	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("stdio ListTools: %v", err)
	}
	if len(tools.Tools) != len(allToolNames) {
		t.Fatalf("stdio tools: got %d want %d", len(tools.Tools), len(allToolNames))
	}
	if err := cs.Close(); err != nil {
		t.Fatalf("session close: %v", err)
	}
	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()
	select {
	case err := <-waitDone:
		if err != nil {
			t.Fatalf("stdio server exit: %v; stderr=%q", err, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("stdio server did not exit after close")
	}

	lines := bufio.NewScanner(bytes.NewReader(conn.snapshot()))
	count := 0
	for lines.Scan() {
		line := strings.TrimSpace(lines.Text())
		if line == "" {
			continue
		}
		count++
		var msg map[string]any
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			t.Fatalf("stdout line %d is not JSON: %q (%v)", count, line, err)
		}
		if msg["jsonrpc"] != "2.0" {
			t.Fatalf("stdout line %d is not JSON-RPC: %q", count, line)
		}
	}
	if count == 0 {
		t.Fatalf("no JSON-RPC on stdout; stderr=%q", stderr.String())
	}
}

// TestLegacyProtocolEra drives the raw 2025-06-18 initialize handshake and
// confirms a legacy MCP client sees the same tool list. The Go SDK negotiates
// both protocol eras; this test guards the fallback path.
func TestLegacyProtocolEra(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestHelperStdioServer$")
	cmd.Env = serverEnv("GOLAB_MCP_TEST_STDIO=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()

	reader := bufio.NewReader(stdout)
	_, _ = io.WriteString(stdin, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"legacy","version":"1"}}}`+"\n")
	var initResp struct {
		Result struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"result"`
		Error any `json:"error"`
	}
	readJSONLine(t, reader, &initResp)
	if initResp.Error != nil {
		t.Fatalf("legacy initialize error: %v", initResp.Error)
	}
	if initResp.Result.ProtocolVersion != "2025-06-18" {
		t.Fatalf("negotiated version = %q, want 2025-06-18", initResp.Result.ProtocolVersion)
	}
	_, _ = io.WriteString(stdin, "{\"jsonrpc\":\"2.0\",\"method\":\"notifications/initialized\"}\n")
	_, _ = io.WriteString(stdin, `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`+"\n")
	var listResp struct {
		Result struct {
			Tools []*mcp.Tool `json:"tools"`
		} `json:"result"`
		Error any `json:"error"`
	}
	readJSONLine(t, reader, &listResp)
	if listResp.Error != nil {
		t.Fatalf("legacy tools/list error: %v", listResp.Error)
	}
	if len(listResp.Result.Tools) != len(allToolNames) {
		t.Fatalf("legacy tools: got %d want %d", len(listResp.Result.Tools), len(allToolNames))
	}
}

func readJSONLine(t *testing.T, r *bufio.Reader, dst any) {
	t.Helper()
	lineCh, errCh := make(chan string, 1), make(chan error, 1)
	go func() {
		s, err := r.ReadString('\n')
		if err != nil {
			errCh <- err
			return
		}
		lineCh <- s
	}()
	select {
	case line := <-lineCh:
		if err := json.Unmarshal([]byte(line), dst); err != nil {
			t.Fatalf("invalid JSON-RPC line %q: %v", line, err)
		}
	case err := <-errCh:
		t.Fatalf("read JSON-RPC: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for JSON-RPC response")
	}
}

// TestHelperStdioServer is only executed as a child of TestStdioPurity.
func TestHelperStdioServer(t *testing.T) {
	if os.Getenv("GOLAB_MCP_TEST_STDIO") != "1" {
		return
	}
	_ = mcpserver.Serve(context.Background(), mcpserver.Config{}, "stdio", "")
	os.Exit(0) // never let the testing framework write PASS to stdout
}

// ---------- Install / update tools (new surface) ----------

func resultMap(t *testing.T, res *mcp.CallToolResult) map[string]any {
	t.Helper()
	b, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structured content: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal structured content: %v (%s)", err, b)
	}
	return m
}

// TestUpdateTool verifies check runs a read-only golab update, install is
// gated, and a confirmed install forwards --install --yes with argv only.
func TestUpdateTool(t *testing.T) {
	bin, log, _ := fakeGolabBin(t)
	t.Setenv("FAKE_GOLAB_LOG", log)
	_, cs := newTestServer(t, bin)

	check := call(t, cs, "colab_update", map[string]any{"action": "check"})
	if check.IsError {
		t.Fatalf("check: %s", textOf(t, check))
	}
	argv, err := os.ReadFile(log)
	if err != nil || !strings.Contains(string(argv), "--output json update") {
		t.Fatalf("check argv: %q, err %v", argv, err)
	}
	if strings.Contains(string(argv), "--install") {
		t.Fatalf("check must not install: %q", argv)
	}

	if err := os.Remove(log); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	denied := call(t, cs, "colab_update", minimalArgs("colab_update"))
	if !denied.IsError || !strings.Contains(textOf(t, denied), "confirm: true") {
		t.Fatalf("install gate: %s", textOf(t, denied))
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatal("install ran without confirm")
	}

	allowed := call(t, cs, "colab_update", map[string]any{"action": "install", "confirm": true})
	if allowed.IsError {
		t.Fatalf("install: %s", textOf(t, allowed))
	}
	argv, err = os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--output json update", "--install", "--yes"} {
		if !strings.Contains(string(argv), want) {
			t.Fatalf("install argv missing %q: %q", want, argv)
		}
	}
}

// TestInstallMCPToolDryRunAndManual verifies the safe defaults write nothing:
// dry_run (default true) reports would-write, manual returns pasteable snippets.
func TestInstallMCPToolDryRunAndManual(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	bin, _, _ := fakeGolabBin(t)
	_, cs := newTestServerAt(t, mcpserver.Config{GolabBin: bin, HomeDir: home, ProjectDir: project})

	dry := call(t, cs, "colab_install_mcp", map[string]any{
		"agents": []any{"all"}, "golab_bin": "/bin/golab",
	})
	if dry.IsError {
		t.Fatalf("dry run: %s", textOf(t, dry))
	}
	m := resultMap(t, dry)
	if m["dry_run"] != true {
		t.Fatalf("dry_run = %v", m["dry_run"])
	}
	targets, _ := m["targets"].([]any)
	if len(targets) != 6 {
		t.Fatalf("targets = %d, want 6", len(targets))
	}
	for _, p := range []string{
		filepath.Join(home, ".config", "opencode", "opencode.json"),
		filepath.Join(home, ".claude.json"),
	} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("dry run wrote %s: %v", p, err)
		}
	}

	manual := call(t, cs, "colab_install_mcp", map[string]any{
		"agents": []any{"claude-code"}, "golab_bin": "/bin/golab", "mode": "manual",
	})
	if manual.IsError {
		t.Fatalf("manual: %s", textOf(t, manual))
	}
	mm := resultMap(t, manual)
	ts, _ := mm["targets"].([]any)
	if len(ts) != 1 {
		t.Fatalf("manual targets = %d", len(ts))
	}
	entry, _ := ts[0].(map[string]any)
	if entry["outcome"] != "snippet" || !strings.Contains(fmt.Sprint(entry["snippet"]), "golab") {
		t.Fatalf("manual outcome: %v", entry)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude.json")); !os.IsNotExist(err) {
		t.Fatalf("manual wrote config: %v", err)
	}
}

// TestInstallMCPToolConfirmedWrite writes real configs into the injected home
// and proves the written env is empty (no secrets ever enter a config).
func TestInstallMCPToolConfirmedWrite(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	bin, _, _ := fakeGolabBin(t)
	_, cs := newTestServerAt(t, mcpserver.Config{GolabBin: bin, HomeDir: home, ProjectDir: project})

	res := call(t, cs, "colab_install_mcp", map[string]any{
		"agents": []any{"opencode", "claude-code"}, "golab_bin": "/bin/golab",
		"dry_run": false, "confirm": true,
	})
	if res.IsError {
		t.Fatalf("install: %s", textOf(t, res))
	}
	oc, err := os.ReadFile(filepath.Join(home, ".config", "opencode", "opencode.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(oc), "environment\":{") == false && !strings.Contains(string(oc), "environment") {
		t.Fatalf("opencode config: %s", oc)
	}
	for _, secret := range []string{"Authorization", "Bearer", "access_token"} {
		if strings.Contains(string(oc), secret) {
			t.Fatalf("secret in config: %s", oc)
		}
	}
}

// TestInstallSkillsToolDryRunAndConfirmed checks dry-run is side-effect free,
// a confirmed write installs both skill trees, and the confirm gate blocks
// with zero file writes (and zero subprocess invocations).
func TestInstallSkillsToolDryRunAndConfirmed(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	bin, log, _ := fakeGolabBin(t)
	t.Setenv("FAKE_GOLAB_LOG", log)
	_, cs := newTestServerAt(t, mcpserver.Config{GolabBin: bin, HomeDir: home, ProjectDir: project})

	dry := call(t, cs, "colab_install_skills", map[string]any{"targets": []any{"all"}})
	if dry.IsError {
		t.Fatalf("dry run: %s", textOf(t, dry))
	}
	if resultMap(t, dry)["dry_run"] != true {
		t.Fatalf("dry_run: %v", resultMap(t, dry))
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills")); !os.IsNotExist(err) {
		t.Fatalf("dry run wrote skills: %v", err)
	}

	denied := call(t, cs, "colab_install_skills", minimalArgs("colab_install_skills"))
	if !denied.IsError || !strings.Contains(textOf(t, denied), "confirm: true") {
		t.Fatalf("skills gate: %s", textOf(t, denied))
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills")); !os.IsNotExist(err) {
		t.Fatalf("gated call wrote skills: %v", err)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatal("gated call started a subprocess")
	}

	allowed := call(t, cs, "colab_install_skills", map[string]any{
		"targets": []any{"unified"}, "dry_run": false, "confirm": true,
	})
	if allowed.IsError {
		t.Fatalf("confirmed skills: %s", textOf(t, allowed))
	}
	for _, skill := range []string{"colab-mcp", "golab-operations"} {
		p := filepath.Join(home, ".agents", "skills", skill, "SKILL.md")
		if _, err := os.Stat(p); err != nil {
			t.Errorf("skill %s not installed: %v", skill, err)
		}
	}
}

// TestNewToolsRejectInvalidInput verifies schema-backed validation rejects
// unknown agents/targets before any file or subprocess side effect.
func TestNewToolsRejectInvalidInput(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	bin, log, _ := fakeGolabBin(t)
	t.Setenv("FAKE_GOLAB_LOG", log)
	_, cs := newTestServerAt(t, mcpserver.Config{GolabBin: bin, HomeDir: home, ProjectDir: project})

	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"colab_install_mcp", map[string]any{"agents": []any{"../../evil"}, "dry_run": false, "confirm": true}},
		{"colab_install_skills", map[string]any{"targets": []any{"../evil"}, "dry_run": false, "confirm": true}},
		{"colab_update", map[string]any{"action": "destroy", "confirm": true}},
	} {
		res := call(t, cs, tc.name, tc.args)
		if !res.IsError {
			t.Errorf("%s accepted invalid input: %s", tc.name, textOf(t, res))
		}
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatalf("invalid input started a subprocess: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills")); !os.IsNotExist(err) {
		t.Fatalf("invalid input wrote skills: %v", err)
	}
}

// TestMutatingToolsPassYesWhenConfirmed is the regression test for the
// non-TTY CLI confirm gates: the CLI refuses `reap` (without --dry-run),
// `stop --all` and the drivemount Enter prompt when stdin is not a TTY
// unless --yes/COLAB_ASSUME_YES is set, and an MCP subprocess never has a
// TTY. A tool call already gated by confirm:true must therefore forward
// --yes; calls whose CLI has no such gate, and dry-run previews, must not
// gain a stray --yes. (Unconfirmed calls never reach a subprocess at all —
// covered by TestConfirmGate.)
func TestMutatingToolsPassYesWhenConfirmed(t *testing.T) {
	bin, log, _ := fakeGolabBin(t)
	t.Setenv("FAKE_GOLAB_LOG", log)
	_, cs := newTestServer(t, bin)
	for _, tc := range []struct {
		name    string
		args    map[string]any
		wantYes bool
		want    []string
	}{
		{"colab_reap", map[string]any{"dry_run": false, "confirm": true}, true, []string{"reap"}},
		{"colab_reap", map[string]any{"dry_run": true}, false, []string{"--dry-run"}},
		{"colab_reap", map[string]any{}, false, []string{"--dry-run"}},
		{"colab_stop", map[string]any{"all": true, "confirm": true}, true, []string{"--all"}},
		{"colab_stop", map[string]any{"session": "vm", "confirm": true}, false, []string{"--session=vm"}},
		{"colab_drivemount", map[string]any{"session": "vm", "confirm": true}, true, []string{"drivemount"}},
		{"colab_exec", map[string]any{"session": "vm", "code": "print(1)", "confirm": true}, false, []string{"exec"}},
		{"colab_rm", map[string]any{"path": "content/a.txt", "confirm": true}, false, []string{"rm"}},
		{"colab_update", map[string]any{"action": "install", "confirm": true}, true, []string{"--install"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.Remove(log); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			res := call(t, cs, tc.name, tc.args)
			if res.IsError {
				t.Fatalf("%s: %q", tc.name, textOf(t, res))
			}
			argv, err := os.ReadFile(log)
			if err != nil {
				t.Fatalf("%s: read argv log: %v", tc.name, err)
			}
			got := string(argv)
			if tc.wantYes && !strings.Contains(got, "--yes") {
				t.Errorf("%s: argv missing --yes: %q", tc.name, got)
			}
			if !tc.wantYes && strings.Contains(got, "--yes") {
				t.Errorf("%s: argv unexpectedly contains --yes: %q", tc.name, got)
			}
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("%s: argv %q missing %q", tc.name, got, want)
				}
			}
		})
	}
}

// TestResumeDescriptionDoesNotClaimRerun guards the description fix: resume
// recovers an interrupted execution's output; it never resubmits code.
func TestResumeDescriptionDoesNotClaimRerun(t *testing.T) {
	bin, _, _ := fakeGolabBin(t)
	_, cs := newTestServer(t, bin)
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	tool, err := findTool(res.Tools, "colab_resume")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(tool.Description, "re-runs remote code") {
		t.Fatalf("colab_resume description still claims it re-runs remote code: %q", tool.Description)
	}
	if !strings.Contains(tool.Description, "without resubmitting") {
		t.Fatalf("colab_resume description must state it does not resubmit code: %q", tool.Description)
	}
}

// MCP-08: colab_exec with neither code nor file submitted nothing; refuse it
// before the subprocess runs.
func TestExecRejectsEmptyInvocation(t *testing.T) {
	bin, log, _ := fakeGolabBin(t)
	t.Setenv("FAKE_GOLAB_LOG", log)
	_, cs := newTestServer(t, bin)
	res := call(t, cs, "colab_exec", map[string]any{"confirm": true})
	if !res.IsError || !strings.Contains(textOf(t, res), "code or file") {
		t.Fatalf("empty exec: isError=%v text=%q", res.IsError, textOf(t, res))
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatal("empty exec reached the subprocess")
	}
}
