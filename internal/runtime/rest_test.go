package runtime

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/coder/websocket"

	"github.com/20Youssef10/golab/internal/logx"
)

// staticTransport returns a fixed HTTP response and records the escaped path
// and raw query of each request, so tests can assert on the exact wire format
// the restClient produced.
type staticTransport struct {
	status  int
	body    []byte
	paths   []string
	queries []string
	methods []string
	bodies  []int // request body length in bytes (-1 = no body)
}

func (t *staticTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.paths = append(t.paths, req.URL.EscapedPath())
	t.queries = append(t.queries, req.URL.RawQuery)
	t.methods = append(t.methods, req.Method)
	n := -1
	if req.Body != nil {
		b, _ := io.ReadAll(req.Body)
		n = len(b)
	}
	t.bodies = append(t.bodies, n)
	return &http.Response{
		StatusCode: t.status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(t.body)),
	}, nil
}

func newTestREST(tr http.RoundTripper) *restClient {
	return newREST(
		Target{URL: "http://fake", Token: logx.NewSecret("tok")},
		Config{HTTPClient: &http.Client{Transport: tr}},
	)
}

func TestRESTEscapesKernelIDInPaths(t *testing.T) {
	// Upstream: google-colab-cli's runtime REST client URL-encodes kernel ids
	// so a tampered sessions.json cannot inject a path separator or a query.
	const id = "abc/def?ghi"
	const escapedID = "abc%2Fdef%3Fghi"
	tr := &staticTransport{status: http.StatusOK, body: []byte(`{}`)}
	c := newTestREST(tr)

	if _, err := c.inspectKernel(context.Background(), id); err != nil {
		t.Fatalf("inspectKernel: %v", err)
	}
	if err := c.lifecycle(context.Background(), "restart", id); err != nil {
		t.Fatalf("lifecycle restart: %v", err)
	}
	if err := c.lifecycle(context.Background(), "shutdown", id); err != nil {
		t.Fatalf("lifecycle shutdown: %v", err)
	}

	wantPaths := []string{
		"/api/kernels/" + escapedID,
		"/api/kernels/" + escapedID + "/restart",
		"/api/kernels/" + escapedID,
	}
	if len(tr.paths) != len(wantPaths) {
		t.Fatalf("got %d requests, want %d: %q", len(tr.paths), len(wantPaths), tr.paths)
	}
	for i, want := range wantPaths {
		if tr.paths[i] != want {
			t.Errorf("request %d escaped path = %q, want %q", i, tr.paths[i], want)
		}
		if tr.queries[i] != "" {
			t.Errorf("request %d raw query = %q, want empty (injected '?' must not become a query)", i, tr.queries[i])
		}
	}
}

func TestRESTRejectsOversizedResponse(t *testing.T) {
	// Upstream: google-colab-cli rejects a REST response larger than the frame
	// limit instead of silently decoding a truncated (but valid-looking) body.
	const prefix = `{"id":"kernel-leaked"}`
	body := make([]byte, maxFrameSize+1)
	copy(body, prefix)
	for i := len(prefix); i < len(body); i++ {
		body[i] = ' '
	}
	tr := &staticTransport{status: http.StatusOK, body: body}
	c := newTestREST(tr)

	id, err := c.createKernel(context.Background())
	if err == nil {
		t.Fatalf("createKernel succeeded with a truncated body; got id %q", id)
	}
	if !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("createKernel error = %v, want errors.Is(_, ErrResponseTooLarge)", err)
	}
	if id != "" {
		t.Fatalf("createKernel returned partial id %q from an oversized response", id)
	}
}

// BE-26: shutdown is a DELETE and must carry NO body. It used to send `{}`
// (and therefore a JSON content type) on a method where strict proxies and
// some Jupyter gateways answer 400/415; interrupt/restart are POSTs and keep
// their JSON body.
func TestRESTShutdownSendsNoBodyOnDelete(t *testing.T) {
	tr := &staticTransport{status: http.StatusNoContent}
	c := newTestREST(tr)
	if err := c.lifecycle(context.Background(), "shutdown", "k1"); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if tr.methods[0] != http.MethodDelete {
		t.Fatalf("shutdown method = %s, want DELETE", tr.methods[0])
	}
	if tr.bodies[0] != -1 {
		t.Fatalf("shutdown DELETE carried a %d-byte body; want none", tr.bodies[0])
	}
	tr2 := &staticTransport{status: http.StatusOK, body: []byte(`{}`)}
	c2 := newTestREST(tr2)
	if err := c2.lifecycle(context.Background(), "interrupt", "k1"); err != nil {
		t.Fatalf("interrupt: %v", err)
	}
	if tr2.methods[0] != http.MethodPost || tr2.bodies[0] <= 0 {
		t.Fatalf("interrupt = %s body=%d; want POST with a JSON body", tr2.methods[0], tr2.bodies[0])
	}
}

// BE-23: a frame observer must not report an outbound frame that failed to
// reach the socket.
func TestFrameObserverSkipsFailedWrites(t *testing.T) {
	var got []FrameEvent
	c := newConn(t.Context(), failingWS{}, nil, func(e FrameEvent) { got = append(got, e) })
	defer c.close()
	err := c.send(t.Context(), newMessage("input_reply", "stdin", "s", MessageHeader{}, map[string]any{}))
	if err == nil {
		t.Fatal("send on a socket whose write fails succeeded; want an error")
	}
	if len(got) != 0 {
		t.Fatalf("observer saw %d events for a failed write: %+v", len(got), got)
	}
}

// failingWS is a connected socket whose writes always fail.
type failingWS struct{}

func (failingWS) Read(context.Context) (websocket.MessageType, []byte, error) {
	return 0, nil, context.Canceled
}
func (failingWS) Write(context.Context, websocket.MessageType, []byte) error {
	return errors.New("write failed")
}
func (failingWS) Ping(context.Context) error               { return nil }
func (failingWS) Close(websocket.StatusCode, string) error { return nil }
func (failingWS) SetReadLimit(int64)                       {}
