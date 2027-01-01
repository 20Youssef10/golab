package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/20Youssef10/golab/internal/agentout"
	"github.com/20Youssef10/golab/internal/logx"
)

// Limits keep a single tool result bounded without dropping the beginning of
// a diagnostic, which is where the actionable part normally lives.
const (
	maxOutputRunes = 64 << 10
	maxDiagRunes   = 4 << 10
)

// invocation is a pre-validated argv fragment. Values are always separate
// argv elements ("--flag=value" or a positional after "--"); no shell is
// involved and no user string is ever spliced into code executed on a VM.
type invocation struct {
	command    string
	flags      []string
	positional []string
	stdin      string
}

// AgentError is a semantic failure reported by the CLI as an agentout
// "error" event. It is distinct from a malformed document: the events that
// preceded it remain available in ToolOutput.Output so an agent can read the
// diagnostics that led to the failure instead of retrying blindly.
type AgentError struct {
	Tool     string
	Text     string
	ExitCode int
}

func (e *AgentError) Error() string {
	if e.Text == "" {
		return fmt.Sprintf("golab %s: error event", e.Tool)
	}
	return fmt.Sprintf("golab %s: %s", e.Tool, e.Text)
}

// ToolOutput is the typed, structured result shared by every tool. It never
// contains the raw argv (which could carry a secret name) — only the tool
// name, the exit status and redacted text from the two subprocess channels.
type ToolOutput struct {
	Command     string `json:"command" jsonschema:"the MCP tool name that was executed"`
	ExitCode    int    `json:"exit_code" jsonschema:"exit status of the golab subprocess; zero on success"`
	Output      string `json:"output" jsonschema:"redacted text emitted by golab on stdout"`
	Diagnostics string `json:"diagnostics,omitempty" jsonschema:"redacted [colab] diagnostics emitted on stderr"`
}

// Runner executes the golab binary as a short-lived subprocess. It deliberately
// does not import internal/cli: architecture requires that only cmd/golab does.
type Runner struct {
	bin string
}

// NewRunner returns a runner for bin. An empty bin defaults to "golab" looked
// up on PATH at call time, so listing tools works without golab installed.
func NewRunner(bin string) *Runner {
	if strings.TrimSpace(bin) == "" {
		bin = "golab"
	}
	return &Runner{bin: bin}
}

func (r *Runner) resolve() (string, error) {
	path, err := exec.LookPath(r.bin)
	if err != nil {
		return "", fmt.Errorf("golab executable %q not found: %w", r.bin, err)
	}
	return path, nil
}

// subprocessEnv returns this process's environment for the golab child
// process (item F): everything passes through — the child needs the usual
// auth/config variables — except GOLAB_MCP_AUTH_TOKEN, the MCP server's
// OWN bearer token. The child is the plain golab CLI; it has no use for
// the MCP transport credential, and handing it over would let any
// env-echoing behaviour in the child (or a substituted binary) disclose
// the token that protects this server. Key matching is case-insensitive
// so the scrub also holds on Windows, where env keys fold case.
func subprocessEnv() []string {
	env := os.Environ()
	out := make([]string, 0, len(env))
	for _, kv := range env {
		key, _, _ := strings.Cut(kv, "=")
		if strings.EqualFold(key, "GOLAB_MCP_AUTH_TOKEN") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func (r *Runner) buildCmd(ctx context.Context, bin string, inv invocation, outputFormat string) *exec.Cmd {
	argv := make([]string, 0, 2+len(inv.flags)+len(inv.positional)+2)
	argv = append(argv, "--output", outputFormat, inv.command)
	argv = append(argv, inv.flags...)
	if len(inv.positional) > 0 {
		argv = append(argv, "--")
		argv = append(argv, inv.positional...)
	}
	cmd := exec.CommandContext(ctx, bin, argv...)
	cmd.Env = subprocessEnv() // pass auth/credentials through; never dump them
	if inv.stdin != "" {
		cmd.Stdin = strings.NewReader(inv.stdin)
	}
	cmd.WaitDelay = 2 * time.Second // do not hang on pipes after context kill
	return cmd
}

// finishRun applies the shared result/error classification for both the
// buffered and streaming paths.
func finishRun(ctx context.Context, tool string, out ToolOutput, diagnostics string, runErr error, text string, eventErr error) (ToolOutput, error) {
	out.Diagnostics = diagnostics
	if eventErr != nil {
		var parseErr *malformedOutputError
		if errors.As(eventErr, &parseErr) {
			return out, fmt.Errorf("golab %s: malformed structured output: %w", tool, parseErr)
		}
	}
	out.Output = truncate(text, maxOutputRunes)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return out, fmt.Errorf("golab %s: cancelled: %w", tool, ctxErr)
	}
	code := 0
	if runErr != nil {
		code = 1
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			code = ee.ExitCode()
		}
	}
	out.ExitCode = code
	// A documented "error" event is a real tool failure, not malformed output:
	// surface it with the events that preceded it still attached.
	if eventErr != nil {
		var ae *AgentError
		if errors.As(eventErr, &ae) {
			ae.Tool = tool
			ae.ExitCode = code
			return out, ae
		}
		return out, eventErr
	}
	if runErr == nil {
		return out, nil
	}
	msg := strings.TrimSpace(diagnostics)
	if msg == "" {
		msg = strings.TrimSpace(out.Output)
	}
	if msg == "" {
		msg = runErr.Error()
	}
	return out, fmt.Errorf("golab %s exited with status %d: %s", tool, code, truncate(msg, maxDiagRunes))
}

// Run invokes the CLI (buffered --output json) and converts its agentout
// document into a typed result. The subprocess never inherits this
// process's stdout: in stdio MCP mode that stream is the JSON-RPC channel
// and any stray byte would corrupt the session.
func (r *Runner) Run(ctx context.Context, tool string, inv invocation) (ToolOutput, error) {
	out := ToolOutput{Command: tool}
	bin, err := r.resolve()
	if err != nil {
		return out, err
	}
	if err := validateInvocation(inv); err != nil {
		return out, err
	}
	cmd := r.buildCmd(ctx, bin, inv, "json")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	diagnostics := truncate(logx.Redact(stderr.String()), maxDiagRunes)
	text, eventErr := decodeEvents(stdout.Bytes())
	return finishRun(ctx, tool, out, diagnostics, runErr, text, eventErr)
}

// RunWithProgress streams --output ndjson line-by-line, forwarding each
// output/info event's text to progress as it arrives, and otherwise
// returns the same typed result as Run. A nil progress callback is the
// buffered fallback: exactly Run's behaviour and argv.
func (r *Runner) RunWithProgress(ctx context.Context, tool string, inv invocation, progress func(string)) (ToolOutput, error) {
	if progress == nil {
		return r.Run(ctx, tool, inv)
	}
	out := ToolOutput{Command: tool}
	bin, err := r.resolve()
	if err != nil {
		return out, err
	}
	if err := validateInvocation(inv); err != nil {
		return out, err
	}
	cmd := r.buildCmd(ctx, bin, inv, "ndjson")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return out, err
	}
	if err := cmd.Start(); err != nil {
		return out, err
	}
	// On cancellation, close the pipe so a ReadString blocked in the loop
	// below unblocks promptly (a grandchild inheriting the pipe could
	// otherwise stall past WaitDelay, which only engages inside Wait).
	stopWatch := context.AfterFunc(ctx, func() { _ = stdoutPipe.Close() })
	defer stopWatch()
	var parts []string
	partsRunes := 0
	var eventErr error
	reader := bufio.NewReader(stdoutPipe)
	for {
		line, readErr := reader.ReadString('\n')
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && eventErr == nil {
			texts, lineErr := decodeNDJSONLine(trimmed)
			if lineErr != nil {
				// First semantic/malformed error wins; prior output stays
				// attached via parts (finishRun classifies it).
				eventErr = lineErr
			} else {
				for _, t := range texts {
					// Bound retained output at the same ceiling finishRun
					// applies, instead of accumulating an unbounded stream
					// in RAM and truncating only at the end. Progress still
					// forwards every event.
					if partsRunes < maxOutputRunes {
						parts = append(parts, t)
						partsRunes += utf8.RuneCountInString(t) + 1
					}
					progress(t)
				}
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			if eventErr == nil {
				eventErr = &malformedOutputError{err: readErr}
			}
			break
		}
	}
	runErr := cmd.Wait()
	diagnostics := truncate(logx.Redact(stderr.String()), maxDiagRunes)
	return finishRun(ctx, tool, out, diagnostics, runErr, strings.Join(parts, "\n"), eventErr)
}

// decodeNDJSONLine parses one NDJSON event line. A whole agentout JSON
// document on one line (legacy buffered shape) is also accepted via
// decodeEvents so a mixed stream degrades gracefully instead of failing.
func decodeNDJSONLine(line string) ([]string, error) {
	var ev agentout.Event
	if err := json.Unmarshal([]byte(line), &ev); err == nil && ev.Type != "" {
		if ev.Schema != "" && ev.Schema != agentout.Schema {
			return nil, &malformedOutputError{err: fmt.Errorf("unexpected schema %q", ev.Schema)}
		}
		switch ev.Type {
		case "output", "info":
			return []string{logx.Redact(ev.Text)}, nil
		case "error":
			return nil, &AgentError{Text: logx.Redact(ev.Text)}
		default:
			return nil, &malformedOutputError{err: fmt.Errorf("unexpected event type %q", ev.Type)}
		}
	}
	// Fall back to the buffered document shape.
	text, err := decodeEvents([]byte(line))
	if err != nil {
		return nil, err
	}
	if text == "" {
		return nil, nil
	}
	return []string{text}, nil
}

// malformedOutputError marks a document that is not a valid golab/1 agentout
// event stream. It is kept distinct from AgentError so the runner never calls
// a legitimate CLI error "malformed".
type malformedOutputError struct{ err error }

func (e *malformedOutputError) Error() string { return e.err.Error() }
func (e *malformedOutputError) Unwrap() error { return e.err }

// decodeEvents parses the documented agentout "golab/1" document and joins
// its output/info events. Free-form text gets a defensive redaction pass even
// though agentout already redacts it at the CLI boundary. A semantic "error"
// event is returned as an *AgentError after the events that preceded it.
//
// MCP-01: under buffered `--output json` the CLI writes a subcommand's own
// `--json` document to raw stdout WITHOUT agentout framing
// (internal/cli/root.go pass-through). Such a document carries no agentout
// "events" key — several (compat, audit, doctor, jobs) carry their OWN
// top-level "schema" such as "golab/audit/1" — so it is forwarded verbatim
// (redacted) instead of being decoded into an empty result or rejected as a
// foreign schema. Either way nine tools returned no usable output.
func decodeEvents(raw []byte) (string, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return "", nil
	}
	var doc struct {
		Schema string           `json:"schema"`
		Events []agentout.Event `json:"events"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		// Not a JSON object: a top-level array/scalar can only be a
		// pass-through document (agentout is always an object). Anything
		// that is not valid JSON at all remains malformed output.
		if json.Valid(raw) {
			return logx.Redact(string(raw)), nil
		}
		return "", &malformedOutputError{err: fmt.Errorf("invalid agentout JSON: %w", err)}
	}
	// An agentout document is one that carries events or names the agentout
	// schema. A framed document with zero events ({"schema":"golab/1"}) still
	// qualifies; a pass-through document never does.
	isAgentout := doc.Events != nil || doc.Schema == agentout.Schema
	if !isAgentout {
		return logx.Redact(string(raw)), nil
	}
	if doc.Schema != "" && doc.Schema != agentout.Schema {
		return "", &malformedOutputError{err: fmt.Errorf("unexpected schema %q", doc.Schema)}
	}
	parts := make([]string, 0, len(doc.Events))
	for _, ev := range doc.Events {
		switch ev.Type {
		case "output", "info":
			parts = append(parts, logx.Redact(ev.Text))
		case "error":
			return strings.Join(parts, "\n"), &AgentError{Text: logx.Redact(ev.Text)}
		}
	}
	return strings.Join(parts, "\n"), nil
}

func validateInvocation(inv invocation) error {
	tokens := append([]string{inv.command}, inv.flags...)
	tokens = append(tokens, inv.positional...)
	for _, token := range tokens {
		if token == "" {
			return errors.New("empty argv element")
		}
		if strings.ContainsRune(token, 0) {
			return errors.New("NUL byte in argument")
		}
	}
	if strings.ContainsRune(inv.stdin, 0) {
		return errors.New("NUL byte in stdin")
	}
	return nil
}

func truncate(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max]) + "\n[truncated]"
}
