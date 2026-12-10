package contents

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/20Youssef10/golab/internal/logx"
)

const testToken = "secret-ptoken-DO-NOT-LEAK-123456"

type recordedRequest struct {
	method      string
	escapedPath string
	query       url.Values
	rawQuery    string
	header      http.Header
	body        []byte
}

type fakeContents struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []recordedRequest
}

func newFakeContents(t *testing.T, handler func(http.ResponseWriter, *http.Request)) *fakeContents {
	t.Helper()
	f := &fakeContents{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		// Restore the body so stateful fakes (recursive tests) can decode it too.
		r.Body = io.NopCloser(bytes.NewReader(body))
		q, _ := url.ParseQuery(r.URL.RawQuery)
		f.mu.Lock()
		f.reqs = append(f.reqs, recordedRequest{
			method:      r.Method,
			escapedPath: r.URL.EscapedPath(),
			query:       q,
			rawQuery:    r.URL.RawQuery,
			header:      r.Header.Clone(),
			body:        body,
		})
		f.mu.Unlock()
		handler(w, r)
	}))
	t.Cleanup(f.Server.Close)
	return f
}

func (f *fakeContents) requests() []recordedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recordedRequest(nil), f.reqs...)
}

func testConfig(baseURL string) Config {
	return Config{
		BaseURL: baseURL,
		Token:   logx.NewSecret(testToken),
	}
}

func mustClient(t *testing.T, cfg Config) Client {
	t.Helper()
	c, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func assertWire(t *testing.T, req recordedRequest, wantParams int) {
	t.Helper()
	if !strings.HasPrefix(req.escapedPath, "/api/contents/") {
		t.Errorf("path = %q, want /api/contents/…", req.escapedPath)
	}
	if got := req.query.Get("authuser"); got != "0" {
		t.Errorf("authuser = %q, want 0 (raw query %q)", got, req.rawQuery)
	}
	if got := req.query.Get("colab-runtime-proxy-token"); got != testToken {
		t.Errorf("proxy token query param = %q, want %q", got, testToken)
	}
	if len(req.query) != wantParams {
		t.Errorf("query params = %v, want exactly %d", req.query, wantParams)
	}
	// Doc 02 §3.1 / AUDIT-02 F-1 (S-1): for the Contents API the token goes in
	// the query ONLY, and upstream sends no client-agent header at all.
	for _, h := range []string{
		"X-Colab-Runtime-Proxy-Token", "Authorization", "X-Goog-Colab-Token",
		"X-Colab-Client-Agent",
	} {
		if got := req.header.Get(h); got != "" {
			t.Errorf("unexpected %s header: %q", h, got)
		}
	}
	if got := req.header.Get("Accept"); got != "application/json" {
		t.Errorf("Accept = %q, want application/json", got)
	}
}

func chunkPayload(t *testing.T, body []byte) chunkModel {
	t.Helper()
	var p chunkModel
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatalf("decode chunk payload %q: %v", body, err)
	}
	return p
}

type chunkModel struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Type    string `json:"type"`
	Format  string `json:"format"`
	Content string `json:"content"`
	Chunk   int    `json:"chunk"`
}

// TestList ports upstream tests/test_contents.py::test_list_dir.
func TestList(t *testing.T) {
	srv := newFakeContents(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"name": "content",
			"type": "directory",
			"content": []any{
				map[string]any{"name": "file.txt", "type": "file"},
				map[string]any{"name": "dir", "type": "directory"},
			},
		})
	})
	c := mustClient(t, testConfig(srv.URL))

	m, err := c.List(context.Background(), "content")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if m.Type != "directory" || m.Name != "content" {
		t.Fatalf("model = %+v, want directory named content", m)
	}
	if len(m.Entries) != 2 || m.Entries[0].Name != "file.txt" || m.Entries[1].Type != "directory" {
		t.Fatalf("entries = %+v", m.Entries)
	}

	reqs := srv.requests()
	if len(reqs) != 1 {
		t.Fatalf("requests = %d, want 1", len(reqs))
	}
	if reqs[0].method != http.MethodGet || reqs[0].escapedPath != "/api/contents/content" {
		t.Errorf("request = %s %s", reqs[0].method, reqs[0].escapedPath)
	}
	assertWire(t, reqs[0], 2)
}

// TestListTrailingSlashAndLeadingSlash checks remote paths are stripped on both
// ends and are relative to the VM root (content == /content).
func TestListTrailingSlashAndLeadingSlash(t *testing.T) {
	srv := newFakeContents(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"name": "content", "type": "directory"})
	})
	c := mustClient(t, testConfig(srv.URL+"/"))

	if _, err := c.List(context.Background(), "/content/"); err != nil {
		t.Fatalf("List: %v", err)
	}
	if got := srv.requests()[0].escapedPath; got != "/api/contents/content" {
		t.Errorf("path = %q, want /api/contents/content", got)
	}
}

// TestDelete ports upstream tests/test_contents.py::test_rm_file.
func TestDelete(t *testing.T) {
	srv := newFakeContents(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	c := mustClient(t, testConfig(srv.URL))

	if err := c.Delete(context.Background(), "content/file.txt"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	reqs := srv.requests()
	if len(reqs) != 1 || reqs[0].method != http.MethodDelete || reqs[0].escapedPath != "/api/contents/content/file.txt" {
		t.Fatalf("requests = %+v", reqs)
	}
	if len(reqs[0].body) != 0 {
		t.Errorf("DELETE body = %q, want empty", reqs[0].body)
	}
	assertWire(t, reqs[0], 2)
}

// TestNotFoundIsTyped ports upstream tests/test_contents.py::test_404_error.
func TestNotFoundIsTyped(t *testing.T) {
	srv := newFakeContents(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusNotFound, map[string]any{"message": "not found"})
	})
	c := mustClient(t, testConfig(srv.URL))

	_, err := c.List(context.Background(), "nonexistent")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want errors.Is(err, ErrNotFound)", err)
	}
	if strings.Contains(err.Error(), testToken) {
		t.Errorf("error leaked token: %q", err.Error())
	}
	if err := c.Delete(context.Background(), "nonexistent"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Delete err = %v, want ErrNotFound", err)
	}
}

// TestReadBase64 ports upstream tests/test_contents.py::test_download_file.
func TestReadBase64(t *testing.T) {
	want := []byte("Hello world!")
	srv := newFakeContents(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"name":    "test.txt",
			"type":    "file",
			"format":  "base64",
			"content": base64.StdEncoding.EncodeToString(want),
		})
	})
	c := mustClient(t, testConfig(srv.URL))

	m, err := c.Read(context.Background(), "content/test.txt")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if m.Format != "base64" || m.Type != "file" {
		t.Fatalf("model = %+v", m)
	}
	if !bytes.Equal(m.Content, want) {
		t.Fatalf("content = %q, want %q", m.Content, want)
	}
	reqs := srv.requests()
	if len(reqs) != 1 || reqs[0].method != http.MethodGet || reqs[0].escapedPath != "/api/contents/content/test.txt" {
		t.Fatalf("requests = %+v", reqs)
	}
	assertWire(t, reqs[0], 3)
	if reqs[0].query.Get("content") != "1" {
		t.Errorf("content param = %q, want 1", reqs[0].query.Get("content"))
	}
}

// TestReadJSONFormat ports upstream
// tests/test_contents.py::test_download_notebook_json_format.
func TestReadJSONFormat(t *testing.T) {
	doc := map[string]any{
		"cells": []any{
			map[string]any{"cell_type": "markdown", "metadata": map[string]any{}, "source": []any{"# Demo"}},
			map[string]any{"cell_type": "code", "execution_count": 1, "metadata": map[string]any{}, "outputs": []any{}, "source": []any{"x = 42\n", "print(x)"}},
		},
		"metadata":       map[string]any{"kernelspec": map[string]any{"display_name": "Python 3", "name": "python3"}},
		"nbformat":       4,
		"nbformat_minor": 5,
	}
	srv := newFakeContents(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"name": "demo.ipynb", "type": "notebook", "format": "json", "content": doc,
		})
	})
	c := mustClient(t, testConfig(srv.URL))

	m, err := c.Read(context.Background(), "content/demo.ipynb")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	want, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if string(m.Content) != string(want) {
		t.Fatalf("json content =\n%s\nwant\n%s", m.Content, want)
	}
	var decoded any
	if err := json.Unmarshal(m.Content, &decoded); err != nil {
		t.Fatalf("content is not valid JSON: %v", err)
	}
}

// TestReadTextFormat covers the "else assume text" branch of upstream
// contents.py::download.
func TestReadTextFormat(t *testing.T) {
	srv := newFakeContents(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"name": "notes.txt", "type": "file", "format": "text", "content": "héllo\nworld",
		})
	})
	c := mustClient(t, testConfig(srv.URL))

	m, err := c.Read(context.Background(), "content/notes.txt")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if string(m.Content) != "héllo\nworld" {
		t.Fatalf("content = %q", m.Content)
	}
}

// TestReadDirectoryIsTyped covers upstream's IsADirectoryError branch with a
// typed Go error.
func TestReadDirectoryIsTyped(t *testing.T) {
	srv := newFakeContents(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"name": "content", "type": "directory", "content": []any{}})
	})
	c := mustClient(t, testConfig(srv.URL))

	if _, err := c.Read(context.Background(), "content"); !errors.Is(err, ErrIsDirectory) {
		t.Fatalf("err = %v, want ErrIsDirectory", err)
	}
}

// TestWriteChunked ports upstream tests/test_contents.py::test_upload_large_file_in_chunks
// (PR #272): a file that does not fit in one request is sent as chunk 1, 2, …,
// with the LAST data chunk marked -1 and no empty trailing PUT (S-2).
func TestWriteChunked(t *testing.T) {
	data := []byte("0123456789abcdefghijklmnopqrstuvwxyz")
	var got bytes.Buffer
	srv := newFakeContents(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"name": "test.txt", "type": "file"})
	})
	c := smallBudgetClient(t, testConfig(srv.URL), "content/test.txt", 18)

	if err := c.Write(context.Background(), "content/test.txt", data, 10); err != nil {
		t.Fatalf("Write: %v", err)
	}

	reqs := srv.requests()
	var puts []recordedRequest
	for _, req := range reqs {
		if req.method == http.MethodPut {
			puts = append(puts, req)
		}
	}
	if len(puts) != 4 { // 36 bytes / 10 => 4 data chunks, last one finalised
		t.Fatalf("PUTs = %d, want 4 (all requests: %+v)", len(puts), reqs)
	}
	// The final optional GET checks a server-reported size; it must not send
	// the token as a header (AUDIT-02 F-1).
	for _, req := range reqs {
		assertWire(t, req, 2)
	}
	var chunks []int
	for _, req := range puts {
		if req.escapedPath != "/api/contents/content/test.txt" {
			t.Fatalf("request = %s %s", req.method, req.escapedPath)
		}
		assertWire(t, req, 2)
		if ct := req.header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type = %q", ct)
		}
		p := chunkPayload(t, req.body)
		if p.Name != "test.txt" || p.Path != "content/test.txt" || p.Type != "file" || p.Format != "base64" {
			t.Errorf("payload metadata = %+v", p)
		}
		chunks = append(chunks, p.Chunk)
		b, err := base64.StdEncoding.DecodeString(p.Content)
		if err != nil {
			t.Fatalf("bad base64 in chunk %d: %v", p.Chunk, err)
		}
		got.Write(b)
	}
	wantChunks := []int{1, 2, 3, -1} // 36 bytes / 10 => 4 chunks, last marked -1
	if fmt.Sprint(chunks) != fmt.Sprint(wantChunks) {
		t.Errorf("chunks = %v, want %v", chunks, wantChunks)
	}
	if !bytes.Equal(got.Bytes(), data) {
		t.Errorf("uploaded = %q, want %q", got.Bytes(), data)
	}
}

// TestWriteRejectedFirstChunk ports upstream
// tests/test_contents.py::test_rejected_first_chunk_raises_original_error (PR
// #272): a runtime that refuses chunk 1 wrote nothing, so the plain typed
// error is kept and no incomplete-upload error is manufactured.
func TestWriteRejectedFirstChunk(t *testing.T) {
	data := []byte("Hello upload! - a payload longer than a tiny chunk size")
	calls := 0
	srv := newFakeContents(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"message": "chunked upload unsupported"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"name": "test.txt"})
	})
	c := smallBudgetClient(t, testConfig(srv.URL), "content/test.txt", 18)

	err := c.Write(context.Background(), "content/test.txt", data, 8)
	var se *StatusError
	if !errors.As(err, &se) || se.Status != http.StatusBadRequest {
		t.Fatalf("err = %v (%T), want StatusError 400", err, err)
	}
	if errors.Is(err, ErrIncompleteUpload) {
		t.Fatal("a refused first chunk must not be reported as an incomplete upload")
	}
	if calls != 1 {
		t.Fatalf("server calls = %d, want 1", calls)
	}
}

// TestWriteStreamSingleShot ports upstream
// tests/test_contents.py::test_upload_that_fits_is_one_request (PR #272): a
// small file is one chunk:1 PUT, so the unproven empty chunk:-1 is never sent.
func TestWriteStreamSingleShot(t *testing.T) {
	data := bytes.Repeat([]byte("x"), 25)
	srv := newFakeContents(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{})
	})
	c := mustClient(t, testConfig(srv.URL))

	if err := c.WriteStream(context.Background(), "content/blob.bin", bytes.NewReader(data), 7); err != nil {
		t.Fatalf("WriteStream: %v", err)
	}
	reqs := srv.requests()
	if len(reqs) != 1 {
		t.Fatalf("requests = %d, want 1 (single-shot)", len(reqs))
	}
	p := chunkPayload(t, reqs[0].body)
	if p.Chunk != 1 {
		t.Errorf("chunk = %d, want 1", p.Chunk)
	}
	b, err := base64.StdEncoding.DecodeString(p.Content)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, data) {
		t.Errorf("uploaded %d bytes, want %d", len(b), len(data))
	}
	assertWire(t, reqs[0], 2)
}

// TestReadStream verifies the io.Writer download helper: content is written to
// dst and not retained in the model.
func TestReadStream(t *testing.T) {
	want := bytes.Repeat([]byte("streamed"), 16)
	srv := newFakeContents(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"name": "blob.bin", "type": "file", "format": "base64",
			"content": base64.StdEncoding.EncodeToString(want),
		})
	})
	c := mustClient(t, testConfig(srv.URL))

	var dst bytes.Buffer
	m, err := c.ReadStream(context.Background(), "content/blob.bin", &dst)
	if err != nil {
		t.Fatalf("ReadStream: %v", err)
	}
	if !bytes.Equal(dst.Bytes(), want) {
		t.Fatalf("streamed %d bytes, want %d", dst.Len(), len(want))
	}
	if len(m.Content) != 0 {
		t.Errorf("model retained %d content bytes in streaming mode", len(m.Content))
	}
}

// P3-7: on the dst path the JSON string content is unescaped incrementally
// (jsonStringStreamReader over the model scanner) instead of being
// unmarshalled into a second full-size string. Escaped payloads must
// decode byte-identically to the retained path: base64 with a \u escape,
// plain text with quote/backslash escapes, and a surrogate pair (U+1F600)
// in text. The P3-7 completion must also handle "content" BEFORE "format"
// (the scanner spools until the format is known), on both the streaming
// and retained paths.
func TestDecodeModelStreamsEscapedStringContent(t *testing.T) {
	b64Body := "{\"name\":\"f\",\"type\":\"file\",\"format\":\"base64\",\"content\":\"\\u0061Gk=\"}"
	var b64Dst bytes.Buffer
	m, err := decodeModel(strings.NewReader(b64Body), &b64Dst)
	if err != nil {
		t.Fatalf("decodeModel base64-escaped: %v", err)
	}
	if b64Dst.String() != "hi" {
		t.Errorf("base64 stream = %q, want %q", b64Dst.String(), "hi")
	}
	if !m.ContentPresent() || len(m.Content) != 0 {
		t.Errorf("streaming model: present=%v retained=%d bytes, want present with none retained", m.ContentPresent(), len(m.Content))
	}

	// Text: ab"c\d plus U+1F600 (surrogate pair) written with escapes.
	textBody := "{\"name\":\"f\",\"type\":\"file\",\"format\":\"text\",\"content\":\"ab\\\"c\\\\d\\uD83D\\uDE00e\"}"
	var textDst bytes.Buffer
	if _, err := decodeModel(strings.NewReader(textBody), &textDst); err != nil {
		t.Fatalf("decodeModel text-escaped: %v", err)
	}
	if want := "ab\"c\\d\U0001F600e"; textDst.String() != want {
		t.Errorf("text stream = %q, want %q", textDst.String(), want)
	}

	// Content before format (spool path): same escaped payloads, keys in
	// the other order (Go map marshalling in the fakes emits this order).
	b64FirstBody := "{\"name\":\"f\",\"content\":\"\\u0061Gk=\",\"format\":\"base64\",\"type\":\"file\"}"
	var b64FirstDst bytes.Buffer
	m2, err := decodeModel(strings.NewReader(b64FirstBody), &b64FirstDst)
	if err != nil {
		t.Fatalf("decodeModel base64 content-first: %v", err)
	}
	if b64FirstDst.String() != "hi" {
		t.Errorf("base64 content-first stream = %q, want %q", b64FirstDst.String(), "hi")
	}
	if m2.Format != "base64" || !m2.ContentPresent() || len(m2.Content) != 0 {
		t.Errorf("content-first model: format=%q present=%v retained=%d bytes", m2.Format, m2.ContentPresent(), len(m2.Content))
	}

	textFirstBody := "{\"content\":\"ab\\\"c\\\\d\\uD83D\\uDE00e\",\"format\":\"text\",\"name\":\"f\",\"type\":\"file\"}"
	var textFirstDst bytes.Buffer
	if _, err := decodeModel(strings.NewReader(textFirstBody), &textFirstDst); err != nil {
		t.Fatalf("decodeModel text content-first: %v", err)
	}
	if want := "ab\"c\\d\U0001F600e"; textFirstDst.String() != want {
		t.Errorf("text content-first stream = %q, want %q", textFirstDst.String(), want)
	}

	// Retained path with content before format: decoded bytes land in
	// Model.Content (spool replay), as before the scanner.
	m3, err := decodeModel(strings.NewReader(b64FirstBody), nil)
	if err != nil {
		t.Fatalf("decodeModel retained content-first: %v", err)
	}
	if string(m3.Content) != "hi" || !m3.ContentPresent() {
		t.Errorf("retained content-first: content=%q present=%v, want %q present", m3.Content, m3.ContentPresent(), "hi")
	}

	// An invalid escape on the streaming path is an error, not silent data.
	badBody := `{"name":"f","type":"file","format":"text","content":"a\xb"}`
	var badDst bytes.Buffer
	if _, err := decodeModel(strings.NewReader(badBody), &badDst); err == nil {
		t.Errorf("invalid escape decoded without error (dst=%q)", badDst.String())
	}
	// And on the spool path (content before format).
	badFirstBody := `{"content":"a\xb","format":"text","name":"f","type":"file"}`
	var badFirstDst bytes.Buffer
	if _, err := decodeModel(strings.NewReader(badFirstBody), &badFirstDst); err == nil {
		t.Errorf("invalid escape (content-first) decoded without error (dst=%q)", badFirstDst.String())
	}
}

// TestReadStreamLargeContentFirst covers a >1MiB base64 string-content
// download with "content" before "format" on the wire: bytes must arrive
// at dst exactly and nothing may be retained in the model (P3-7 spool
// path at scale; the explicit wire order does not rely on map sorting).
func TestReadStreamLargeContentFirst(t *testing.T) {
	want := make([]byte, (1<<20)+12345)
	for i := range want {
		want[i] = byte(i % 251)
	}
	encoded := base64.StdEncoding.EncodeToString(want)
	srv := newFakeContents(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"name":"big.bin","type":"file","content":%q,"format":"base64","size":%d}`, encoded, len(want))
	})
	c := mustClient(t, testConfig(srv.URL))

	var dst bytes.Buffer
	m, err := c.ReadStream(context.Background(), "content/big.bin", &dst)
	if err != nil {
		t.Fatalf("ReadStream large: %v", err)
	}
	if !bytes.Equal(dst.Bytes(), want) {
		t.Fatalf("streamed %d bytes, want %d identical bytes", dst.Len(), len(want))
	}
	if len(m.Content) != 0 {
		t.Errorf("model retained %d content bytes in streaming mode", len(m.Content))
	}
	if m.Size == nil || *m.Size != int64(len(want)) {
		t.Errorf("model size = %v, want %d", m.Size, len(want))
	}
}

// TestPathEncoding guards doc 02 §3.8 path handling: strip outer slashes,
// percent-encode each segment, keep internal '/' characters.
func TestPathEncoding(t *testing.T) {
	srv := newFakeContents(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"type": "file"})
	})
	c := mustClient(t, testConfig(srv.URL))

	remote := "/content/dir with space/has#hash?q=1/naïve.txt/"
	if _, err := c.List(context.Background(), remote); err != nil {
		t.Fatalf("List: %v", err)
	}
	got := srv.requests()[0].escapedPath
	want := "/api/contents/content/dir%20with%20space/has%23hash%3Fq=1/na%C3%AFve.txt"
	if got != want {
		t.Errorf("escaped path = %q, want %q", got, want)
	}
}

// TestStatusError checks the typed error for non-404 failures.
func TestStatusError(t *testing.T) {
	srv := newFakeContents(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"message": "boom"})
	})
	c := mustClient(t, testConfig(srv.URL))

	_, err := c.List(context.Background(), "content")
	var se *StatusError
	if !errors.As(err, &se) || se.Status != http.StatusInternalServerError {
		t.Fatalf("err = %v (%T), want StatusError 500", err, err)
	}
	if se.Op != "list" {
		t.Errorf("op = %q, want list", se.Op)
	}
}

// TestSecretsNeverLeak checks errors and logs across all failure paths.
func TestSecretsNeverLeak(t *testing.T) {
	srv := newFakeContents(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "boom") {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("token=" + testToken))
		}
		w.WriteHeader(http.StatusNoContent)
	})
	var logs bytes.Buffer
	cfg := testConfig(srv.URL)
	cfg.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	c := mustClient(t, cfg)

	_, err := c.List(context.Background(), "boom")
	if err == nil {
		t.Fatal("expected error")
	}
	for _, s := range []string{err.Error(), logs.String()} {
		if strings.Contains(s, testToken) {
			t.Errorf("secret leaked: %q", s)
		}
	}

	// Network failures from net/http embed the URL (including the token query
	// parameter) in *url.Error; our error must not forward that string.
	srv.Close()
	_, err = c.List(context.Background(), "content")
	if err == nil {
		t.Fatal("expected transport error after server close")
	}
	if strings.Contains(err.Error(), testToken) || strings.Contains(err.Error(), "colab-runtime-proxy-token") {
		t.Errorf("transport error leaked token: %q", err.Error())
	}
}

// TestContextTimeout verifies explicit, context-driven deadlines.
func TestContextTimeout(t *testing.T) {
	srv := newFakeContents(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(400 * time.Millisecond)
		writeJSON(w, http.StatusOK, map[string]any{})
	})
	c := mustClient(t, testConfig(srv.URL))

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := c.List(ctx, "content")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	if strings.Contains(err.Error(), testToken) {
		t.Errorf("timeout error leaked token: %q", err.Error())
	}
}

// TestNewValidation checks constructor validation and defaults.
func TestNewValidation(t *testing.T) {
	for _, bad := range []string{"", "://bad", "ftp://host", "http://"} {
		if _, err := New(Config{BaseURL: bad}); err == nil {
			t.Errorf("New(%q) succeeded, want error", bad)
		}
	}
	c, err := New(Config{BaseURL: "https://example.invalid/"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if c == nil {
		t.Fatal("nil client")
	}
}

// TestModelJSONRoundTrip checks the model stays compatible with Jupyter's
// contents API JSON shape.
func TestModelJSONRoundTrip(t *testing.T) {
	raw := []byte(`{"name":"content","type":"directory","content":[{"name":"a.txt","type":"file","format":"text","content":"hello"}]}`)
	var m Model
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if len(m.Entries) != 1 || m.Entries[0].Name != "a.txt" || string(m.Entries[0].Content) != "hello" {
		t.Fatalf("model = %+v", m)
	}
	out, err := json.Marshal(&m)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var back Model
	if err := json.Unmarshal(out, &back); err != nil {
		t.Fatalf("round-trip Unmarshal: %v", err)
	}
	if len(back.Entries) != 1 || string(back.Entries[0].Content) != "hello" {
		t.Fatalf("round-trip model = %+v", back)
	}
}

// P3-10(a): UnmarshalJSON rejects trailing non-whitespace data after the
// object (encoding/json.Unmarshal parity), including after an empty
// object; trailing whitespace stays valid.
func TestModelUnmarshalRejectsTrailingData(t *testing.T) {
	for _, raw := range []string{
		`{"name":"a"}garbage`,
		`{}garbage`,
		`{"name":"a"} {"name":"b"}`,
	} {
		var m Model
		err := json.Unmarshal([]byte(raw), &m)
		if err == nil {
			t.Errorf("Unmarshal(%q) succeeded; want trailing-data rejection", raw)
		}
		// Note: encoding/json.Unmarshal pre-validates the whole input
		// (checkValid) before calling UnmarshalJSON, so the error text
		// for trailing garbage is the stdlib's, not decodeModelExact's
		// "trailing data" error. Rejection is the contract either way;
		// decodeModelExact's own EOF check covers direct callers.
	}
	var ok Model
	if err := json.Unmarshal([]byte("{\"name\":\"a\"} \n\t"), &ok); err != nil {
		t.Fatalf("Unmarshal with trailing whitespace: %v; want success", err)
	}
	if ok.Name != "a" {
		t.Fatalf("model = %+v, want name a", ok)
	}
}

// P3-10(b): captureRawValue matches bracket types with a stack — a
// mismatched closer errors immediately at capture, while correctly
// nested values (including brackets inside strings) still decode.
func TestDecodeModelMismatchedBracketsErrorAtCapture(t *testing.T) {
	for _, body := range []string{
		`{"name":"f","content":[1,2},"type":"file"}`,
		`{"name":"f","content":{"a":[1,2}},"type":"file"}`,
	} {
		if _, err := decodeModel(strings.NewReader(body), nil); err == nil {
			t.Errorf("decodeModel(%s) succeeded; want mismatched-bracket error", body)
		} else if !strings.Contains(err.Error(), "malformed JSON value") {
			t.Errorf("decodeModel(%s) error = %v; want malformed JSON value", body, err)
		}
	}

	// Valid nesting, with bracket characters inside a string value.
	body := `{"name":"f","type":"notebook","content":{"cells":[{"source":"} ] {"}]}}`
	m, err := decodeModel(strings.NewReader(body), nil)
	if err != nil {
		t.Fatalf("decodeModel valid nested brackets: %v", err)
	}
	if len(m.Raw) == 0 {
		t.Fatalf("valid nested content not captured as Raw: %+v", m)
	}
}

// deadlineThenReader yields data once, then fails every later read with
// err — a stand-in for a request context expiring mid-stream (P3-10c).
type deadlineThenReader struct {
	data []byte
	err  error
}

func (r *deadlineThenReader) Read(p []byte) (int, error) {
	if len(r.data) > 0 {
		n := copy(p, r.data)
		r.data = r.data[n:]
		return n, nil
	}
	return 0, r.err
}

// P3-10(c): truncation by a non-EOF read error (here the request context
// deadline) preserves the error chain through errors.Is, while keeping
// the "truncated" message prefix — in both the string-stream path and
// the \u-escape path. (A plain EOF truncation must NOT wrap io.EOF, or
// io.Copy would mistake it for a clean end of string; that behaviour is
// pinned by the existing truncated-stream tests.)
func TestDecodeModelTruncationPreservesDeadlineChain(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{"string stream", `{"format":"text","content":"abc`, "contents: truncated JSON string"},
		{"unicode escape", `{"format":"text","content":"a\u00`, "truncated \\u escape"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &deadlineThenReader{data: []byte(tc.body), err: context.DeadlineExceeded}
			var dst bytes.Buffer
			_, err := decodeModel(r, &dst)
			if err == nil {
				t.Fatalf("decodeModel(%s) succeeded truncated; want deadline error", tc.body)
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("error = %v; want errors.Is(err, context.DeadlineExceeded)", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v; want message containing %q", err, tc.want)
			}
		})
	}
}
