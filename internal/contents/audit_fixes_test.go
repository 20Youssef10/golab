package contents

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestClient(t *testing.T, handler func(http.ResponseWriter, *http.Request)) (*client, *fakeContents) {
	t.Helper()
	f := newFakeContents(t, handler)
	c, err := New(testConfig(f.URL))
	if err != nil {
		t.Fatal(err)
	}
	return c.(*client), f
}

// BE-28: captureRawValue had no nesting cap (unlike skipValue). A deeply
// nested JSON-format content value must be refused, not recursed into until
// the process dies.
func TestDecodeModelRejectsDeeplyNestedRawContent(t *testing.T) {
	deep := `{"type":"file","format":"json","content":` + strings.Repeat(`{"a":`, maxRawValueDepth+5) + `1` + strings.Repeat(`}`, maxRawValueDepth+5) + `}`
	_, err := decodeModel(strings.NewReader(deep), nil)
	if err == nil || !strings.Contains(err.Error(), "nested too deeply") {
		t.Fatalf("deeply nested raw content: err = %v, want a nesting error", err)
	}
	// One level under the cap is accepted and retained as the raw document.
	ok := `{"type":"file","format":"json","content":` + strings.Repeat(`{"a":`, maxRawValueDepth-1) + `1` + strings.Repeat(`}`, maxRawValueDepth-1) + `}`
	m, err := decodeModel(strings.NewReader(ok), nil)
	if err != nil {
		t.Fatalf("content within the depth cap rejected: %v", err)
	}
	if len(m.Raw) == 0 {
		t.Fatal("raw JSON content within the cap was not retained")
	}
}

// BE-28: a raw content value larger than MaxRawValueBytes is refused instead
// of being buffered without bound.
func TestDecodeModelRejectsOversizedRawContent(t *testing.T) {
	old := maxRawValueBytes
	maxRawValueBytes = func() int { return 1 << 10 }
	defer func() { maxRawValueBytes = old }()
	big := `{"type":"file","format":"json","content":{"k":"` + strings.Repeat("a", 4096) + `"}}`
	_, err := decodeModel(strings.NewReader(big), nil)
	if err == nil || !errors.Is(err, ErrRawValueTooLarge) {
		t.Fatalf("oversized raw content: err = %v, want ErrRawValueTooLarge", err)
	}
}

// BE-29: only the directory helpers normalised remote paths; direct List,
// Read, ReadStream, Delete, Write and WriteStream callers could pass "..",
// "\" or NUL straight into the request line. Every exported entry point must
// refuse them before any request is sent.
func TestExportedMethodsRefuseUnsafeRemotePaths(t *testing.T) {
	unsafe := []string{"../etc/passwd", "content/../../x", "..", "content\\x", "content\x00y"}
	for _, p := range unsafe {
		c, f := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})
		ctx := context.Background()
		calls := map[string]func() error{
			"List":       func() error { _, err := c.List(ctx, p); return err },
			"Read":       func() error { _, err := c.Read(ctx, p); return err },
			"ReadStream": func() error { _, err := c.ReadStream(ctx, p, &bytes.Buffer{}); return err },
			"Delete":     func() error { return c.Delete(ctx, p) },
			"Write":      func() error { return c.Write(ctx, p, []byte("x"), 0) },
			"WriteStream": func() error {
				return c.WriteStream(ctx, p, bytes.NewReader([]byte("x")), 0)
			},
		}
		for name, call := range calls {
			err := call()
			if err == nil || !errors.Is(err, ErrUnsafePath) {
				t.Errorf("%s(%q) err = %v, want ErrUnsafePath", name, p, err)
			}
		}
		if n := len(f.requests()); n != 0 {
			t.Fatalf("%q: %d request(s) reached the transport for an unsafe path", p, n)
		}
	}
}

// Valid paths keep working, with or without the leading slash.
func TestExportedMethodsAcceptValidRemotePaths(t *testing.T) {
	c, f := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"name":"a.txt","path":"content/a.txt","type":"file","size":1,"format":"text","content":"x"}`))
	})
	for _, p := range []string{"content/a.txt", "/content/a.txt"} {
		if _, err := c.List(context.Background(), p); err != nil {
			t.Fatalf("List(%q): %v", p, err)
		}
	}
	reqs := f.requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	for _, r := range reqs {
		if r.escapedPath != "/api/contents/content/a.txt" {
			t.Fatalf("escaped path = %q", r.escapedPath)
		}
	}
}

// BE-30: the upload walkers ignored MaxRecursionDepth (only DownloadDir
// enforced it). A tree deeper than the limit must fail with ErrMaxDepth
// before the over-deep entry is uploaded, in both sequential and parallel mode.
func TestUploadDirEnforcesMaxRecursionDepth(t *testing.T) {
	root := t.TempDir()
	deep := root
	levels := 0
	for ; levels <= MaxRecursionDepth; levels++ {
		deep = filepath.Join(deep, fmt.Sprintf("d%d", levels))
	}
	if err := os.MkdirAll(deep, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deep, "f.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, jobs := range []int{1, 4} {
		c, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})
		_, err := c.UploadDirJobs(context.Background(), root, "content/up", jobs)
		if err == nil || !errors.Is(err, ErrMaxDepth) {
			t.Fatalf("jobs=%d: err = %v, want ErrMaxDepth", jobs, err)
		}
	}
	// A tree within the limit uploads completely (one file at the bottom).
	shallow := t.TempDir()
	if err := os.MkdirAll(filepath.Join(shallow, "a", "b"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shallow, "a", "b", "f.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	n, err := c.UploadDirJobs(context.Background(), shallow, "content/up", 1)
	if err != nil || n != 1 {
		t.Fatalf("shallow upload: n=%d err=%v", n, err)
	}
}

// BE-31: when the temp-file spool cannot be created the spool silently fell
// back to an UNBOUNDED in-memory buffer. The fallback must stay bounded.
func TestContentSpoolMemoryFallbackIsBounded(t *testing.T) {
	// No temp file can be created: the streaming spool must fall back to a
	// BOUNDED memory buffer (the retained Read path, init(false), is not
	// subject to the cap by design).
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing-dir"))
	sp := &contentSpool{}
	sp.init(true)
	if sp.file != nil {
		t.Fatal("precondition: expected the temp-file creation to fail")
	}
	if _, err := sp.writer().Write([]byte("small")); err != nil {
		t.Fatalf("small write: %v", err)
	}
	buf := make([]byte, 1<<20)
	var err error
	for i := 0; i < maxSpoolMemoryBytes/(1<<20)+2 && err == nil; i++ {
		_, err = sp.writer().Write(buf)
	}
	if err == nil || !errors.Is(err, ErrSpoolMemoryExceeded) {
		t.Fatalf("err = %v, want ErrSpoolMemoryExceeded", err)
	}
	if sp.buf.Len() > maxSpoolMemoryBytes+(1<<20) {
		t.Fatalf("memory spool retained %d bytes", sp.buf.Len())
	}
}

// BE-32: a seekable source whose file GROWS between the size probe and the
// read could be single-shot with more bytes than the request cap allows.
// It must instead take the chunked path (or fail), never an oversized PUT.
func TestWriteStreamGrowingSeekableSourceIsNotOversized(t *testing.T) {
	c, f := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			// Verification GET: the server reports the real (grown) size.
			_, _ = w.Write([]byte(`{"name":"grow.bin","path":"content/grow.bin","type":"file","size":1200}`))
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	// Make the single-shot budget tiny so the test does not need 100 MiB.
	old := c.maxRequestBytes
	c.maxRequestBytes = 4 << 10
	defer func() { c.maxRequestBytes = old }()
	const chunkSize = 512
	payload := bytes.Repeat([]byte("a"), 600)
	g := &growingReader{Reader: bytes.NewReader(append(append([]byte(nil), payload...), bytes.Repeat([]byte("b"), 600)...)), reported: int64(len(payload))}
	if err := c.WriteStream(context.Background(), "content/grow.bin", g, chunkSize); err != nil {
		t.Fatalf("WriteStream: %v", err)
	}
	reqs := f.requests()
	if len(reqs) < 2 {
		t.Fatalf("growing source was sent in %d request(s); want the chunked path", len(reqs))
	}
	for _, r := range reqs {
		if len(r.body) > c.maxRequestBytes {
			t.Fatalf("a single request carried %d bytes, over the %d-byte cap", len(r.body), c.maxRequestBytes)
		}
	}
}

// growingReader reports a stale (smaller) size while yielding more bytes.
type growingReader struct {
	*bytes.Reader
	reported int64
	pos      int64
}

func (g *growingReader) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		return g.pos, nil
	case io.SeekEnd:
		return g.reported, nil // stale size: smaller than the real content
	default:
		g.pos = offset
		return g.Reader.Seek(offset, io.SeekStart)
	}
}

// BE-33: the hand-assembled chunk body must be byte-for-byte identical to
// the json.Marshal output it replaces — the wire format is pinned.
func TestUploadChunkBodyMatchesJSONMarshal(t *testing.T) {
	for _, data := range [][]byte{nil, []byte("hello"), bytes.Repeat([]byte{0, 1, 2, 0xff, '"', '\\'}, 1000)} {
		for _, chunk := range []int{1, 2, -1} {
			want, err := json.Marshal(struct {
				Name    string `json:"name"`
				Path    string `json:"path"`
				Type    string `json:"type"`
				Format  string `json:"format"`
				Content string `json:"content"`
				Chunk   int    `json:"chunk"`
			}{
				Name: "n\"ame", Path: "content/dir/n\"ame", Type: "file", Format: "base64",
				Content: base64.StdEncoding.EncodeToString(data), Chunk: chunk,
			})
			if err != nil {
				t.Fatal(err)
			}
			got, err := uploadChunkBody("content/dir/n\"ame", data, chunk)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("chunk=%d len=%d\n got: %.120s\nwant: %.120s", chunk, len(data), got, want)
			}
		}
	}
}

// BE-36: uploadOne must refuse a path whose final element is a symlink
// (swapped in after the walk's Lstat), not follow it.
func TestUploadOneRefusesSymlinkedFile(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real.txt")
	if err := os.WriteFile(real, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link.txt")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	c, f := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	err := c.uploadOne(context.Background(), root, link, "content/link.txt")
	if err == nil {
		t.Fatal("symlinked file was followed and uploaded")
	}
	if n := len(f.requests()); n != 0 {
		t.Fatalf("%d request(s) sent for a symlinked file", n)
	}
}
