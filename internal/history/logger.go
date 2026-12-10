package history

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gofrs/flock"

	"github.com/20Youssef10/golab/internal/namecheck"
	"github.com/20Youssef10/golab/internal/platform"
)

// Logger is a per-session JSONL event log. Construct one with NewAt (an
// explicit dir, useful for tests and --config).
type Logger struct {
	dir  string
	name string
	path string
}

// NewAt returns a logger for name under dir, creating the directory if
// needed. Session names are validated with namecheck.ValidateName (fixes D-2).
func NewAt(dir, name string) (*Logger, error) {
	if err := namecheck.ValidateName(name); err != nil {
		return nil, err
	}
	if dir == "" {
		var err error
		dir, err = platform.HistoryDir()
		if err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	// Upstream makes existing log files private at startup; do the same.
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".jsonl") {
			if err := platform.MakePrivate(filepath.Join(dir, entry.Name())); err != nil {
				return nil, fmt.Errorf("history: make private %s: %w", entry.Name(), err)
			}
		}
	}
	return &Logger{dir: dir, name: name, path: filepath.Join(dir, name+".jsonl")}, nil
}

// Path returns the JSONL file path.
func (l *Logger) Path() string { return l.path }

// Session returns the validated session name.
func (l *Logger) Session() string { return l.name }

// Append adds one event with the current UTC timestamp. It uses a 10 s lock
// timeout; use AppendContext to supply your own deadline.
func (l *Logger) Append(eventType string, payload any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return l.AppendContext(ctx, eventType, payload)
}

// AppendContext adds one event under the cross-process lock. The log is
// append-only: each event is a single write to the existing file followed by
// fsync, so a long session costs O(1) per event instead of rewriting the whole
// history (the previous implementation was O(n²) over a session).
func (l *Logger) AppendContext(ctx context.Context, eventType string, payload any) error {
	body, err := redactedPayload(payload)
	if err != nil {
		return err
	}
	event := Event{
		Timestamp: time.Now().UTC(),
		EventType: eventType,
		Payload:   body,
	}
	return l.locked(ctx, func() error {
		if err := ensureAppendable(l.path); err != nil {
			return err
		}
		return appendHistory(l.path, event)
	})
}

// ensureAppendable refuses to extend a file whose tail is corrupt. It inspects
// only the last 64 KiB, so the O(1) append cost is preserved even for very
// long logs; earlier corruption is surfaced by Read, while this check prevents
// an append from silently concatenating onto a truncated line.
func ensureAppendable(path string) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	const window = 64 << 10
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() == 0 {
		return nil
	}
	offset := int64(0)
	if info.Size() > window {
		offset = info.Size() - window
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return err
	}
	tail, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	if offset > 0 {
		// Drop the first, possibly partial, line.
		if i := bytes.IndexByte(tail, '\n'); i >= 0 {
			tail = tail[i+1:]
		} else {
			tail = nil
		}
	}
	if len(tail) == 0 {
		return nil
	}
	if tail[len(tail)-1] != '\n' {
		return fmt.Errorf("%w: %s: last line is incomplete", ErrCorrupt, path)
	}
	lines := bytes.Split(tail, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 {
			continue
		}
		var event Event
		if err := json.Unmarshal(line, &event); err != nil {
			return fmt.Errorf("%w: %s: last line is malformed: %w", ErrCorrupt, path, err)
		}
		break
	}
	return nil
}

// Read returns all events in chronological order. It uses a 10 s lock
// timeout; use ReadContext to supply your own deadline.
func (l *Logger) Read() ([]Event, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return l.ReadContext(ctx)
}

// ReadContext returns all events while holding the cross-process lock.
func (l *Logger) ReadContext(ctx context.Context) ([]Event, error) {
	var out []Event
	err := l.locked(ctx, func() error {
		var err error
		out, err = readHistory(l.path)
		return err
	})
	return out, err
}

func (l *Logger) locked(ctx context.Context, fn func() error) error {
	lock := flock.New(l.path + ".lock")
	ok, err := lock.TryLockContext(ctx, 50*time.Millisecond)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("timed out acquiring history lock for %s: %w", l.path, err)
		}
		return err
	}
	if !ok {
		return fmt.Errorf("timed out acquiring history lock for %s", l.path)
	}
	defer func() { _ = lock.Unlock() }()
	return fn()
}

// ListSessions returns the session names that have a JSONL log in dir.
func ListSessions(dir string) ([]string, error) {
	if dir == "" {
		var err error
		dir, err = platform.HistoryDir()
		if err != nil {
			return nil, err
		}
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() && strings.HasSuffix(name, ".jsonl") {
			out = append(out, strings.TrimSuffix(name, ".jsonl"))
		}
	}
	sort.Strings(out)
	return out, nil
}

func readHistory(path string) ([]Event, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return []Event{}, nil
	}
	if err != nil {
		return nil, err
	}
	lines := bytes.Split(b, []byte("\n"))
	var out []Event
	for i, raw := range lines {
		line := bytes.TrimSpace(raw)
		if len(line) == 0 {
			continue
		}
		var event Event
		if err := json.Unmarshal(line, &event); err != nil {
			// A crash between write and fsync can leave a partial final line.
			// Ignore only that case (last line, no trailing newline); any
			// other corruption is still reported loudly.
			if i == len(lines)-1 && !bytes.HasSuffix(b, []byte("\n")) {
				break
			}
			return nil, fmt.Errorf("%w: %s:%d: %w", ErrCorrupt, path, i+1, err)
		}
		out = append(out, event)
	}
	return out, nil
}

// appendHistory appends one JSON line and fsyncs it. The caller holds the
// cross-process lock, so concurrent appends cannot interleave partial lines.
func appendHistory(path string, event Event) error {
	b, err := json.Marshal(event)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
