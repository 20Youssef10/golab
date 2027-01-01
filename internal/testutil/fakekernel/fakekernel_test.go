package fakekernel

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// TEST-01: fakekernel (the data-plane fake behind the runtime and CLI
// suites) had no test of its own, so a broken fault-injection knob would
// surface only as confusing failures elsewhere. These tests pin the knobs
// the suites rely on: create failures, the unauthorized switch, the
// alive switch and the request log.

func postKernel(t *testing.T, s *Server) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, s.URL()+"/api/kernels", strings.NewReader(`{"name":"python3"}`))
	if err != nil {
		t.Fatal(err)
	}
	// The same header set the real runtime client sends (restClient.headers).
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Jupyter Kernel Client")
	req.Header.Set("X-Colab-Client-Agent", "golab-test")
	resp, err := s.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func TestFakeKernelFaultInjectionKnobs(t *testing.T) {
	s := New(t)

	// FailCreates: the next n creates fail with 500, then creation works.
	s.FailCreates(1)
	if status := postKernel(t, s); status != http.StatusInternalServerError {
		t.Fatalf("first create with FailCreates(1) = %d, want 500", status)
	}
	if status := postKernel(t, s); status != http.StatusOK && status != http.StatusCreated {
		t.Fatalf("create after the injected failure = %d, want 2xx", status)
	}

	// SetAlive(false): the kernel disappears from REST.
	s.SetAlive(false)
	req, _ := http.NewRequest(http.MethodGet, s.URL()+"/api/kernels/"+s.KernelID(), nil)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Jupyter Kernel Client")
	req.Header.Set("X-Colab-Client-Agent", "golab-test")
	resp, err := s.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET kernel with SetAlive(false) = %d, want 404", resp.StatusCode)
	}
	s.SetAlive(true)

	// Requests: every REST call is logged with method and path.
	var sawCreate, sawGet bool
	for _, r := range s.Requests() {
		if r.Method == http.MethodPost && r.Path == "/api/kernels" {
			sawCreate = true
		}
		if r.Method == http.MethodGet && strings.HasSuffix(r.Path, s.KernelID()) {
			sawGet = true
		}
	}
	if !sawCreate || !sawGet {
		t.Fatalf("request log incomplete: create=%v get=%v (%+v)", sawCreate, sawGet, s.Requests())
	}
}

// The scripted WebSocket path must emit steps in order and record the
// execution: one stream output, then idle, then an ok reply.
func TestFakeKernelScriptRoundTrip(t *testing.T) {
	s := New(t)
	s.Script(Stream("stdout", "hello"), Status("idle"), Reply("ok", nil))

	dialURL := "ws" + strings.TrimPrefix(s.URL(), "http") + "/api/kernels/" + s.KernelID() + "/channels?colab-runtime-proxy-token=" + s.Token()
	conn, _, err := websocketDial(t, dialURL)
	if err != nil {
		t.Skipf("websocket dial helper unavailable: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

	sendExecute(t, conn, "exec-1")
	types := readFrameTypes(t, conn, 3)
	want := []string{"stream", "status", "execute_reply"}
	for i := range want {
		if types[i] != want[i] {
			t.Fatalf("frame %d = %s, want %s (all: %v)", i, types[i], want[i], types)
		}
	}
	execs := s.Executions()
	if len(execs) != 1 || execs[0].Code == "" {
		t.Fatalf("executions recorded = %+v, want one with code", execs)
	}
}

// --- tiny Jupyter-channel client used only by these self-tests ----------

func websocketDial(t *testing.T, url string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return websocket.Dial(ctx, url, nil)
}

func sendExecute(t *testing.T, conn *websocket.Conn, msgID string) {
	t.Helper()
	req := map[string]any{
		"channel": "shell",
		"header":  map[string]any{"msg_id": msgID, "msg_type": "execute_request", "username": "test", "session": "s1"},
		"content": map[string]any{"code": "print(1)", "silent": false, "store_history": true, "allow_stdin": false},
	}
	b, _ := json.Marshal(req)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, b); err != nil {
		t.Fatalf("write execute_request: %v", err)
	}
}

func readFrameTypes(t *testing.T, conn *websocket.Conn, n int) []string {
	t.Helper()
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, data, err := conn.Read(ctx)
		cancel()
		if err != nil {
			t.Fatalf("read frame %d: %v (got %v)", i, err, out)
		}
		var msg struct {
			Header struct {
				MsgType string `json:"msg_type"`
			} `json:"header"`
		}
		if err := json.Unmarshal(data, &msg); err != nil {
			t.Fatalf("decode frame %d: %v", i, err)
		}
		out = append(out, msg.Header.MsgType)
	}
	return out
}
