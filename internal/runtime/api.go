package runtime

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/20Youssef10/golab/internal/logx"
)

// Target identifies a runtime proxy and a (possibly cached) kernel id. Token
// is the data-plane runtime proxy token, never a control-plane bearer token.
type Target struct {
	URL      string
	Token    logx.Secret
	Endpoint string
	KernelID string
	// SessionID is the optional Jupyter session id to reuse when reattaching
	// to an interrupted execution. Empty means mint a fresh id (the default).
	SessionID string
}

// FrameEvent is the redacted label of one WebSocket frame. Payloads are never
// carried: the observer is used for frame COUNTS in wire traces only.
type FrameEvent struct {
	Channel   string
	Direction string // in | out
	MsgType   string
}

// Config configures a Runtime. Zero values are usable; HTTPClient is primarily
// for tests that need to trust a fake server's TLS certificate.
type Config struct {
	Logger      *slog.Logger
	HTTPClient  *http.Client
	ClientAgent string

	// FrameObserver, when set, receives one event per decoded inbound frame
	// and one per outbound frame. It is optional and never sees frame data.
	FrameObserver func(FrameEvent)

	// RequestTimeout bounds each REST call (default 30s).
	RequestTimeout time.Duration
	// RetryBackoff returns the delay before retry attempt i (0,1). The default
	// is 2s, 4s. Only timeouts are retried, at most three attempts in total.
	RetryBackoff func(attempt int) time.Duration
	// GracefulCancelTimeout bounds the wait for idle after a cancelled execute
	// has sent a REST interrupt (default 2s).
	GracefulCancelTimeout time.Duration
}

// AttachOptions carries callbacks for the ids chosen during Attach. The
// orchestrator must persist the kernel id reported by OnKernelStarted: it is
// always the *effective* id, including when a stale cached id was replaced.
type AttachOptions struct {
	OnKernelStarted  func(id string)
	OnSessionStarted func(id string)
}

// ExecOptions controls one Execute call.
type ExecOptions struct {
	// IdleTimeout is the longest silence from this execution before failing.
	// Zero (or negative) means unlimited.
	IdleTimeout time.Duration
	// AllowStdin lets the kernel request input via StdinHook.
	AllowStdin bool
	// OnOutput is called once for each newly appended output.
	OnOutput func(Output)
	// StdinHook answers an input_request prompt.
	StdinHook func(prompt string) (string, error)
	// ColabRequestHook handles a colab_request. It is invoked off the WebSocket
	// reader goroutine and must return true to mark the request intercepted.
	// To answer it, call Kernel.SendColabReply from the hook.
	ColabRequestHook func(Request) bool
	// MsgID optionally overrides the generated execution request id so callers
	// can persist a recovery handle before the code is submitted.
	MsgID string
	// StoreHistory controls the kernel's store_history flag. Nil means true.
	// Internal preludes, probes and inspection snippets set it false so they
	// do not pollute the kernel's In[] history.
	StoreHistory *bool
}

// StoreHistoryDisabled returns a *bool for ExecOptions.StoreHistory that
// disables history retention for an internal snippet.
func StoreHistoryDisabled() *bool {
	b := false
	return &b
}

// Result is the outcome of one execution.
type Result struct {
	Outputs        []Output
	Status         string
	ExecutionCount *int
	// Truncated counts outputs evicted from the live window by the count or
	// byte caps. Zero means the Outputs slice is complete.
	Truncated int
}

// Transient is the display-id carried by display_data/update_display_data.
type Transient struct {
	DisplayID string `json:"display_id,omitempty"`
}

// Output is one notebook output. Text is a string (a Jupyter list-of-strings
// stream payload is joined on unmarshal). Data and Metadata preserve the MIME
// bundle verbatim. Buffers attached to a binary frame are deliberately ignored
// by the accumulator, matching docs/02 §3.5.
type Output struct {
	OutputType     string         `json:"output_type"`
	Name           string         `json:"name,omitempty"`
	Text           string         `json:"text,omitempty"`
	Data           map[string]any `json:"data,omitempty"`
	Metadata       map[string]any `json:"metadata,omitempty"`
	ExecutionCount *int           `json:"execution_count,omitempty"`
	EName          string         `json:"ename,omitempty"`
	EValue         string         `json:"evalue,omitempty"`
	Traceback      []string       `json:"traceback,omitempty"`
	Transient      *Transient     `json:"transient,omitempty"`
}

// UnmarshalJSON accepts both string and list-of-strings stream payloads.
func (o *Output) UnmarshalJSON(b []byte) error {
	var w struct {
		OutputType     string          `json:"output_type"`
		Name           string          `json:"name"`
		Text           json.RawMessage `json:"text"`
		Data           map[string]any  `json:"data"`
		Metadata       map[string]any  `json:"metadata"`
		ExecutionCount *int            `json:"execution_count"`
		EName          string          `json:"ename"`
		EValue         string          `json:"evalue"`
		Traceback      []string        `json:"traceback"`
		Transient      *Transient      `json:"transient"`
	}
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	*o = Output{
		OutputType: w.OutputType, Name: w.Name,
		Data: normalizeMIME(w.Data), Metadata: normalizeMIME(w.Metadata),
		ExecutionCount: w.ExecutionCount, EName: w.EName, EValue: w.EValue,
		Traceback: w.Traceback, Transient: w.Transient,
	}
	if len(w.Text) == 0 || string(w.Text) == "null" {
		return nil
	}
	var s string
	if json.Unmarshal(w.Text, &s) == nil {
		o.Text = s
		return nil
	}
	var parts []string
	if json.Unmarshal(w.Text, &parts) == nil {
		o.Text = strings.Join(parts, "")
		return nil
	}
	o.Text = string(w.Text)
	return nil
}

// normalizeMIME joins the Jupyter list-of-strings form of a MIME bundle value
// (common for text/plain) into the single string the renderers expect. Without
// this, those values were silently dropped by mimeString/mimeBytes.
func normalizeMIME(m map[string]any) map[string]any {
	for k, v := range m {
		switch t := v.(type) {
		case []string:
			m[k] = strings.Join(t, "")
		case []any:
			parts := make([]string, 0, len(t))
			allStrings := true
			for _, item := range t {
				s, ok := item.(string)
				if !ok {
					allStrings = false
					break
				}
				parts = append(parts, s)
			}
			if allStrings {
				m[k] = strings.Join(parts, "")
			}
		}
	}
	return m
}

// Request is a parsed colab_request. Header is the request header and must be
// used as the parent_header of the colab_reply sent on stdin.
type Request struct {
	MsgID      string
	MsgType    string
	Header     MessageHeader
	Content    json.RawMessage
	Metadata   json.RawMessage
	AuthType   string
	ColabMsgID string
}

// DefaultReplyBody is the standard colab_reply payload for this request.
func (r Request) DefaultReplyBody() map[string]any {
	return map[string]any{"type": "colab_reply", "colab_msg_id": r.ColabMsgID}
}

// Runtime attaches kernels on a runtime proxy.
type Runtime interface {
	// Attach's ctx must outlive the returned Kernel's use: it parents the
	// colab_request hook worker (see the Attach implementation for the
	// full contract, including that in-flight hooks cannot be interrupted).
	Attach(ctx context.Context, target Target, opts AttachOptions) (Kernel, error)
}

// Kernel is one attached Jupyter kernel. Close only closes the connection;
// Shutdown also deletes the kernel on the server.
type Kernel interface {
	ID() string
	SessionID() string
	Execute(ctx context.Context, code string, opts ExecOptions) (*Result, error)
	// Resume waits for a previously submitted execution whose socket died,
	// without resubmitting the code. msgID is the id returned via the
	// OutputGapError or the caller-supplied ExecOptions.MsgID.
	Resume(ctx context.Context, msgID string, opts ExecOptions) (*Result, error)
	Restart(ctx context.Context) error
	Interrupt(ctx context.Context) error
	Shutdown(ctx context.Context) error
	Close() error
	// SendColabReply sends an input_reply on stdin wrapping a colab_reply,
	// with parent_header set to the intercepted request's header. A nil body
	// uses Request.DefaultReplyBody.
	SendColabReply(ctx context.Context, req Request, body any) error
}
