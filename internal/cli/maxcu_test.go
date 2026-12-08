package cli

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"github.com/20Youssef10/golab/internal/app"
	"github.com/20Youssef10/golab/internal/colabapi"
	"github.com/20Youssef10/golab/internal/state"
)

// Backlog Tier 1, item 4: extend the compute-unit guard from allocation time
// into a running `run`. ccu-info is ACCOUNT-level, so deltas are attributed to
// the run window, not to the individual session. Sampling is bounded (60s in
// production) and context-cancellable, and a breach interrupts + stops the run.

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// writerFunc turns a function into an io.Writer for the overlap probe below.
type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// Regression for the CI race in TestRunMaxCUEnforcedAbortsAndStops: the CU
// monitor writes stderr from its own goroutine. The shared writer seam must
// never let two callers enter the underlying writer at the same time (a plain
// bytes.Buffer would corrupt under that interleaving).
func TestSyncWriterSerializesConcurrentWrites(t *testing.T) {
	var inFlight, overlaps atomic.Int64
	underlying := writerFunc(func(p []byte) (int, error) {
		if inFlight.Add(1) != 1 {
			overlaps.Add(1)
		}
		time.Sleep(time.Millisecond) // widen the window without TSan
		inFlight.Add(-1)
		return len(p), nil
	})
	w := &syncWriter{w: underlying}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				_, _ = w.Write([]byte("x"))
			}
		}()
	}
	wg.Wait()
	require.Zero(t, overlaps.Load(), "syncWriter must serialize writes to its underlying writer")
}

func TestCUMonitorEnforcedBreachCancels(t *testing.T) {
	var canceled atomic.Bool
	var stderr syncBuffer
	stop := make(chan struct{})
	cfg := cuMonitorConfig{
		Interval: time.Hour, MaxCU: 20, Enforce: true,
		Sample: func(context.Context) (*colabapi.Consumption, error) {
			return &colabapi.Consumption{PaidComputeUnitsBalance: 10, ConsumptionRateHourly: 5}, nil
		},
		Cancel: func() { canceled.Store(true) }, Stderr: &stderr, Now: time.Now,
	}
	done := runCUMonitorLoop(context.Background(), stop, cfg)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("monitor did not exit after an enforced breach")
	}
	require.True(t, canceled.Load())
	require.Contains(t, stderr.String(), "compute units")
	require.Contains(t, stderr.String(), "account-level")
}

func TestCUMonitorAdvisoryOnlyWarns(t *testing.T) {
	var canceled atomic.Bool
	var stderr syncBuffer
	stop := make(chan struct{})
	cfg := cuMonitorConfig{
		Interval: time.Hour, MaxCU: 20, Enforce: false,
		Sample: func(context.Context) (*colabapi.Consumption, error) {
			return &colabapi.Consumption{PaidComputeUnitsBalance: 10}, nil
		},
		Cancel: func() { canceled.Store(true) }, Stderr: &stderr, Now: time.Now,
	}
	done := runCUMonitorLoop(context.Background(), stop, cfg)
	waitForText(t, &stderr, "exceeded") // advisory warning is emitted once
	close(stop)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("monitor ignored its stop channel")
	}
	require.False(t, canceled.Load(), "without --enforce the run must not be interrupted")
}

func TestCUMonitorNoBreachDoesNotCancel(t *testing.T) {
	var canceled atomic.Bool
	var stderr syncBuffer
	stop := make(chan struct{})
	cfg := cuMonitorConfig{
		Interval: time.Hour, MaxCU: 20, Enforce: true,
		Sample: func(context.Context) (*colabapi.Consumption, error) {
			return &colabapi.Consumption{PaidComputeUnitsBalance: 35}, nil
		},
		Cancel: func() { canceled.Store(true) }, Stderr: &stderr, Now: time.Now,
	}
	done := runCUMonitorLoop(context.Background(), stop, cfg)
	close(stop)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("monitor did not exit on stop")
	}
	require.False(t, canceled.Load())
	require.Empty(t, stderr.String())
}

// H-02 (AUDIT-05): with --max-cu already breached, the pre-check must refuse
// BEFORE allocating a billable VM — no assign request, no stored session, no
// submitted cell. (Previously the VM was allocated first and only sampled
// at t=0 by the in-run monitor.)
func TestRunMaxCUEnforcedAbortsAndStops(t *testing.T) {
	h := newHarness(t)
	h.ctrl.SetConsumption(5, 1, 1) // below the 20 CU floor at first sample
	script := filepath.Join(t.TempDir(), "cap.py")
	require.NoError(t, os.WriteFile(script, []byte("print('never')\n"), 0o600))

	code := h.run(t, "", "run", "--max-cu", "20", "--enforce", "-s", "capped", script)
	require.NotEqual(t, 0, code, "breach must abort the run")
	require.Contains(t, h.stderr.String(), "compute unit")
	for _, r := range h.ctrl.Requests() {
		if r.Method == http.MethodPost && strings.Contains(r.Path, "/assign") && !strings.Contains(r.Path, "/unassign") {
			t.Fatalf("pre-check allocated a VM despite the breach: %s %s", r.Method, r.Path)
		}
	}
	require.Empty(t, h.kernel.Executions(), "no cell may run after a refused pre-check")
	_, err := h.deps.Store.Get("capped")
	require.ErrorIs(t, err, state.ErrNotFound)
}

// H-02: if starting the CU monitor fails AFTER createSession allocated the
// VM, the run must tear that VM down instead of returning and orphaning it.
func TestRunCUMonitorStartFailureTearsDownVM(t *testing.T) {
	orig := runCUMonitorStarter
	runCUMonitorStarter = func(ctx context.Context, _ *app.Deps, _ *cobra.Command, _ float64, _ bool) (context.Context, *runCUMonitor, error) {
		return ctx, nil, errors.New("injected CU monitor start failure")
	}
	t.Cleanup(func() { runCUMonitorStarter = orig })

	h := newHarness(t)
	h.ctrl.SetConsumption(100, 1, 1) // above the floor: the pre-check must pass and allocate
	script := filepath.Join(t.TempDir(), "cap.py")
	require.NoError(t, os.WriteFile(script, []byte("print('never')\n"), 0o600))

	code := h.run(t, "", "run", "--max-cu", "20", "--enforce", "-s", "capped", script)
	require.NotEqual(t, 0, code, "monitor start failure must abort the run")
	var unassigned bool
	for _, r := range h.ctrl.Requests() {
		if r.Method == http.MethodPost && strings.Contains(r.Path, "/unassign/") {
			unassigned = true
		}
	}
	require.True(t, unassigned, "monitor start failure must tear down the allocated runtime")
	_, err := h.deps.Store.Get("capped")
	require.ErrorIs(t, err, state.ErrNotFound)
}

// H-02: an --enforce CU breach cancels the run context, which can surface as
// a transport-style error (timeout/connection lost). That must NOT be
// treated like a genuine transport interruption that preserves the session
// for `resume` — the enforced breach tears the allocated VM down.
func TestEffectiveTeardownReasonOnEnforcedBreach(t *testing.T) {
	require.Equal(t, "run_failed", effectiveTeardownReason("transport_interrupted", true))
	require.Equal(t, "transport_interrupted", effectiveTeardownReason("transport_interrupted", false))
	require.Equal(t, "run_completed", effectiveTeardownReason("run_completed", true))
	require.Equal(t, "run_failed", effectiveTeardownReason("run_failed", false))
}

func waitForText(t *testing.T, b *syncBuffer, needle string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(b.String(), needle) {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("did not observe %q in %q", needle, b.String())
}

// inFlight reports writes that have entered Write but not yet left it.
// Tests use it to prove the monitor was joined before the command returned.
func (s *syncWriter) inFlight() int64 { return s.active.Load() }
