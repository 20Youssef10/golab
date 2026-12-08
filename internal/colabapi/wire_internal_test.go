package colabapi

// Regression tests for upstream issue #270: body-less POSTs behind a forward
// proxy get HTTP 411 when Go sends an explicit "Content-Length: 0". The fix
// must be scoped to POST with a nil body: GET and requests with a body keep
// their normal content length.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/oauth2"

	"github.com/20Youssef10/golab/internal/logx"
)

type wireSnapshot struct {
	method           string
	contentLength    int64
	transferEncoding []string
	accept           string
	agent            string
	xsrf             string
	contentType      string
}

func snapshotRequest(r *http.Request) wireSnapshot {
	return wireSnapshot{
		method:           r.Method,
		contentLength:    r.ContentLength,
		transferEncoding: append([]string(nil), r.TransferEncoding...),
		accept:           r.Header.Get("Accept"),
		agent:            r.Header.Get("X-Colab-Client-Agent"),
		xsrf:             r.Header.Get("X-Goog-Colab-Token"),
		contentType:      r.Header.Get("Content-Type"),
	}
}

func testWireClient(t *testing.T, srv *httptest.Server) *client {
	t.Helper()
	c, err := New(Config{Domain: srv.URL, HTTPClient: srv.Client(), ClientAgent: "wire-test"})
	if err != nil {
		t.Fatal(err)
	}
	impl, ok := c.(*client)
	if !ok {
		t.Fatalf("unexpected client type %T", c)
	}
	return impl
}

func TestBodyLessPostUsesChunkedTransfer(t *testing.T) {
	var got wireSnapshot
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = snapshotRequest(r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"endpoint":"ep-1"}`))
	}))
	defer srv.Close()

	c := testWireClient(t, srv)
	_, err := c.postAssignment(context.Background(), AssignRequest{}, logx.NewSecret("xsrf-wire-test"))
	if err != nil {
		t.Fatal(err)
	}
	if got.method != http.MethodPost {
		t.Errorf("method = %q, want POST", got.method)
	}
	// A chunked body is visible to a net/http server as ContentLength == -1
	// and TransferEncoding == ["chunked"]; there must be no Content-Length: 0.
	if got.contentLength != -1 {
		t.Errorf("ContentLength = %d, want -1 (chunked), i.e. no Content-Length: 0", got.contentLength)
	}
	if len(got.transferEncoding) != 1 || got.transferEncoding[0] != "chunked" {
		t.Errorf("TransferEncoding = %q, want [chunked]", got.transferEncoding)
	}
	// The wire fix must not disturb headers used by the handshake.
	if got.xsrf != "xsrf-wire-test" {
		t.Errorf("X-Goog-Colab-Token = %q, want unchanged XSRF token", got.xsrf)
	}
	if got.accept != "application/json" || got.agent != "wire-test" {
		t.Errorf("headers changed: Accept=%q Agent=%q", got.accept, got.agent)
	}
}

func TestGetAndBodyRequestsKeepContentLength(t *testing.T) {
	var gets, puts []wireSnapshot
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		snap := snapshotRequest(r)
		switch r.Method {
		case http.MethodGet:
			gets = append(gets, snap)
			_, _ = w.Write([]byte(`{"token":"xsrf-wire-test"}`))
		case http.MethodPut:
			puts = append(puts, snap)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	c := testWireClient(t, srv)
	pending, _, err := c.getAssignment(context.Background(), AssignRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if pending == nil || pending.token.Reveal() != "xsrf-wire-test" {
		t.Fatalf("unexpected pending assignment: %+v", pending)
	}
	body := `{"payload":"kept"}`
	if err := c.doRequest(context.Background(), http.MethodPut, c.tunURL("/tun/m/probe", nil), requestOptions{
		body: strings.NewReader(body),
	}); err != nil {
		t.Fatal(err)
	}

	if len(gets) != 1 || gets[0].contentLength != 0 || len(gets[0].transferEncoding) != 0 {
		t.Errorf("GET wire shape changed: %+v", gets)
	}
	if len(puts) != 1 {
		t.Fatalf("PUT requests = %d, want 1", len(puts))
	}
	if puts[0].contentLength != int64(len(body)) {
		t.Errorf("PUT ContentLength = %d, want %d", puts[0].contentLength, len(body))
	}
	if len(puts[0].transferEncoding) != 0 {
		t.Errorf("PUT TransferEncoding = %q, want none", puts[0].transferEncoding)
	}
}

// H-04 (AUDIT-05): the auth layer wraps transports in *oauth2.Transport.
// cloneClient must unwrap it, clone its Base *http.Transport (applying the
// explicit timeouts), and install a copy — never mutating the caller's
// transport and never dropping the authenticator.
func TestCloneClientOAuth2Transport(t *testing.T) {
	base := &http.Transport{}
	src := oauth2.NewClient(context.Background(), oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "tok"}))
	src.Transport = &oauth2.Transport{Base: base}
	srcTransport := src.Transport

	c := cloneClient(src, time.Second)
	ot, ok := c.Transport.(*oauth2.Transport)
	if !ok {
		t.Fatalf("cloned transport = %T, want *oauth2.Transport (authenticator dropped)", c.Transport)
	}
	if ot == srcTransport {
		t.Fatal("oauth2 transport was not copied")
	}
	bt, ok := ot.Base.(*http.Transport)
	if !ok {
		t.Fatalf("cloned oauth2 Base = %T, want *http.Transport", ot.Base)
	}
	if bt == base {
		t.Fatal("underlying *http.Transport was not cloned")
	}
	if bt.DialContext == nil || bt.TLSHandshakeTimeout <= 0 || bt.ResponseHeaderTimeout <= 0 || bt.IdleConnTimeout <= 0 {
		t.Fatalf("cloned Base transport is missing explicit timeouts: %+v", bt)
	}
	if base.DialContext != nil {
		t.Fatal("caller's transport was mutated by cloneClient")
	}
	if c.Timeout != time.Second {
		t.Fatalf("cloned client timeout = %v, want 1s", c.Timeout)
	}

	// A bare *http.Transport keeps the previous clone-and-default behaviour.
	plain := cloneClient(&http.Client{Transport: &http.Transport{}}, time.Second)
	pt, ok := plain.Transport.(*http.Transport)
	if !ok || pt.DialContext == nil {
		t.Fatalf("plain transport clone = %T %+v, want tuned *http.Transport", plain.Transport, pt)
	}

	// An oauth2 transport with a nil Base must gain a tuned default base so
	// requests still authenticate through the copy.
	src2 := &http.Client{Transport: &oauth2.Transport{}}
	c2 := cloneClient(src2, time.Second)
	ot2, ok := c2.Transport.(*oauth2.Transport)
	if !ok {
		t.Fatalf("nil-Base oauth2 clone = %T, want *oauth2.Transport", c2.Transport)
	}
	if ot2.Base == nil {
		t.Fatal("nil oauth2 Base was not replaced with a default transport")
	}
}

// H-04 (AUDIT-05): gRPC 8 (RESOURCE_EXHAUSTED) and 14 (UNAVAILABLE) map to
// dedicated retryable sentinels that isPublicTransient recognises, so
// callers branch with errors.Is instead of matching message text.
func TestOperationErrorRetryableSentinels(t *testing.T) {
	c := &client{}
	req := AssignRequest{NotebookHash: NewNotebookHash(uuid.MustParse("12345678-1234-5678-1234-567812345678"))}
	for _, tc := range []struct {
		code int
		want error
	}{
		{8, ErrResourceExhausted},
		{14, ErrUnavailable},
	} {
		_, err := c.mapOperationError(context.Background(), req, &publicStatus{Code: tc.code, Message: "boom"})
		if !errors.Is(err, tc.want) {
			t.Fatalf("code %d: err = %v, want errors.Is(err, %v)", tc.code, err, tc.want)
		}
		if errors.Is(err, ErrUnexpectedResponse) {
			t.Fatalf("code %d: err unexpectedly matches ErrUnexpectedResponse: %v", tc.code, err)
		}
		if !isPublicTransient(err) {
			t.Fatalf("code %d: err %v is not recognised as transient/retryable", tc.code, err)
		}
	}
}
