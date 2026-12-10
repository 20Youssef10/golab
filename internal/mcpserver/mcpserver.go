// Package mcpserver exposes golab's Colab CLI as a Model Context Protocol
// server. It uses the official Go SDK and implements tools by invoking the
// golab binary as a short-lived subprocess, so it never imports internal/cli
// (only cmd/golab is allowed to do that).
package mcpserver

import (
	"context"
	"crypto/subtle"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/20Youssef10/golab/internal/agentinstall"
	"github.com/20Youssef10/golab/internal/logx"
	"github.com/20Youssef10/golab/internal/version"
)

//go:embed docs/SKILL.md
var skillDoc string

//go:embed docs/USAGE.md
var usageDoc string

// Config configures the MCP server. An empty GolabBin defaults to "golab"
// resolved on PATH at the time a tool is called; the embedded serve path
// (RunServe, behind `golab mcp`) resolves an empty --golab-bin to the current
// executable before constructing a Config, so the merged binary invokes
// itself. HomeDir and ProjectDir are injected roots for the install tools;
// when empty they are resolved from the host at call time. SkillsFS defaults
// to the embedded portable skill trees.
type Config struct {
	GolabBin   string
	HomeDir    string
	ProjectDir string
	SkillsFS   fs.FS
	DirSync    func(string) error
	// AuthToken, when set, is required as "Authorization: Bearer <token>"
	// on every streamable-HTTP request. It has no effect on stdio.
	AuthToken string
	// AllowInterfaces additionally permits binding a wildcard address
	// (0.0.0.0, ::, or an empty host). Any non-loopback bind — wildcard or a
	// specific LAN address — always requires AuthToken.
	AllowInterfaces bool
}

// NewServer builds a server with the full tool suite and bundled resources.
func NewServer(cfg Config) (*mcp.Server, error) {
	s := mcp.NewServer(&mcp.Implementation{
		Name:        "golab",
		Version:     version.Number,
		Title:       "Google Colab via golab",
		Description: "Manage Colab runtimes, execute code and inspect state through the golab CLI. Billable and destructive tools require confirm:true.",
	}, nil)
	registerTools(s, NewRunner(cfg.GolabBin), cfg)
	addResources(s, cfg)
	addPrompts(s)
	return s, nil
}

// installerFor resolves the injected roots lazily so tools/list never depends
// on a user home directory being available.
func (cfg Config) installerFor() (*agentinstall.Installer, error) {
	home := cfg.HomeDir
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("resolve home directory: %w", err)
		}
	}
	project := cfg.ProjectDir
	if project == "" {
		var err error
		project, err = os.Getwd()
		if err != nil {
			return nil, fmt.Errorf("resolve working directory: %w", err)
		}
	}
	skills := cfg.SkillsFS
	if skills == nil {
		skills = agentinstall.SkillsFS()
	}
	inst := agentinstall.New(home, project, skills)
	inst.DirSync = cfg.DirSync
	return inst, nil
}

// addPrompts registers the workflow prompts (C13). Each returns a single
// user message of instructions; arguments are optional session/error
// context, sanitised (redacted, single-line, truncated) before interpolation.
func addPrompts(s *mcp.Server) {
	type promptSpec struct {
		name        string
		title       string
		description string
		body        string
	}
	specs := []promptSpec{
		{
			name:        "colab_debug_cuda_oom",
			title:       "Debug a CUDA out-of-memory error",
			description: "Workflow for diagnosing a GPU CUDA OOM in a Colab session",
			body: "Debug a CUDA out-of-memory error on the Colab session {session}.\n" +
				"Context: {error}\n" +
				"Steps:\n" +
				"1. Call colab_ps on the session to see GPU memory in use and the largest processes.\n" +
				"2. Call colab_status and colab_usage before allocating anything new; respect budget_report results.\n" +
				"3. Suggest reducing batch size, freeing tensors, or moving data to CPU before retrying; do not just retry the same allocation.\n" +
				"4. Any code execution needs confirm:true; explain the change before running it.",
		},
		{
			name:        "colab_safe_gpu_experiment",
			title:       "Run a safe GPU experiment",
			description: "Preflight checklist for a billable GPU experiment",
			body: "Prepare a safe GPU experiment.\n" +
				"Session/session hint: {session}\n" +
				"1. Call colab_budget and colab_usage first; if the decision denies, stop and report why.\n" +
				"2. Call colab_status to confirm the session state, then colab_ps for current GPU memory.\n" +
				"3. Prefer colab_nb_list_cells / colab_nb_read_cell to inspect an existing notebook before editing it; edits need confirm:true.\n" +
				"4. Run only the needed cell (colab_exec with a cell selector) instead of re-running data-loading cells.\n" +
				"5. Report duration and exit status from colab_jobs/colab_logs when the run finishes.",
		},
		{
			name:        "colab_security_audit",
			title:       "Security audit",
			description: "Read-only local security audit workflow",
			body: "Run a read-only security audit of the local golab installation.\n" +
				"1. Call colab_audit first (credential storage and file modes; it prints no credential values).\n" +
				"2. Call colab_doctor for config/auth/API/update/wire signals; it never applies fixes.\n" +
				"3. Call colab_state to check the sessions.json schema report without rewriting state.\n" +
				"4. Summarise findings by severity and quote the exact remediation each tool reported; do not invent fixes or print tokens.",
		},
	}
	for _, spec := range specs {
		spec := spec
		s.AddPrompt(&mcp.Prompt{
			Name:        spec.name,
			Title:       spec.title,
			Description: spec.description,
			Arguments: []*mcp.PromptArgument{
				{Name: "session", Description: "Optional session name for context", Required: false},
				{Name: "error", Description: "Optional error text for context (redacted before use)", Required: false},
			},
		}, func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			text := spec.body
			args := map[string]string{}
			if req != nil && req.Params != nil {
				args = req.Params.Arguments
			}
			text = strings.ReplaceAll(text, "{session}", promptArg(args["session"]))
			text = strings.ReplaceAll(text, "{error}", promptArg(args["error"]))
			return &mcp.GetPromptResult{
				Description: spec.description,
				Messages: []*mcp.PromptMessage{{
					Role:    "user",
					Content: &mcp.TextContent{Text: text},
				}},
			}, nil
		})
	}
}

// promptArg sanitises one prompt argument for interpolation: redacted,
// single-line, length-bounded. Prompt text is instructions for an agent,
// never code executed on a VM.
func promptArg(v string) string {
	v = logx.Redact(strings.TrimSpace(v))
	v = strings.Join(strings.Fields(v), " ")
	if len(v) > 512 {
		v = v[:512] + "…"
	}
	if v == "" {
		return "(not provided)"
	}
	return v
}

func addResources(s *mcp.Server, cfg Config) {
	s.AddResource(&mcp.Resource{
		URI:         "golab://docs/skill",
		Name:        "golab agent skill",
		Description: "Bundled guidance for agents using golab, including its safety rules and typical workflow.",
		MIMEType:    "text/markdown",
	}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{
			URI: req.Params.URI, MIMEType: "text/markdown", Text: skillDoc,
		}}}, nil
	})
	s.AddResource(&mcp.Resource{
		URI:         "golab://docs/usage",
		Name:        "golab MCP tool usage",
		Description: "How to call the golab MCP tools safely, including confirm gating and cancellation.",
		MIMEType:    "text/markdown",
	}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{
			URI: req.Params.URI, MIMEType: "text/markdown", Text: usageDoc,
		}}}, nil
	})

	// Dynamic resource templates (C13): read-only live views via the same
	// runner/tools the CLI exposes. Segments are single path components.
	runner := NewRunner(cfg.GolabBin)
	s.AddResourceTemplate(&mcp.ResourceTemplate{
		URITemplate: "golab://session/{name}/status",
		Name:        "session status",
		Description: "Live status line for one session (read-only; runs golab status).",
		MIMEType:    "text/plain",
	}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		name, err := templateSegment(req.Params.URI, "golab://session/", "/status")
		if err != nil {
			return nil, err
		}
		out, err := runner.Run(ctx, "colab_status", invocation{command: "status", flags: []string{"--session=" + name}})
		if err != nil {
			return nil, err
		}
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{
			URI: req.Params.URI, MIMEType: "text/plain", Text: out.Output,
		}}}, nil
	})
	s.AddResourceTemplate(&mcp.ResourceTemplate{
		URITemplate: "golab://jobs/{id}/log",
		Name:        "detached job log",
		Description: "Log of one detached run (read-only; runs golab logs without following).",
		MIMEType:    "text/plain",
	}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		id, err := templateSegment(req.Params.URI, "golab://jobs/", "/log")
		if err != nil {
			return nil, err
		}
		out, err := runner.Run(ctx, "colab_logs", invocation{command: "logs", positional: []string{id}})
		if err != nil {
			return nil, err
		}
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{
			URI: req.Params.URI, MIMEType: "text/plain", Text: out.Output,
		}}}, nil
	})
}

// templateSegment extracts the single {segment} between prefix and suffix
// in a golab:// template URI, rejecting empty or multi-segment values.
func templateSegment(uri, prefix, suffix string) (string, error) {
	if !strings.HasPrefix(uri, prefix) || !strings.HasSuffix(uri, suffix) {
		return "", fmt.Errorf("resource URI %q does not match %s{…}%s", uri, prefix, suffix)
	}
	seg := strings.TrimSuffix(strings.TrimPrefix(uri, prefix), suffix)
	if unescaped, err := url.PathUnescape(seg); err == nil {
		seg = unescaped
	}
	if seg == "" || strings.Contains(seg, "/") || strings.ContainsRune(seg, 0) {
		return "", fmt.Errorf("resource URI %q has an invalid segment", uri)
	}
	return seg, nil
}

// HTTPOptions configures the streamable HTTP transport. The zero value is a
// loopback-oriented server with no authentication (the caller is responsible
// for refusing wildcard binds, which Serve does by default).
type HTTPOptions struct {
	// AuthToken, when set, requires "Authorization: Bearer <token>" on every
	// request. Comparison is constant-time.
	AuthToken string
}

// NewHTTPHandler serves the server using the official SDK's streamable HTTP
// transport. Only /mcp is mounted; "/" answers with a 404 pointer instead of
// exposing the endpoint on every path. When opts.AuthToken is set, requests
// without a matching bearer token are rejected before reaching the SDK.
func NewHTTPHandler(s *mcp.Server, opts ...HTTPOptions) http.Handler {
	opt := HTTPOptions{}
	if len(opts) > 0 {
		opt = opts[0]
	}
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return s
	}, &mcp.StreamableHTTPOptions{
		Logger:         logx.Logger(),
		SessionTimeout: 30 * time.Minute,
	})
	// F-04: CrossOriginProtection is outermost on /mcp, wrapping bearer auth.
	// A cross-origin browser POST (disallowed Origin host, or a cross-site
	// Sec-Fetch-Site) is rejected 403 before the token check and before the
	// SDK can create a session — there is no point authenticating a request
	// a browser should never have been able to make. The composition is safe
	// for real MCP clients: they are non-browser agents that send no Origin
	// and no Sec-Fetch-Site header (or a same-origin Origin), which
	// CrossOriginProtection passes through to authMiddleware unchanged, and
	// safe methods (GET/HEAD/OPTIONS) are exempt by design but still hit
	// bearer auth inside. No trusted origins are added: no browser origin is
	// a legitimate caller of this endpoint.
	crossOrigin := http.NewCrossOriginProtection()
	mux := http.NewServeMux()
	mux.Handle("/mcp", crossOrigin.Handler(authMiddleware(handler, opt.AuthToken)))
	mux.Handle("/healthz", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	}))
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "golab MCP endpoint: POST /mcp", http.StatusNotFound)
	}))
	return mux
}

// authMiddleware enforces a constant-time bearer token when one is configured.
// An empty token leaves the handler untouched (loopback default).
func authMiddleware(next http.Handler, token string) http.Handler {
	if token == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !bearerAuthorized(r, token) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="golab-mcp"`)
			http.Error(w, "unauthorized: missing or invalid bearer token", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func bearerAuthorized(r *http.Request, token string) bool {
	const prefix = "Bearer "
	auth := r.Header.Get("Authorization")
	if len(auth) <= len(prefix) || !strings.EqualFold(auth[:len(prefix)], prefix) {
		return false
	}
	provided := strings.TrimSpace(auth[len(prefix):])
	return subtle.ConstantTimeCompare([]byte(provided), []byte(token)) == 1
}

// isWildcardAddr reports whether addr binds every interface (or omits the
// host entirely, which net.Listen treats as a wildcard).
func isWildcardAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		// A bare port (":8080") and a malformed address are both treated as
		// wildcard; Serve will surface a listen error for the latter.
		return true
	}
	switch strings.TrimSpace(host) {
	case "", "0.0.0.0", "::", "[::]":
		return true
	default:
		return false
	}
}

// isLoopbackAddr reports whether addr binds only this host's loopback
// interface (127.0.0.0/8, ::1, or the hostname "localhost"). A specific
// LAN address is NOT loopback: the SDK's DNS-rebinding protection only
// engages for loopback binds, so Serve requires a token for every
// non-loopback bind, wildcard or specific.
func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	host = strings.TrimSpace(host)
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// httpBindWarning returns the startup warning for an HTTP bind, or ""
// when no warning applies (item E). Two cases warn: a tokenless bind on
// any address (rely on loopback/SDK checks or an authenticating proxy),
// and ANY non-loopback bind — including token-authenticated ones, which
// previously warned only when the token was empty. A token over plaintext
// HTTP on a LAN address can be sniffed in transit, token or not, so the
// operator must be told to put a TLS-terminating proxy in front. The
// token-required refusal for non-loopback binds is unchanged (callers
// reach this helper only after it). Factored out of Serve so the decision
// is unit-testable without capturing the process-wide slog logger.
func httpBindWarning(addr, authToken string) string {
	if authToken == "" {
		return "golab-mcp: HTTP transport has no auth token; keep it on loopback or put it behind an authenticating reverse proxy"
	}
	if !isLoopbackAddr(addr) {
		return "golab-mcp: serving over plaintext HTTP on a non-loopback address; the auth token can be sniffed in transit — put the server behind a TLS-terminating proxy"
	}
	return ""
}

// Serve runs the server over stdio or streamable HTTP until ctx is cancelled.
// In stdio mode nothing but SDK JSON-RPC is written to stdout; logx must be
// configured by the caller with a stderr sink (see cmd/golab-mcp).
//
// HTTP safety defaults: the listen address defaults to loopback, wildcard
// binds require Config.AllowInterfaces AND Config.AuthToken, any other
// non-loopback bind requires Config.AuthToken, and the endpoint is mounted
// only at /mcp. A loopback server without a token is still protected by the
// SDK's DNS-rebinding checks.
func Serve(ctx context.Context, cfg Config, transport, addr string) error {
	s, err := NewServer(cfg)
	if err != nil {
		return err
	}
	switch transport {
	case "", "stdio":
		return s.Run(ctx, &mcp.StdioTransport{})
	case "http":
		if addr == "" {
			addr = "127.0.0.1:8080"
		}
		if isWildcardAddr(addr) && !cfg.AllowInterfaces {
			return fmt.Errorf("refusing to bind %q: wildcard MCP listeners are disabled by default; pass --allow-interfaces and set GOLAB_MCP_AUTH_TOKEN to expose the server", addr)
		}
		if !isLoopbackAddr(addr) && cfg.AuthToken == "" {
			return fmt.Errorf("refusing to bind %q without authentication: set GOLAB_MCP_AUTH_TOKEN for a non-loopback MCP listener", addr)
		}
		if msg := httpBindWarning(addr, cfg.AuthToken); msg != "" {
			logx.Logger().Warn(msg, "addr", addr)
		}
		srv := &http.Server{
			Addr:              addr,
			Handler:           NewHTTPHandler(s, HTTPOptions{AuthToken: cfg.AuthToken}),
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       120 * time.Second,
			MaxHeaderBytes:    1 << 20,
		}
		logx.Logger().Info("golab-mcp: serving streamable HTTP", "addr", addr, "path", "/mcp", "auth", cfg.AuthToken != "")
		errCh := make(chan error, 1)
		go func() { errCh <- srv.ListenAndServe() }()
		select {
		case err := <-errCh:
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		case <-ctx.Done():
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = srv.Shutdown(shutdownCtx)
			err := <-errCh
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		}
	default:
		return fmt.Errorf("unknown transport %q (want stdio or http)", transport)
	}
}
