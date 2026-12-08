package cli

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"github.com/20Youssef10/golab/internal/state"
	"github.com/20Youssef10/golab/internal/testutil/fakecolab"
)

// Backlog Tier 1, item 2: `new --ttl D [--ttl-action=warn|stop]`. The check is
// entirely local (no List call) and happens on every invocation; with `stop`
// the unassign is best effort. No daemon/timer is started.

func withTTLClock(t *testing.T) time.Time {
	t.Helper()
	orig := ttlNow
	now := time.Unix(1_700_000_000, 0).UTC()
	ttlNow = func() time.Time { return now }
	t.Cleanup(func() { ttlNow = orig })
	return now
}

func putExpiringSession(t *testing.T, h *testHarness, name string, expiresAt time.Time, action string) {
	t.Helper()
	s := state.Session{
		Name: name, Endpoint: "endpoint-test", URL: h.kernel.URL(),
		ExpiresAt: &expiresAt, TTLAction: action,
		TokenExpiresAt: func() *time.Time { v := time.Now().Add(time.Hour); return &v }(),
	}
	require.NoError(t, h.deps.Store.Put(s))
}

func TestTTLWarnsExpiredSessionLocally(t *testing.T) {
	h := newHarness(t)
	setStreams(h)
	now := withTTLClock(t)
	putExpiringSession(t, h, "train", now.Add(-12*time.Minute), "warn")

	checkExpiredSessions(context.Background(), h.deps)

	require.Contains(t, h.stderr.String(), "session train expired 12m ago")
	for _, r := range h.ctrl.Requests() {
		if r.Method == http.MethodPost && strings.Contains(r.Path, "/unassign") {
			t.Fatalf("warn action issued an unassign: %s %s", r.Method, r.Path)
		}
	}
	_, err := h.deps.Store.Get("train")
	require.NoError(t, err, "warn must keep the local record")
}

func TestTTLStopUnassignsBestEffort(t *testing.T) {
	h := newHarness(t)
	setStreams(h)
	now := withTTLClock(t)
	putExpiringSession(t, h, "train", now.Add(-12*time.Minute), "stop")

	checkExpiredSessions(context.Background(), h.deps)

	require.Contains(t, h.stderr.String(), "session train expired 12m ago")
	var unassigned bool
	for _, r := range h.ctrl.Requests() {
		if r.Method == http.MethodPost && strings.Contains(r.Path, "/unassign") {
			unassigned = true
		}
	}
	require.True(t, unassigned, "stop action must unassign the expired runtime")
	_, err := h.deps.Store.Get("train")
	require.ErrorIs(t, err, state.ErrNotFound, "stop must prune the local record")
}

// H-01 (AUDIT-05): when the expired-session unassign fails, the local record
// must be KEPT (the VM may still be billable; deleting the only tracking
// record would orphan it) and the failure must be surfaced on stderr. The
// check itself stays non-fatal for the invoking command.
func TestTTLStopKeepsRecordWhenUnassignFails(t *testing.T) {
	h := newHarness(t)
	setStreams(h)
	now := withTTLClock(t)
	putExpiringSession(t, h, "train", now.Add(-time.Hour), "stop")
	h.ctrl.SetFault(fakecolab.Fault{
		Method: http.MethodGet, PathContains: "/unassign/",
		Status: http.StatusInternalServerError, Body: `{"error":"unavailable"}`, Times: -1,
	})

	checkExpiredSessions(context.Background(), h.deps)

	s, err := h.deps.Store.Get("train")
	require.NoError(t, err, "local record must survive a failed unassign so the VM stays tracked")
	require.True(t, s.TTLPrunePending, "failed unassign must persist TTLPrunePending")
	require.Equal(t, "stop", s.TTLAction)
	require.Contains(t, h.stderr.String(), "train")
	require.Contains(t, h.stderr.String(), "prune pending")
}

// P1.4: an absurd --jobs value must be rejected before any session or
// network work starts, instead of spawning unbounded upload goroutines.
func TestUploadJobsUpperBound(t *testing.T) {
	h := newHarness(t)
	setStreams(h)
	code := h.run(t, "", "upload", "-r", "-j", "100000", ".", "content")
	require.Equal(t, 2, code, h.stderr.String())
	require.Contains(t, h.stderr.String(), "--jobs must be between 1 and 32")
}

// H-01: the read/recovery commands must not trigger TTL enforcement in
// PersistentPreRunE — `status` on an expired session must still find and
// print it instead of having the record deleted underneath it first.
func TestTTLExemptCommandsCarryAnnotation(t *testing.T) {
	for _, tc := range []struct {
		name string
		cmd  *cobra.Command
	}{
		{"status", statusCommand()},
		{"stop", stopCommand()},
		{"jobs", jobsCommand()},
		{"logs", logsCommand()},
		{"resume", resumeCommand()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, "true", tc.cmd.Annotations[noTTLEnforcementAnnotation],
				"%s must carry the no-TTL-enforcement annotation", tc.name)
		})
	}
}

// Deterministic order: expiry warnings are emitted in sorted session-name
// order on every invocation, never in Go map iteration order.
func TestTTLExpiryWarningsAreSorted(t *testing.T) {
	h := newHarness(t)
	setStreams(h)
	now := withTTLClock(t)
	for _, name := range []string{"bravo", "alpha", "charlie"} {
		putExpiringSession(t, h, name, now.Add(-12*time.Minute), "warn")
	}
	for attempt := 0; attempt < 4; attempt++ {
		h.stderr.Reset()
		checkExpiredSessions(context.Background(), h.deps)
		out := h.stderr.String()
		a := strings.Index(out, "session alpha expired")
		b := strings.Index(out, "session bravo expired")
		c := strings.Index(out, "session charlie expired")
		require.True(t, a >= 0 && b > a && c > b, "warnings must be sorted by name: %q", out)
	}
}

func TestNewTTLPersistsExpiryAndAction(t *testing.T) {
	h := newHarness(t)
	now := withTTLClock(t)

	code := h.run(t, "", "new", "--ttl", "2h", "--ttl-action=warn", "-s", "train")
	require.Equal(t, 0, code, h.stderr.String())

	s, err := h.deps.Store.Get("train")
	require.NoError(t, err)
	require.NotNil(t, s.ExpiresAt)
	require.Equal(t, now.Add(2*time.Hour), *s.ExpiresAt)
	require.Equal(t, "warn", s.TTLAction)
}

func TestNewRejectsBadTTL(t *testing.T) {
	h := newHarness(t)
	code := h.run(t, "", "new", "--ttl", "nonsense", "-s", "train")
	require.NotEqual(t, 0, code)
	code = h.run(t, "", "new", "--ttl", "1h", "--ttl-action=bogus", "-s", "train")
	require.NotEqual(t, 0, code)
}
