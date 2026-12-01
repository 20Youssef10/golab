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
// resolved on PATH at the time a tool is called. HomeDir and ProjectDir are
// injected roots for the install tools; when empty they are resolved from the
// host at call time. SkillsFS defaults to the embedded portable skill trees.
type Config struct {
	GolabBin   string
	HomeDir    string
	ProjectDir string
	SkillsFS   fs.FS
	DirSync    func(string) error
	// AuthToken, when set, is required as "Authorization: Bearer <token>"
	// on every streamable-HTTP request. It has no effect on stdio.
	AuthToken string
	// AllowInterfaces permits binding a wildcard address (0.0.0.0, ::, or an
	// empty host). Wildcard binds are refused otherwise, and always require
	// AuthToken even when allowed.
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
	addResources(s)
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

func addResources(s *mcp.Server) {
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
	mux := http.NewServeMux()
	mux.Handle("/mcp", authMiddleware(handler, opt.AuthToken))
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

// Serve runs the server over stdio or streamable HTTP until ctx is cancelled.
// In stdio mode nothing but SDK JSON-RPC is written to stdout; logx must be
// configured by the caller with a stderr sink (see cmd/golab-mcp).
//
// HTTP safety defaults: the listen address defaults to loopback, wildcard
// binds require Config.AllowInterfaces AND Config.AuthToken, and the endpoint
// is mounted only at /mcp. A loopback server without a token is still protected
// by the SDK's DNS-rebinding checks.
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
		if isWildcardAddr(addr) {
			if !cfg.AllowInterfaces {
				return fmt.Errorf("refusing to bind %q: wildcard MCP listeners are disabled by default; pass --allow-interfaces and --auth-token to expose the server", addr)
			}
			if cfg.AuthToken == "" {
				return fmt.Errorf("refusing to bind %q without --auth-token: a wildcard MCP listener must be authenticated", addr)
			}
		}
		if cfg.AuthToken == "" {
			logx.Logger().Warn("golab-mcp: HTTP transport has no auth token; keep it on loopback or put it behind an authenticating reverse proxy", "addr", addr)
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
