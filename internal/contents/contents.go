package contents

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/20Youssef10/golab/internal/logx"
)

// DefaultChunkSize is used when Write or WriteStream is called with a
// non-positive chunk size. A smaller value sends more PUTs; a larger one uses
// more memory per chunk.
const DefaultChunkSize = 1 << 20 // 1 MiB

// MaxRequestBytes is Colab's request-body ceiling (100 MiB). Content is sent
// base64-encoded inside JSON (4/3 of the file size), so a "small" upload is
// one that fits under this budget after encoding — roughly 75 MiB.
const MaxRequestBytes = 100 << 20 // 100 MiB

// UploadChunkSize is the chunk size for files too large for one request. A
// 64 MiB chunk is ~85 MiB encoded, comfortably inside MaxRequestBytes.
const UploadChunkSize = 64 << 20 // 64 MiB

// MaxRecursionDepth bounds recursive directory walks (upstream PR #267).
const MaxRecursionDepth = 64

// MaxRawValueBytes bounds the in-memory capture of a non-string JSON
// "content" value (a notebook's JSON document in "json" format). BE-28: the
// capture previously buffered whatever the endpoint sent; a hostile or
// malfunctioning response could grow the process without limit. A value over
// the cap fails with ErrRawValueTooLarge instead of being retained.
const MaxRawValueBytes = 64 << 20 // 64 MiB

// maxRawValueDepth mirrors the nesting cap skipValue applies, for captured
// values (BE-28): an unbounded container capture recursed (and buffered)
// through arbitrarily deep input.
const maxRawValueDepth = 1000

// maxSpoolMemoryBytes bounds the in-memory fallback of the content spool
// (BE-31). The retained Read path keeps its own unbounded buffer by design;
// only the streaming fallback, used when no temp file can be created, is
// capped so a download can never silently become an unbounded RAM copy.
const maxSpoolMemoryBytes = 64 << 20 // 64 MiB

// maxRawValueBytes is the effective raw-capture cap. Test seam with a
// production default so tests can lower it without uploading 64 MiB.
var maxRawValueBytes = func() int { return MaxRawValueBytes }

const (
	requestTimeout = 2 * time.Minute
	uploadTimeout  = 10 * time.Minute

	connectTimeout = 10 * time.Second
	tlsTimeout     = 10 * time.Second
	headerTimeout  = 30 * time.Second
	idleTimeout    = 90 * time.Second
)

var (
	// ErrNotFound means the remote file or directory does not exist (HTTP 404).
	ErrNotFound = errors.New("contents: file or directory not found")
	// ErrIsDirectory means a file-only operation was attempted on a directory.
	ErrIsDirectory = errors.New("contents: path is a directory")
	// ErrIncompleteUpload means a chunked upload failed after data may already
	// have been written remotely. Callers must not treat the remote file as
	// valid; see IncompleteUploadError for the number of chunks sent.
	ErrIncompleteUpload = errors.New("contents: incomplete upload")
	// ErrNotDirectory means UploadDir was given a non-directory source.
	ErrNotDirectory = errors.New("contents: source is not a directory")
	// ErrUnsafePath means a remote path or an untrusted remote entry name
	// contained traversal characters (.., /, \\, NUL).
	ErrUnsafePath = errors.New("contents: unsafe path")
	// ErrSymlink means a local symlink was found on a recursive transfer path.
	ErrSymlink = errors.New("contents: local symlink not allowed")
	// ErrMaxDepth means a recursive walk exceeded MaxRecursionDepth.
	ErrMaxDepth = errors.New("contents: maximum recursion depth exceeded")

	// ErrRawValueTooLarge means a JSON-format content value exceeded
	// MaxRawValueBytes and was not retained.
	ErrRawValueTooLarge = errors.New("contents: content value too large")

	// ErrSpoolMemoryExceeded means the streaming download had to fall back to
	// memory (no temp file could be created) and the content exceeded the
	// in-memory fallback cap.
	ErrSpoolMemoryExceeded = errors.New("contents: content exceeds in-memory fallback")
	// ErrMissingContent means a remote file model had no content field.
	ErrMissingContent = errors.New("contents: missing file content")
)

// IncompleteUploadError is returned when a chunked upload fails after the
// first chunk was accepted. The remote file may hold only part of the local
// data — even a failed chunk 1 may have been stored if only the response was
// lost. Only a redacted, token-free detail string is retained: the underlying
// transport error's text can embed the tokenised request URL.
type IncompleteUploadError struct {
	RemotePath string
	ChunksSent int
	Detail     string
}

func (e *IncompleteUploadError) Error() string {
	return fmt.Sprintf("contents: upload of %s incomplete after %d chunk(s): %s",
		logx.Redact(e.RemotePath), e.ChunksSent, e.Detail)
}

// Unwrap deliberately exposes only the sentinel, never the token-bearing
// cause, so errors.Is works without leaking a secret through the chain.
func (e *IncompleteUploadError) Unwrap() error { return ErrIncompleteUpload }

func describeUploadError(err error) string {
	if err == nil {
		return ""
	}
	// Only typed, token-free details from our own errors are rendered
	// verbatim. Anything else gets a defensive redaction pass; a refresh
	// callback's plain errors (e.g. "credential refresh denied") survive.
	var se *StatusError
	var te *TransportError
	switch {
	case errors.As(err, &se):
		return fmt.Sprintf("HTTP %d", se.Status)
	case errors.As(err, &te):
		return te.Error()
	case errors.Is(err, ErrNotFound):
		return ErrNotFound.Error()
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline exceeded"
	}
	return logx.Redact(err.Error())
}

// RefreshInfo carries a renewed data-plane credential for a long upload.
// An empty BaseURL leaves the current base URL unchanged.
type RefreshInfo struct {
	Token   logx.Secret
	BaseURL string
}

// TokenRefresher is called before every chunk after the first so an upload
// that outlives the runtime proxy token can pick up a renewed one (upstream
// PR #272). It must never return a token in an error message.
type TokenRefresher func(ctx context.Context) (RefreshInfo, error)

// Config holds the dependencies of a Contents API client. Token is the data-
// plane runtime-proxy token, never the control-plane OAuth bearer.
type Config struct {
	BaseURL    string
	Token      logx.Secret
	HTTPClient *http.Client
	Logger     *slog.Logger
	// RefreshToken, if set, is called before each chunk after the first.
	RefreshToken TokenRefresher
}

// Client is the subset of Jupyter's contents API needed by the CLI.
type Client interface {
	// List returns the model at remotePath. A directory model carries its
	// children in Model.Entries.
	List(ctx context.Context, remotePath string) (*Model, error)

	// Read returns the model at remotePath with decoded content: base64 is
	// decoded to bytes, json is re-encoded with two-space indentation, and all
	// other formats are treated as UTF-8 text.
	Read(ctx context.Context, remotePath string) (*Model, error)

	// Write uploads data. A file that fits in one request is one atomic
	// chunk:1 PUT; larger files use the Jupyter chunked protocol and surface
	// *IncompleteUploadError if any chunk fails (AUDIT-02 S-2).
	Write(ctx context.Context, remotePath string, data []byte, chunkSize int) error

	// Delete removes a file or directory.
	Delete(ctx context.Context, remotePath string) error

	// ReadStream is Read but streams decoded content into dst instead of
	// retaining it in Model.Content. A nil dst behaves like Read.
	ReadStream(ctx context.Context, remotePath string, dst io.Writer) (*Model, error)

	// WriteStream is Write but takes an io.Reader instead of a byte slice.
	WriteStream(ctx context.Context, remotePath string, src io.Reader, chunkSize int) error

	// Mkdir creates a remote directory with a model PUT.
	Mkdir(ctx context.Context, remotePath string) error

	// UploadDir recursively uploads a local directory tree, preserving empty
	// directories and skipping local symlinks; it returns the file count.
	// It uploads sequentially (jobs=1 semantics; see UploadDirJobs).
	UploadDir(ctx context.Context, localDir, remoteDir string) (int, error)

	// UploadDirJobs is UploadDir with bounded-concurrency file uploads.
	// jobs <= 1 keeps sequential upload order (directory creation is
	// de-duplicated within a single UploadDir/UploadDirJobs call).
	// With jobs > 1 directories are still created sequentially first;
	// files then upload through a worker pool where the first failure
	// stops new work from starting (in-flight uploads finish or are
	// cancelled) and is returned with the count completed so far.
	UploadDirJobs(ctx context.Context, localDir, remoteDir string, jobs int) (int, error)

	// DownloadDir recursively downloads a remote directory tree into a local
	// directory (including empty directories), or downloads a single remote file
	// when the target is not a directory. It returns the file count.
	DownloadDir(ctx context.Context, remotePath, localPath string) (int, error)
}

// StatusError reports a non-404, non-2xx response. It deliberately omits the
// response body and request URL: the URL carries the proxy token.
type StatusError struct {
	Op     string
	Status int
	Path   string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("contents: %s: HTTP %d", e.Op, e.Status)
}

// TransportError reports a failure to send a request or read its response.
// The underlying net/http error is available through Unwrap for errors.Is,
// but is never rendered into this error's message (it embeds the tokenised
// URL).
type TransportError struct {
	Op  string
	Err error
}

func (e *TransportError) Error() string { return fmt.Sprintf("contents: %s: request failed", e.Op) }
func (e *TransportError) Unwrap() error { return e.Err }

type client struct {
	// mu guards base and token: refreshTokenForChunk rewrites them while
	// concurrent transfers read them in send. Sharing one client across
	// concurrent uploads/downloads is supported only with this lock held
	// on every access to those two fields.
	mu              sync.RWMutex
	base            string
	token           logx.Secret
	http            *http.Client
	log             *slog.Logger
	refreshToken    TokenRefresher
	maxRequestBytes int           // tests may lower this to exercise chunking
	maxDepth        int           // tests may lower this to exercise the depth guard
	requestTimeout  time.Duration // per-request budget; tests may lower it
}

// reqTimeout returns the per-request budget, falling back to the package
// default for a zero-value client.
func (c *client) reqTimeout() time.Duration {
	if c.requestTimeout > 0 {
		return c.requestTimeout
	}
	return requestTimeout
}

// New validates cfg and returns a ready client. A nil HTTPClient gets one with
// explicit connect/TLS/header/idle timeouts; a supplied *http.Client is copied
// and given the same defaults for any unset timeout.
func New(cfg Config) (Client, error) {
	base := strings.TrimSpace(cfg.BaseURL)
	if base == "" {
		return nil, errors.New("contents: BaseURL is required")
	}
	u, err := url.Parse(base)
	if err != nil {
		return nil, fmt.Errorf("contents: invalid BaseURL: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("contents: BaseURL must be an http(s) URL with a host and no credentials, query or fragment")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = logx.Logger()
	}
	return &client{
		base:            strings.TrimRight(base, "/"),
		token:           cfg.Token,
		http:            cloneClient(cfg.HTTPClient),
		log:             logger,
		refreshToken:    cfg.RefreshToken,
		maxRequestBytes: MaxRequestBytes,
		maxDepth:        MaxRecursionDepth,
		requestTimeout:  requestTimeout,
	}, nil
}

func (c *client) List(ctx context.Context, remotePath string) (*Model, error) {
	return c.getModel(ctx, remotePath, false)
}

// getModel fetches a model, optionally asking for content. It is shared by
// List, the recursive walk and upload-size verification.
func (c *client) getModel(ctx context.Context, remotePath string, withContent bool) (*Model, error) {
	ctx, cancel := context.WithTimeout(ctx, c.reqTimeout())
	defer cancel()
	var extra url.Values
	if withContent {
		extra = url.Values{"content": {"1"}}
	}
	resp, err := c.send(ctx, "list", http.MethodGet, remotePath, extra, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return decodeModel(resp.Body, nil)
}

func (c *client) Read(ctx context.Context, remotePath string) (*Model, error) {
	return c.ReadStream(ctx, remotePath, nil)
}

func (c *client) ReadStream(ctx context.Context, remotePath string, dst io.Writer) (*Model, error) {
	ctx, cancel := context.WithTimeout(ctx, c.reqTimeout())
	defer cancel()
	resp, err := c.send(ctx, "read", http.MethodGet, remotePath,
		url.Values{"content": {"1"}}, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	m, err := decodeModel(resp.Body, dst)
	if err != nil {
		return nil, fmt.Errorf("contents: decode %s: %w", logx.Redact(remotePath), err)
	}
	if m.Type == "directory" {
		return nil, fmt.Errorf("%w: %s", ErrIsDirectory, logx.Redact(remotePath))
	}
	return m, nil
}

func (c *client) Delete(ctx context.Context, remotePath string) error {
	ctx, cancel := context.WithTimeout(ctx, c.reqTimeout())
	defer cancel()
	resp, err := c.send(ctx, "delete", http.MethodDelete, remotePath, nil, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return &TransportError{Op: "delete", Err: err}
	}
	return nil
}

func (c *client) Write(ctx context.Context, remotePath string, data []byte, chunkSize int) error {
	return c.WriteStream(ctx, remotePath, bytes.NewReader(data), chunkSize)
}

// WriteStream implements the safe upload policy of AUDIT-02 S-2 / upstream
// PR #272:
//
//   - A file that fits in one request is sent as ONE `chunk:1` PUT. That is the
//     upstream-proven behaviour and it is atomic: the remote file is either
//     replaced completely or left as it was. The unproven empty `chunk:-1`
//     finalisation is never used for small files.
//   - A larger file streams chunk:1, chunk:2, … with the last DATA chunk
//     marked -1 (no empty trailing PUT). Failed chunks after data was sent
//     produce *IncompleteUploadError, never a silent truncation.
//   - Every chunked upload ends with a verification GET: a failed GET or a
//     reported size that disagrees with the local length (or, for a source of
//     unknown length, with the bytes actually PUT) is a typed incomplete
//     upload. A server that reports no size cannot be verified from metadata.
//   - `Config.RefreshToken` is called before every chunk after the first so a
//     long upload survives proxy-token expiry.
func (c *client) WriteStream(ctx context.Context, remotePath string, src io.Reader, chunkSize int) error {
	if chunkSize <= 0 {
		chunkSize = DefaultChunkSize
	}
	if chunkSize > UploadChunkSize {
		chunkSize = UploadChunkSize
	}
	if !c.fitsOneRequest(remotePath, int64(chunkSize), -1) {
		return fmt.Errorf("contents: chunk size %d does not fit in one request", chunkSize)
	}
	ctx, cancel := context.WithTimeout(ctx, uploadTimeout)
	defer cancel()

	if size, ok := sourceSize(src); ok {
		if c.fitsOneRequest(remotePath, size, 1) {
			// Read one byte PAST the probed size so a source that grew after
			// the probe is detected rather than single-shot above the cap.
			data, err := io.ReadAll(io.LimitReader(src, size+1))
			if err != nil {
				return fmt.Errorf("contents: read upload data: %w", err)
			}
			if int64(len(data)) != size {
				// BE-32: the file changed under us. Never send an oversized
				// single PUT: rewind and stream the (now unknown-length)
				// source through the chunked path instead.
				if _, serr := src.(io.Seeker).Seek(0, io.SeekStart); serr != nil {
					return fmt.Errorf("contents: rewind changed upload source: %w", serr)
				}
				return c.writeChunks(ctx, remotePath, src, chunkSize, -1)
			}
			return c.singleShot(ctx, remotePath, data)
		}
		return c.writeChunks(ctx, remotePath, src, chunkSize, size)
	}

	// Non-seekable source: buffer up to one request's worth. If EOF arrives
	// inside the budget it is a small, atomic single-shot upload; otherwise
	// continue with the streaming path (the buffer becomes the first chunks).
	budget := c.maxRequestBytes - uploadEnvelopeSize(remotePath, 1)
	if budget < 1 {
		budget = 1
	}
	prefix, err := io.ReadAll(io.LimitReader(src, int64(budget)+1))
	if err != nil {
		return fmt.Errorf("contents: read upload data: %w", err)
	}
	if int64(len(prefix)) <= int64(budget) {
		return c.singleShot(ctx, remotePath, prefix)
	}
	return c.writeChunks(ctx, remotePath, io.MultiReader(bytes.NewReader(prefix), src), chunkSize, -1)
}

func (c *client) singleShot(ctx context.Context, remotePath string, data []byte) error {
	return c.putChunk(ctx, remotePath, data, 1)
}

// writeChunks streams src in chunkSize-sized PUTs. The last data chunk carries
// chunk:-1; "size" is the known content length or -1 when unknown.
func (c *client) writeChunks(ctx context.Context, remotePath string, src io.Reader, chunkSize int, size int64) error {
	// BE-33: two alternating chunk buffers instead of copy-on-read. Each read
	// fills the buffer NOT held by `current`/`next`, so a 64 MiB chunk is
	// never duplicated just to survive the next read.
	bufs := [2][]byte{make([]byte, chunkSize), make([]byte, chunkSize)}
	read := func(dst []byte) ([]byte, error) {
		n, err := io.ReadFull(src, dst)
		if n == 0 {
			return nil, err
		}
		return dst[:n], err
	}
	isEOF := func(err error) bool {
		return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
	}
	hardError := func(err error) bool { return err != nil && !isEOF(err) }

	current, readErr := read(bufs[0])
	if len(current) == 0 {
		if hardError(readErr) {
			return fmt.Errorf("contents: read upload data: %w", readErr)
		}
		// Empty file: one atomic chunk:1 PUT (never a lone chunk:-1).
		return c.singleShot(ctx, remotePath, nil)
	}
	if hardError(readErr) {
		return fmt.Errorf("contents: read upload data: %w", readErr)
	}

	// One-chunk lookahead: `current` is final exactly when the next read
	// produced no data. This marks the last DATA chunk -1 (no empty tail) and
	// also handles exact multiples of chunkSize correctly.
	next, nextErr := []byte(nil), error(nil)
	if !isEOF(readErr) {
		next, nextErr = read(bufs[1])
	}
	free := 0 // index of the buffer neither `current` nor `next` occupies
	sent := 0
	var bytesSent int64
	for {
		readFailed := hardError(nextErr)
		// A hard read error means we cannot know whether more data followed,
		// so never finalise on it: send what we have and report it incomplete.
		final := len(next) == 0 && !readFailed
		if sent > 0 {
			if err := c.refreshTokenForChunk(ctx); err != nil {
				return c.incomplete(remotePath, sent, "token refresh", err)
			}
		}
		marker := sent + 1
		if final {
			marker = -1
		}
		if err := c.putChunk(ctx, remotePath, current, marker); err != nil {
			return c.chunkFailure(remotePath, sent, err)
		}
		sent++
		bytesSent += int64(len(current))
		if final {
			break
		}
		if readFailed {
			return c.incomplete(remotePath, sent, "read upload data", nextErr)
		}
		current = next
		if isEOF(nextErr) {
			next, nextErr = nil, io.EOF // final data chunk; no further lookahead
		} else {
			next, nextErr = read(bufs[free])
			free ^= 1
		}
	}
	// A source of unknown length carries size = -1; the bytes actually PUT are
	// the only local measurement available for the final verification.
	expected := size
	if expected < 0 {
		expected = bytesSent
	}
	if err := c.verifyRemoteSize(ctx, remotePath, expected, sent); err != nil {
		return err
	}
	return nil
}

func (c *client) refreshTokenForChunk(ctx context.Context) error {
	if c.refreshToken == nil {
		return nil
	}
	info, err := c.refreshToken(ctx)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if info.Token.Reveal() != "" {
		c.token = info.Token
	}
	if base := strings.TrimSpace(info.BaseURL); base != "" {
		c.base = strings.TrimRight(base, "/")
	}
	return nil
}

// chunkFailure keeps the original error only when the very first chunk was
// explicitly refused (nothing can have been written). Every other failure is
// reported as a typed incomplete upload.
func (c *client) chunkFailure(remotePath string, sent int, err error) error {
	var se *StatusError
	rejected := errors.Is(err, ErrNotFound) ||
		(errors.As(err, &se) && se.Status >= 400 && se.Status < 500)
	if sent == 0 && rejected {
		return err
	}
	return c.incomplete(remotePath, sent, "chunk", err)
}

func (c *client) incomplete(remotePath string, sent int, op string, err error) error {
	return &IncompleteUploadError{
		RemotePath: remotePath,
		ChunksSent: sent,
		Detail:     op + ": " + describeUploadError(err),
	}
}

// verifyRemoteSize compares the server-reported model size with the expected
// local length. LIMITATION (BE-34): when the server reports no "size" the
// upload is reported as complete on the strength of the chunk PUTs alone —
// metadata cannot verify it. A SHA-256 round-trip would close that gap but
// needs a live probe of the Colab Contents API (HUMAN REQUIRED) before it
// can be enabled; callers that need byte-exact proof must read the file back.
// It compares the server-reported model size with the expected
// local length (known from the source, or the bytes actually PUT for a source
// of unknown length). A failed verification GET or a reported size that
// disagrees with the expected length is a loud incomplete upload; only a
// server that reports no size stays optimistic, because it cannot be verified
// from metadata. A live GET/SHA-256 probe (AUDIT-02 §2 item 4) remains HUMAN
// REQUIRED before declaring D-4 proven. Caveat (also noted in upstream PR
// #272): Jupyter reports os.lstat sizes, so an upload through a symlinked
// remote destination can look short.
func (c *client) verifyRemoteSize(ctx context.Context, remotePath string, expected int64, sent int) error {
	m, err := c.getModel(ctx, remotePath, false)
	if err != nil {
		return &IncompleteUploadError{
			RemotePath: remotePath,
			ChunksSent: sent,
			Detail:     "verify: " + describeUploadError(err),
		}
	}
	if m.Size == nil {
		return nil // no size reported: cannot verify; the live probe is HUMAN REQUIRED
	}
	if *m.Size != expected {
		return &IncompleteUploadError{
			RemotePath: remotePath,
			ChunksSent: sent,
			Detail:     fmt.Sprintf("verify: remote size %d does not match local size %d", *m.Size, expected),
		}
	}
	return nil
}

// sourceSize reports the remaining length of a seekable reader without moving
// its read offset.
func sourceSize(src io.Reader) (int64, bool) {
	s, ok := src.(io.Seeker)
	if !ok {
		return 0, false
	}
	cur, err := s.Seek(0, io.SeekCurrent)
	if err != nil {
		return 0, false
	}
	end, err := s.Seek(0, io.SeekEnd)
	if err != nil {
		_, _ = s.Seek(cur, io.SeekStart)
		return 0, false
	}
	if _, err := s.Seek(cur, io.SeekStart); err != nil {
		return 0, false
	}
	return end - cur, true
}

// uploadEnvelopeSize is the exact JSON body size of an empty upload payload
// for the given remote path and chunk marker.
func uploadEnvelopeSize(remotePath string, chunk int) int {
	clean := strings.Trim(remotePath, "/")
	body, err := json.Marshal(struct {
		Name    string `json:"name"`
		Path    string `json:"path"`
		Type    string `json:"type"`
		Format  string `json:"format"`
		Content string `json:"content"`
		Chunk   int    `json:"chunk"`
	}{Name: path.Base(clean), Path: clean, Type: "file", Format: "base64", Content: "", Chunk: chunk})
	if err != nil {
		return 0
	}
	return len(body)
}

// fitsOneRequest mirrors upstream's fits_in_one_request: base64 expands data
// to 4*ceil(n/3) bytes inside the JSON envelope.
func (c *client) fitsOneRequest(remotePath string, size int64, chunk int) bool {
	if c.maxRequestBytes <= 0 {
		return true
	}
	if size < 0 {
		return false
	}
	encoded := 4 * ((size + 2) / 3)
	return int64(uploadEnvelopeSize(remotePath, chunk))+encoded <= int64(c.maxRequestBytes)
}

func (c *client) putChunk(ctx context.Context, remotePath string, data []byte, chunk int) error {
	body, err := uploadChunkBody(remotePath, data, chunk)
	if err != nil {
		return fmt.Errorf("contents: encode upload chunk: %w", err)
	}
	resp, err := c.send(ctx, "write", http.MethodPut, remotePath, nil, bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return &TransportError{Op: "write", Err: err}
	}
	return nil
}

// uploadChunkBody builds the JSON body of one chunk PUT. It is byte-for-byte
// identical to json.Marshal of the former payload struct (field order name,
// path, type, format, content, chunk; the same string escaping) — the wire
// format is pinned — but without the intermediate copies Marshal made of a
// multi-megabyte base64 string (BE-33): the base64 text is encoded straight
// into the output buffer and only the two short path strings go through
// json.Marshal.
func uploadChunkBody(remotePath string, data []byte, chunk int) ([]byte, error) {
	clean := strings.Trim(remotePath, "/")
	nameJSON, err := json.Marshal(path.Base(clean))
	if err != nil {
		return nil, err
	}
	pathJSON, err := json.Marshal(clean)
	if err != nil {
		return nil, err
	}
	encLen := base64.StdEncoding.EncodedLen(len(data))
	out := make([]byte, 0, 72+len(nameJSON)+len(pathJSON)+encLen)
	out = append(out, `{"name":`...)
	out = append(out, nameJSON...)
	out = append(out, `,"path":`...)
	out = append(out, pathJSON...)
	out = append(out, `,"type":"file","format":"base64","content":"`...)
	start := len(out)
	out = out[:start+encLen]
	base64.StdEncoding.Encode(out[start:], data)
	out = append(out, `","chunk":`...)
	out = strconv.AppendInt(out, int64(chunk), 10)
	return append(out, '}'), nil
}

// send builds the exact wire request for the Contents API: paths are trimmed
// and percent-encoded segment by segment, and the only credential is the
// colab-runtime-proxy-token query parameter. authuser=0 is always present.
//
// BE-29: send is the single choke point every exported method goes through,
// so it is where the remote path is validated and normalised. Previously only
// the directory helpers did this, and direct List/Read/Delete/Write callers
// could put "..", a backslash or a NUL on the request line.
func (c *client) send(ctx context.Context, op, method, remotePath string, extra url.Values, body io.Reader) (*http.Response, error) {
	clean, err := normalizeRemotePath(remotePath)
	if err != nil {
		return nil, err
	}
	// Snapshot token and base under the read lock so a concurrent token
	// refresh (which rewrites both) cannot race this request or pair a
	// new token with a stale base.
	c.mu.RLock()
	token := c.token
	base := c.base
	c.mu.RUnlock()
	q := url.Values{
		"authuser":                  {"0"},
		"colab-runtime-proxy-token": {token.Reveal()},
	}
	for key, values := range extra {
		q[key] = append([]string(nil), values...)
	}
	target := base + "/api/contents/" + encodeRemotePath(clean) + "?" + q.Encode()

	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, &TransportError{Op: op, Err: err}
	}
	req.Header.Set("Accept", "application/json")
	// AUDIT-02 F-1/S-1: upstream sends NO client-agent header here; the token
	// is query-only. Do not reintroduce one without a live GET probe.
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c.log.Debug("contents request", "op", op, "method", method, "path", logx.Redact(remotePath))

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, &TransportError{Op: op, Err: err}
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		_ = resp.Body.Close()
		return nil, fmt.Errorf("%w: %s", ErrNotFound, logx.Redact(remotePath))
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		_ = resp.Body.Close()
		return nil, &StatusError{Op: op, Status: resp.StatusCode, Path: logx.Redact(remotePath)}
	}
	return resp, nil
}

func encodeRemotePath(remote string) string {
	clean := strings.Trim(remote, "/")
	if clean == "" {
		return ""
	}
	segments := strings.Split(clean, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	return strings.Join(segments, "/")
}

// Model mirrors Jupyter's contents API model. Content holds decoded file bytes;
// Entries holds a directory's children; Raw holds an unmodified structured
// (JSON) content value so the model can be marshalled back to Jupyter's shape.
type Model struct {
	Name         string     `json:"name,omitempty"`
	Path         string     `json:"path,omitempty"`
	Type         string     `json:"type,omitempty"`
	Format       string     `json:"format,omitempty"`
	MimeType     string     `json:"mimetype,omitempty"`
	Writable     *bool      `json:"writable,omitempty"`
	Created      *time.Time `json:"created,omitempty"`
	LastModified *time.Time `json:"last_modified,omitempty"`
	// Size is the server-reported byte size (Jupyter reports os.lstat sizes).
	Size *int64 `json:"size,omitempty"`

	Content []byte          `json:"-"`
	Entries []Model         `json:"-"`
	Raw     json.RawMessage `json:"-"`

	contentPresent bool
}

// ContentPresent reports whether the server actually supplied a content field.
// A file model with no content must not be written as an empty local file.
func (m Model) ContentPresent() bool { return m.contentPresent }

// UnmarshalJSON decodes a Jupyter contents model, including the polymorphic
// content field (string for files, array of models for directories, and a JSON
// value for notebooks).
func (m *Model) UnmarshalJSON(data []byte) error {
	// P3-10: the exact variant rejects trailing non-whitespace data after
	// the closing brace, matching encoding/json.Unmarshal (the previous
	// implementation), which `{"name":"a"}garbage` violated silently.
	parsed, err := decodeModelExact(bytes.NewReader(data), nil)
	if err != nil {
		return err
	}
	*m = *parsed
	return nil
}

// MarshalJSON writes a Jupyter-compatible contents model.
func (m Model) MarshalJSON() ([]byte, error) {
	var content any
	switch {
	case m.Entries != nil:
		content = m.Entries
	case len(m.Raw) != 0:
		content = json.RawMessage(m.Raw)
	case m.Content != nil:
		switch m.Format {
		case "base64":
			content = base64.StdEncoding.EncodeToString(m.Content)
		case "json":
			content = json.RawMessage(m.Content)
		default:
			content = string(m.Content)
		}
	}
	return json.Marshal(struct {
		Name         string     `json:"name,omitempty"`
		Path         string     `json:"path,omitempty"`
		Type         string     `json:"type,omitempty"`
		Format       string     `json:"format,omitempty"`
		MimeType     string     `json:"mimetype,omitempty"`
		Writable     *bool      `json:"writable,omitempty"`
		Created      *time.Time `json:"created,omitempty"`
		LastModified *time.Time `json:"last_modified,omitempty"`
		Size         *int64     `json:"size,omitempty"`
		Content      any        `json:"content,omitempty"`
	}{
		Name: m.Name, Path: m.Path, Type: m.Type, Format: m.Format,
		MimeType: m.MimeType, Writable: m.Writable, Created: m.Created,
		LastModified: m.LastModified, Size: m.Size, Content: content,
	})
}

func newJSONDecoder(r io.Reader) *json.Decoder {
	d := json.NewDecoder(r)
	d.UseNumber()
	return d
}

// decodeModel consumes one JSON object from r. When dst is non-nil, decoded
// content is written there instead of being retained in Model.Content.
//
// Memory profile (P3-7 completion): a hand-written streaming scanner walks
// the object key by key over r (the HTTP response body on the download
// paths — send never reads the whole body into memory) without assuming key
// order:
//   - String content with "format" already seen streams through the JSON
//     string unescaper (jsonStringStreamReader over the scanner) into the
//     base64 decoder / dst with no full-size retention.
//   - String content before "format" is spooled: its unescaped bytes go
//     to a temp file on the dst path (memory only if temp creation fails)
//     and are replayed through the base64 decoder / dst once the object
//     closes and the format is known — zero retained payload bytes on the
//     dst path unless temp creation failed. On the retained (dst == nil)
//     path the spool is memory, because decoded content is retained in
//     Model.Content by design.
//   - Non-string content (directory arrays, JSON-object/notebook content,
//     scalars) is still captured raw and retained until the object closes,
//     because entry decoding and JSON re-marshal with indentation need the
//     whole value (pre-existing behaviour, unchanged).
//
// A duplicate "content" key is consumed and discarded: the first value
// wins (the previous decoder applied the last). Jupyter's Contents API
// never emits duplicate keys.
func decodeModel(r io.Reader, dst io.Writer) (*Model, error) {
	return decodeModelMode(r, dst, false)
}

// decodeModelExact is decodeModel plus a post-object EOF check: after the
// closing brace only whitespace may remain (P3-10). Used by UnmarshalJSON
// only — the streaming HTTP paths keep their existing one-object-per-body
// behaviour, where trailing bytes are the transport's concern.
func decodeModelExact(r io.Reader, dst io.Writer) (*Model, error) {
	return decodeModelMode(r, dst, true)
}

func decodeModelMode(r io.Reader, dst io.Writer, requireEOF bool) (*Model, error) {
	s := &modelScanner{r: bufio.NewReaderSize(r, 32<<10)}
	m := &Model{}
	if err := s.skipWS(); err != nil {
		return nil, err
	}
	b, err := s.peekByte()
	if err != nil {
		return nil, err
	}
	if b != '{' {
		return nil, errors.New("contents: expected a JSON object")
	}
	_, _ = s.nextByte()
	var formatSeen, contentHandled bool
	var pendingRaw json.RawMessage
	spool := &contentSpool{}
	defer spool.close()

	if err := s.skipWS(); err != nil {
		return nil, err
	}
	if b, err := s.peekByte(); err != nil {
		return nil, err
	} else if b == '}' {
		_, _ = s.nextByte()
		if requireEOF {
			if err := s.ensureEOF(); err != nil {
				return nil, err
			}
		}
		return m, nil
	}
objectLoop:
	for {
		if err := s.skipWS(); err != nil {
			return nil, err
		}
		key, err := s.readKey()
		if err != nil {
			return nil, err
		}
		if err := s.expectByte(':'); err != nil {
			return nil, err
		}
		if err := s.skipWS(); err != nil {
			return nil, err
		}
		switch key {
		case "name":
			err = s.readStringField(&m.Name)
		case "path":
			err = s.readStringField(&m.Path)
		case "type":
			err = s.readStringField(&m.Type)
		case "format":
			err = s.readStringField(&m.Format)
			if err == nil {
				formatSeen = true
			}
		case "mimetype":
			err = s.readStringField(&m.MimeType)
		case "writable":
			err = s.readBoolField(&m.Writable)
		case "created":
			err = s.readTimeField(&m.Created)
		case "last_modified":
			err = s.readTimeField(&m.LastModified)
		case "size":
			err = s.readSizeField(&m.Size)
		case "content":
			err = s.readContentField(m, dst, formatSeen, spool, &contentHandled, &pendingRaw)
		default:
			err = s.skipValue(0)
		}
		if err != nil {
			return nil, err
		}
		if err := s.skipWS(); err != nil {
			return nil, err
		}
		b, err := s.peekByte()
		if err != nil {
			return nil, err
		}
		switch b {
		case ',':
			_, _ = s.nextByte()
		case '}':
			_, _ = s.nextByte()
			break objectLoop
		default:
			return nil, errors.New("contents: expected ',' or '}' in model object")
		}
	}
	if spool.active {
		var src io.Reader
		if spool.file != nil {
			if _, err := spool.file.Seek(0, io.SeekStart); err != nil {
				return nil, err
			}
			src = spool.file
		} else {
			src = bytes.NewReader(spool.buf.Bytes())
		}
		if m.Format == "base64" {
			src = base64.NewDecoder(base64.StdEncoding, src)
		}
		if dst != nil {
			if _, err := io.Copy(dst, src); err != nil {
				return nil, err
			}
		} else {
			decoded, err := io.ReadAll(src)
			if err != nil {
				return nil, err
			}
			m.Content = decoded
		}
	}
	if pendingRaw != nil {
		if err := m.applyContent(pendingRaw, dst); err != nil {
			return nil, err
		}
	}
	if requireEOF {
		if err := s.ensureEOF(); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// ensureEOF reports whether only whitespace remains in the scanner
// (P3-10, UnmarshalJSON exact path). A clean EOF is success; any other
// byte — or a non-EOF read error, preserved for errors.Is — is an error.
func (s *modelScanner) ensureEOF() error {
	if err := s.skipWS(); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	return errors.New("contents: trailing data after JSON object")
}

// streamStringContent writes unescaped string content (r positioned just
// after the opening quote) to dst, base64-decoding first when Format is
// "base64". With dst == nil the decoded bytes are retained in
// Model.Content, matching applyStringContent.
func (m *Model) streamStringContent(r io.Reader, dst io.Writer) error {
	if m.Format == "base64" {
		r = base64.NewDecoder(base64.StdEncoding, r)
	}
	if dst != nil {
		_, err := io.Copy(dst, r)
		return err
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	m.Content = b
	return nil
}

// readContentField consumes one "content" value. String values stream (or
// spool, when format is not yet known); "null" leaves the model untouched;
// every other value is captured raw into pending for applyContent at
// object close. Only the first content value is kept (see decodeModel).
func (s *modelScanner) readContentField(m *Model, dst io.Writer, formatSeen bool, spool *contentSpool, handled *bool, pending *json.RawMessage) error {
	b, err := s.peekByte()
	if err != nil {
		return err
	}
	switch {
	case b == '"':
		if _, err := s.nextByte(); err != nil {
			return err
		}
		r := &jsonStringStreamReader{s: s}
		if *handled {
			_, err := io.Copy(io.Discard, r)
			return err
		}
		*handled = true
		m.contentPresent = true
		if formatSeen {
			return m.streamStringContent(r, dst)
		}
		spool.init(dst != nil)
		_, err := io.Copy(spool.writer(), r)
		return err
	case b == 'n':
		tok, err := s.readLiteral()
		if err != nil {
			return err
		}
		if tok != "null" {
			return errors.New("contents: invalid content value")
		}
		return nil
	default:
		raw, err := s.captureRawValue()
		if err != nil {
			return err
		}
		if !*handled {
			*handled = true
			*pending = raw
		}
		return nil
	}
}

// contentSpool holds decoded string-content bytes whose consumer cannot be
// chosen until the enclosing object's "format" field has been seen (JSON
// object key order is not guaranteed, and the map-marshalling test fakes
// emit "content" before "format"). On the streaming (dst) path it is a
// temp file (os.CreateTemp: 0600 in the OS temp dir), so no payload bytes
// are retained in memory; if temp creation fails it falls back to memory.
// On the retained (dst == nil) path it is always memory, because the
// decoded content is retained in Model.Content by design.
type contentSpool struct {
	file    *os.File
	name    string
	buf     bytes.Buffer
	active  bool
	bounded bool           // memory fallback of a streaming spool: capped (BE-31)
	lw      *limitedWriter // the persistent cap for that fallback (created once)
}

func (sp *contentSpool) init(onDisk bool) {
	sp.active = true
	if !onDisk {
		return
	}
	f, err := os.CreateTemp("", "golab-contents-*")
	if err != nil {
		// BE-31: memory fallback, but never an unbounded one. The retained
		// Read path (onDisk == false) keeps its unbounded buffer by design;
		// a STREAMING download that loses its temp file is capped so it can
		// fail with ErrSpoolMemoryExceeded instead of exhausting RAM.
		sp.bounded = true
		sp.lw = &limitedWriter{w: &sp.buf, remaining: maxSpoolMemoryBytes}
		return
	}
	sp.file = f
	sp.name = f.Name()
}

// limitedWriter fails once more than limit bytes have been written.
type limitedWriter struct {
	w         io.Writer
	remaining int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if len(p) > l.remaining {
		return 0, fmt.Errorf("%w: %d bytes", ErrSpoolMemoryExceeded, maxSpoolMemoryBytes)
	}
	n, err := l.w.Write(p)
	l.remaining -= n
	return n, err
}

func (sp *contentSpool) writer() io.Writer {
	if sp.file != nil {
		return sp.file
	}
	if sp.lw != nil {
		return sp.lw
	}
	return &sp.buf
}

func (sp *contentSpool) close() {
	if sp.file != nil {
		_ = sp.file.Close()
		_ = os.Remove(sp.name)
		sp.file = nil
	}
}

// modelScanner is a minimal streaming JSON scanner for one contents-model
// object: whitespace skipping, keys, small scalar fields, streamed string
// values, skipped unknown values and raw capture of non-string content
// values. It reads through a buffered reader so large string values are
// consumed in chunks, never whole.
type modelScanner struct {
	r *bufio.Reader
}

func (s *modelScanner) skipWS() error {
	for {
		b, err := s.r.ReadByte()
		if err != nil {
			return err
		}
		switch b {
		case ' ', '\t', '\n', '\r':
			continue
		}
		return s.r.UnreadByte()
	}
}

func (s *modelScanner) peekByte() (byte, error) {
	b, err := s.r.Peek(1)
	if err != nil {
		return 0, err
	}
	return b[0], nil
}

func (s *modelScanner) nextByte() (byte, error) { return s.r.ReadByte() }

// peekChunk returns the bytes currently buffered, filling the buffer first
// if it is empty. The slice is only valid until the next read/discard.
func (s *modelScanner) peekChunk() ([]byte, error) {
	if s.r.Buffered() == 0 {
		if _, err := s.r.Peek(1); err != nil {
			return nil, err
		}
	}
	return s.r.Peek(s.r.Buffered())
}

func (s *modelScanner) expectByte(want byte) error {
	if err := s.skipWS(); err != nil {
		return err
	}
	b, err := s.r.ReadByte()
	if err != nil {
		return err
	}
	if b != want {
		return fmt.Errorf("contents: expected %q in model object", rune(want))
	}
	return nil
}

func (s *modelScanner) readKey() (string, error) {
	b, err := s.peekByte()
	if err != nil {
		return "", err
	}
	if b != '"' {
		return "", errors.New("contents: bad model key")
	}
	return s.readString()
}

// newStringReader returns a reader over a string value whose opening quote
// is at the current position (peeked, not yet consumed).
func (s *modelScanner) newStringReader() (*jsonStringStreamReader, error) {
	if _, err := s.nextByte(); err != nil {
		return nil, err
	}
	return &jsonStringStreamReader{s: s}, nil
}

// readString reads a whole (small) string value. Large content strings
// never go through here; they stream via newStringReader.
func (s *modelScanner) readString() (string, error) {
	r, err := s.newStringReader()
	if err != nil {
		return "", err
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// readLiteral reads a bare token (number/true/false/null) up to the next
// whitespace or structural delimiter, which is left unread.
func (s *modelScanner) readLiteral() (string, error) {
	var tok []byte
	for {
		b, err := s.r.Peek(1)
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return "", err
		}
		switch b[0] {
		case ' ', '\t', '\n', '\r', ',', '}', ']':
			return string(tok), nil
		}
		c, err := s.r.ReadByte()
		if err != nil {
			return "", err
		}
		tok = append(tok, c)
		if len(tok) > 8192 {
			// Legitimate JSON scalars (numbers/bools/null) are short;
			// an unbounded token from a hostile endpoint would retain
			// the whole literal in memory (security scan N-02).
			return "", errors.New("contents: JSON literal too long")
		}
	}
	return string(tok), nil
}

func (s *modelScanner) readStringField(dst *string) error {
	b, err := s.peekByte()
	if err != nil {
		return err
	}
	if b == 'n' {
		tok, err := s.readLiteral()
		if err != nil {
			return err
		}
		if tok != "null" {
			return errors.New("contents: expected string value")
		}
		return nil // null leaves dst unchanged, matching encoding/json
	}
	if b != '"' {
		return errors.New("contents: expected string value")
	}
	v, err := s.readString()
	if err != nil {
		return err
	}
	*dst = v
	return nil
}

func (s *modelScanner) readBoolField(dst **bool) error {
	b, err := s.peekByte()
	if err != nil {
		return err
	}
	if b == 'n' {
		tok, err := s.readLiteral()
		if err != nil {
			return err
		}
		if tok != "null" {
			return errors.New("contents: expected boolean value")
		}
		*dst = nil
		return nil
	}
	tok, err := s.readLiteral()
	if err != nil {
		return err
	}
	switch tok {
	case "true":
		v := true
		*dst = &v
	case "false":
		v := false
		*dst = &v
	default:
		return errors.New("contents: expected boolean value")
	}
	return nil
}

func (s *modelScanner) readSizeField(dst **int64) error {
	b, err := s.peekByte()
	if err != nil {
		return err
	}
	if b == 'n' {
		tok, err := s.readLiteral()
		if err != nil {
			return err
		}
		if tok != "null" {
			return errors.New("contents: expected number value")
		}
		*dst = nil
		return nil
	}
	tok, err := s.readLiteral()
	if err != nil {
		return err
	}
	n, err := strconv.ParseInt(tok, 10, 64)
	if err != nil {
		return errors.New("contents: invalid size value")
	}
	*dst = &n
	return nil
}

func (s *modelScanner) readTimeField(dst **time.Time) error {
	b, err := s.peekByte()
	if err != nil {
		return err
	}
	if b == 'n' {
		tok, err := s.readLiteral()
		if err != nil {
			return err
		}
		if tok != "null" {
			return errors.New("contents: expected string value")
		}
		return nil
	}
	if b != '"' {
		return errors.New("contents: expected string value")
	}
	v, err := s.readString()
	if err != nil {
		return err
	}
	if v == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return nil // tolerate unexpected server formats
	}
	*dst = &t
	return nil
}

// skipValue consumes one arbitrary JSON value without retaining it.
func (s *modelScanner) skipValue(depth int) error {
	if depth > 1000 {
		return errors.New("contents: JSON value nested too deeply")
	}
	if err := s.skipWS(); err != nil {
		return err
	}
	b, err := s.peekByte()
	if err != nil {
		return err
	}
	switch b {
	case '"':
		r, err := s.newStringReader()
		if err != nil {
			return err
		}
		_, err = io.Copy(io.Discard, r)
		return err
	case '{':
		_, _ = s.nextByte()
		if err := s.skipWS(); err != nil {
			return err
		}
		if b, err := s.peekByte(); err != nil {
			return err
		} else if b == '}' {
			_, _ = s.nextByte()
			return nil
		}
		for {
			if err := s.skipWS(); err != nil {
				return err
			}
			if _, err := s.readKey(); err != nil {
				return err
			}
			if err := s.expectByte(':'); err != nil {
				return err
			}
			if err := s.skipValue(depth + 1); err != nil {
				return err
			}
			if err := s.skipWS(); err != nil {
				return err
			}
			c, err := s.peekByte()
			if err != nil {
				return err
			}
			switch c {
			case ',':
				_, _ = s.nextByte()
			case '}':
				_, _ = s.nextByte()
				return nil
			default:
				return errors.New("contents: expected ',' or '}' in JSON object")
			}
		}
	case '[':
		_, _ = s.nextByte()
		if err := s.skipWS(); err != nil {
			return err
		}
		if b, err := s.peekByte(); err != nil {
			return err
		} else if b == ']' {
			_, _ = s.nextByte()
			return nil
		}
		for {
			if err := s.skipValue(depth + 1); err != nil {
				return err
			}
			if err := s.skipWS(); err != nil {
				return err
			}
			c, err := s.peekByte()
			if err != nil {
				return err
			}
			switch c {
			case ',':
				_, _ = s.nextByte()
			case ']':
				_, _ = s.nextByte()
				return nil
			default:
				return errors.New("contents: expected ',' or ']' in JSON array")
			}
		}
	default:
		_, err := s.readLiteral()
		return err
	}
}

// captureRawValue reads one JSON value verbatim (retained) for the
// non-string content path. String escapes are honoured only far enough to
// find the closing quote; validation happens when the captured value is
// decoded by applyContent.
func (s *modelScanner) captureRawValue() ([]byte, error) {
	if err := s.skipWS(); err != nil {
		return nil, err
	}
	b, err := s.peekByte()
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	checkCap := func() error {
		if buf.Len() > maxRawValueBytes() {
			return fmt.Errorf("%w: over %d bytes", ErrRawValueTooLarge, maxRawValueBytes())
		}
		return nil
	}
	switch b {
	case '"':
		if _, err := s.nextByte(); err != nil {
			return nil, err
		}
		buf.WriteByte('"')
		escaped := false
		for {
			c, err := s.nextByte()
			if err != nil {
				return nil, wrapTruncated("contents: truncated JSON string", err)
			}
			buf.WriteByte(c)
			if err := checkCap(); err != nil {
				return nil, err
			}
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				return buf.Bytes(), nil
			}
		}
	case '{', '[':
		// P3-10: track a stack of bracket TYPES, not a bare depth count.
		// `[1,2}` previously terminated the capture early at the
		// mismatched closer and failed later, misattributed, in
		// applyContent's stdlib decode; a mismatched closer now errors
		// immediately at the capture site.
		var stack []byte
		inString, escaped := false, false
		for {
			c, err := s.nextByte()
			if err != nil {
				return nil, wrapTruncated("contents: truncated JSON value", err)
			}
			buf.WriteByte(c)
			if err := checkCap(); err != nil {
				return nil, err
			}
			if inString {
				switch {
				case escaped:
					escaped = false
				case c == '\\':
					escaped = true
				case c == '"':
					inString = false
				}
				continue
			}
			switch c {
			case '"':
				inString = true
			case '{', '[':
				stack = append(stack, c)
				// BE-28: same nesting cap as skipValue; the capture recursed
				// (and buffered) without bound on hostile input.
				if len(stack) > maxRawValueDepth {
					return nil, errors.New("contents: JSON value nested too deeply")
				}
			case '}', ']':
				if len(stack) == 0 {
					return nil, errors.New("contents: malformed JSON value")
				}
				open := stack[len(stack)-1]
				if (open == '{' && c != '}') || (open == '[' && c != ']') {
					return nil, errors.New("contents: malformed JSON value")
				}
				stack = stack[:len(stack)-1]
				if len(stack) == 0 {
					return buf.Bytes(), nil
				}
			}
		}
	default:
		tok, err := s.readLiteral()
		if err != nil {
			return nil, err
		}
		if tok == "" {
			return nil, errors.New("contents: missing JSON value")
		}
		buf.WriteString(tok)
		if err := checkCap(); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	}
}

// wrapTruncated builds the truncation error for a premature end of a
// JSON string/value (P3-10). The underlying read error is preserved with
// %w so context.DeadlineExceeded from the 2-minute request window still
// reaches callers through errors.Is — EXCEPT io.EOF, which stays bare:
// wrapping EOF would let io.Copy in the streaming-string paths mistake a
// truncated string for a clean end-of-string and silently accept it.
func wrapTruncated(msg string, err error) error {
	if errors.Is(err, io.EOF) {
		return errors.New(msg)
	}
	return fmt.Errorf("%s: %w", msg, err)
}

// readHex4 consumes the four hex digits of a \u escape.
func (s *modelScanner) readHex4() (uint32, error) {
	var raw [4]byte
	for i := range raw {
		c, err := s.r.ReadByte()
		if err != nil {
			return 0, wrapTruncated("contents: truncated \\u escape in JSON string content", err)
		}
		raw[i] = c
	}
	cp, ok := hex4Value(raw[:])
	if !ok {
		return 0, errors.New("contents: invalid \\u escape in JSON string content")
	}
	return cp, nil
}

func hex4Value(b []byte) (uint32, bool) {
	var cp uint32
	for _, c := range b {
		v, ok := hexDigit(c)
		if !ok {
			return 0, false
		}
		cp = cp<<4 | uint32(v)
	}
	return cp, true
}

func hexDigit(c byte) (byte, bool) {
	switch {
	case '0' <= c && c <= '9':
		return c - '0', true
	case 'a' <= c && c <= 'f':
		return c - 'a' + 10, true
	case 'A' <= c && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
}

// jsonStringStreamReader unescapes a JSON string value (opening quote
// already consumed) incrementally from a modelScanner, so a large string
// can be consumed without first unmarshalling it into a separate full-size
// string. Literal runs are copied out of the scanner buffer in chunks;
// escapes are decoded one at a time, with \uXXXX surrogate pairs combined
// and lone surrogates replaced by U+FFFD, matching encoding/json. Reading
// stops at the closing quote, which is consumed. Literal bytes pass
// through unvalidated as UTF-8 (reassembly at the destination restores any
// sequence split across buffer chunks; invalid sequences are preserved
// verbatim, unlike encoding/json's U+FFFD coercion on the retained path).
type jsonStringStreamReader struct {
	s       *modelScanner
	pending []byte
	off     int
	runs    []byte
	escBuf  [utf8.UTFMax]byte
	done    bool
}

func (r *jsonStringStreamReader) Read(p []byte) (int, error) {
	for r.off >= len(r.pending) {
		if err := r.next(); err != nil {
			return 0, err
		}
	}
	n := copy(p, r.pending[r.off:])
	r.off += n
	return n, nil
}

// next loads the next literal run or decoded escape into pending. It
// returns io.EOF once the closing quote has been consumed.
func (r *jsonStringStreamReader) next() error {
	r.off = 0
	r.pending = nil
	if r.done {
		return io.EOF
	}
	chunk, err := r.s.peekChunk()
	if err != nil {
		return wrapTruncated("contents: truncated JSON string", err)
	}
	idx := bytes.IndexAny(chunk, "\"\\")
	end := len(chunk)
	if idx >= 0 {
		end = idx
	}
	if end > 0 {
		run := chunk[:end]
		for _, c := range run {
			if c < 0x20 {
				return errors.New("contents: invalid control character in JSON string")
			}
		}
		r.runs = append(r.runs[:0], run...)
		if _, err := r.s.r.Discard(len(run)); err != nil {
			return err
		}
		r.pending = r.runs
		return nil
	}
	special := chunk[0]
	if special == '"' {
		_, _ = r.s.r.ReadByte()
		r.done = true
		return io.EOF
	}
	_, _ = r.s.r.ReadByte() // consume the backslash peeked above
	return r.nextEscape()
}

func (r *jsonStringStreamReader) nextEscape() error {
	esc, err := r.s.r.ReadByte()
	if err != nil {
		return wrapTruncated("contents: truncated escape in JSON string content", err)
	}
	switch esc {
	case '"', '\\', '/':
		r.escBuf[0] = esc
		r.pending = r.escBuf[:1]
	case 'b':
		r.escBuf[0] = '\b'
		r.pending = r.escBuf[:1]
	case 'f':
		r.escBuf[0] = '\f'
		r.pending = r.escBuf[:1]
	case 'n':
		r.escBuf[0] = '\n'
		r.pending = r.escBuf[:1]
	case 'r':
		r.escBuf[0] = '\r'
		r.pending = r.escBuf[:1]
	case 't':
		r.escBuf[0] = '\t'
		r.pending = r.escBuf[:1]
	case 'u':
		cp, err := r.s.readHex4()
		if err != nil {
			return err
		}
		// Combine a surrogate pair when the next escape supplies the
		// low half; lone surrogates become U+FFFD (encoding/json parity).
		if cp >= 0xD800 && cp <= 0xDBFF {
			combined := false
			if peek, perr := r.s.r.Peek(6); perr == nil && peek[0] == '\\' && peek[1] == 'u' {
				if lo, ok := hex4Value(peek[2:6]); ok && lo >= 0xDC00 && lo <= 0xDFFF {
					_, _ = r.s.r.Discard(6)
					cp = 0x10000 + (cp-0xD800)<<10 + (lo - 0xDC00)
					combined = true
				}
			}
			if !combined {
				cp = utf8.RuneError
			}
		} else if cp >= 0xDC00 && cp <= 0xDFFF {
			cp = utf8.RuneError
		}
		n := utf8.EncodeRune(r.escBuf[:], rune(cp))
		r.pending = r.escBuf[:n]
	default:
		return fmt.Errorf("contents: invalid escape \\%c in JSON string content", esc)
	}
	return nil
}

func (m *Model) applyContent(raw json.RawMessage, dst io.Writer) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	m.contentPresent = true
	switch raw[0] {
	case '[':
		entries := make([]Model, 0)
		if err := newJSONDecoder(bytes.NewReader(raw)).Decode(&entries); err != nil {
			return err
		}
		m.Entries = entries
		return nil
	case '"':
		// decodeModel's scanner streams string content itself; this
		// branch is the retained fallback for a raw string value handed
		// to applyContent directly (no streaming reader is available
		// here, so the string is unmarshalled whole).
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return err
		}
		return m.applyStringContent(s, dst)
	default:
		m.Raw = append(json.RawMessage(nil), raw...)
		return m.applyJSONContent(raw, dst)
	}
}

// applyStringContent handles an already-unmarshalled string content value
// (the applyContent fallback branch). decodeModel's scanner streams string
// content via streamStringContent instead (P3-7 completion); dst == nil
// retains the decoded bytes in Model.Content either way.
func (m *Model) applyStringContent(s string, dst io.Writer) error {
	if m.Format == "base64" {
		decoder := base64.NewDecoder(base64.StdEncoding, strings.NewReader(s))
		if dst != nil {
			_, err := io.Copy(dst, decoder)
			return err
		}
		b, err := io.ReadAll(decoder)
		if err != nil {
			return err
		}
		m.Content = b
		return nil
	}
	if dst != nil {
		_, err := io.WriteString(dst, s)
		return err
	}
	m.Content = []byte(s)
	return nil
}

func (m *Model) applyJSONContent(raw json.RawMessage, dst io.Writer) error {
	var value any
	if err := newJSONDecoder(bytes.NewReader(raw)).Decode(&value); err != nil {
		return err
	}
	out, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	if dst != nil {
		_, err := dst.Write(out)
		return err
	}
	m.Content = out
	return nil
}

func cloneClient(src *http.Client) *http.Client {
	var cloned http.Client
	if src != nil {
		cloned = *src
	}
	switch t := cloned.Transport.(type) {
	case nil:
		cloned.Transport = defaultTransport()
	case *http.Transport:
		t2 := t.Clone()
		applyTransportDefaults(t2)
		cloned.Transport = t2
	default:
		// A caller-supplied RoundTripper (e.g. a test fake) is left untouched.
	}
	return &cloned
}

func defaultTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	applyTransportDefaults(t)
	return t
}

func applyTransportDefaults(t *http.Transport) {
	if t.DialContext == nil {
		t.DialContext = (&net.Dialer{Timeout: connectTimeout, KeepAlive: 30 * time.Second}).DialContext
	}
	if t.TLSHandshakeTimeout == 0 {
		t.TLSHandshakeTimeout = tlsTimeout
	}
	if t.ResponseHeaderTimeout == 0 {
		t.ResponseHeaderTimeout = headerTimeout
	}
	if t.IdleConnTimeout == 0 {
		t.IdleConnTimeout = idleTimeout
	}
	if t.ExpectContinueTimeout == 0 {
		t.ExpectContinueTimeout = time.Second
	}
	// Recursive uploads default to four workers in the CLI. Keep enough
	// idle connections for those workers to reuse instead of forcing the
	// transport's smaller default pool to churn connections.
	if t.MaxIdleConnsPerHost == 0 {
		t.MaxIdleConnsPerHost = 4
	}
}
