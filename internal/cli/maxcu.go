package cli

import (
	"context"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"

	"github.com/20Youssef10/golab/internal/app"
	"github.com/20Youssef10/golab/internal/colabapi"
	"github.com/20Youssef10/golab/internal/logx"
)

// runCUSampleInterval bounds in-run ccu-info polling. The loop is driven by a
// context and a stop channel, never by a daemon or a process-wide timer.
const runCUSampleInterval = 60 * time.Second

type cuSampler func(context.Context) (*colabapi.Consumption, error)

type cuMonitorConfig struct {
	Interval time.Duration
	MaxCU    float64
	Enforce  bool
	Sample   cuSampler
	Cancel   context.CancelFunc
	Stderr   io.Writer
	Now      func() time.Time
}

// runCUMonitorLoop samples ccu-info immediately and then at most once per
// interval until stopped or cancelled. A breach cancels the run context when
// enforcement is on; without --enforce it is advisory only.
//
// ccu-info is ACCOUNT-level, not per-session: the sampled delta belongs to the
// run window, so a balance at or below the ceiling is attributed to this run
// rather than to the ephemeral session's own metering.
func runCUMonitorLoop(ctx context.Context, stop <-chan struct{}, cfg cuMonitorConfig) <-chan struct{} {
	done := make(chan struct{})
	interval := cfg.Interval
	if interval <= 0 {
		interval = runCUSampleInterval
	}
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			u, err := cfg.Sample(ctx)
			if err == nil && u != nil && cfg.MaxCU > 0 && u.PaidComputeUnitsBalance <= cfg.MaxCU {
				observedAt := ""
				if cfg.Now != nil {
					observedAt = cfg.Now().UTC().Format(time.RFC3339)
				}
				fmt.Fprintf(cfg.Stderr,
					"[colab] compute unit ceiling exceeded at %s: balance %.2f compute units <= %.2f compute units (account-level during run window).\n",
					observedAt, u.PaidComputeUnitsBalance, cfg.MaxCU)
				if cfg.Enforce && cfg.Cancel != nil {
					cfg.Cancel()
				}
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-stop:
				return
			case <-ticker.C:
			}
		}
	}()
	return done
}

// syncWriter serializes writes to a shared destination. The CU monitor emits
// diagnostics from its own goroutine while the run is still writing to
// d.Stderr. os.Stderr tolerates concurrent Write calls, but a captured writer
// (bytes.Buffer in tests, io.Writer adapters in embedders) does not.
type syncWriter struct {
	mu     sync.Mutex
	w      io.Writer
	active atomic.Int64
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.active.Add(1)
	defer s.active.Add(-1)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// runCUMonitorStarter is a test seam with the production default: tests
// override it to fail monitor startup after allocation and prove the run
// still tears the VM down (H-02).
var runCUMonitorStarter = startRunCUMonitor

// runCUMonitor joins the sampling goroutine so a run can never leave one behind.
type runCUMonitor struct {
	stop     chan struct{}
	done     <-chan struct{}
	stopOnce sync.Once
	// breached records that enforcement cancelled the run context. A
	// transport-style error after that is an enforced stop, not a genuine
	// interruption to preserve for `resume` (H-02).
	breached atomic.Bool
}

func (m *runCUMonitor) Stop() {
	if m == nil {
		return
	}
	m.stopOnce.Do(func() {
		close(m.stop)
		<-m.done
	})
}

// startRunCUMonitor wires the in-run guard. It returns a derived context used
// for execution; the sampler keeps the parent context so cancelling the run
// does not abort the in-flight ccu-info fetch. No flags means no monitor.
func startRunCUMonitor(ctx context.Context, d *app.Deps, cmd *cobra.Command, maxCU float64, enforce bool) (context.Context, *runCUMonitor, error) {
	if maxCU <= 0 || cmd != nil && explainRequested(cmd) {
		return ctx, nil, nil
	}
	client, err := d.ColabClient(ctx)
	if err != nil {
		return ctx, nil, err
	}
	runCtx, cancelNow := context.WithCancel(ctx)
	stop := make(chan struct{})
	mon := &runCUMonitor{stop: stop}
	// The monitor loop only calls Cancel on an enforced breach; record that
	// fact before cancelling so the run can tell an enforced stop apart
	// from a genuine transport interruption (H-02).
	cancel := func() {
		mon.breached.Store(true)
		cancelNow()
	}
	// Route every later d.Stderr write through one mutex-protected writer.
	// Assigning the field (rather than only cfg.Stderr) matters: the monitor's
	// warning and the command's own diagnostics share the same destination,
	// and all helpers read d.Stderr from Deps at call time. SetStreams resets
	// the field on the next command, so this stays command-scoped.
	stderr := &syncWriter{w: d.Stderr}
	d.Stderr = stderr
	cfg := cuMonitorConfig{
		Interval: runCUSampleInterval,
		MaxCU:    maxCU,
		Enforce:  enforce,
		Sample: func(c context.Context) (*colabapi.Consumption, error) {
			return sampleCCU(c, d, client, "guard")
		},
		Cancel: cancel,
		Stderr: stderr,
		Now:    time.Now,
	}
	done := runCUMonitorLoop(ctx, stop, cfg)
	mon.done = done
	return runCtx, mon, nil
}

// precheckRunCU samples ccu-info once BEFORE createSession allocates a
// billable VM (H-02). When the balance is already at or below the --max-cu
// ceiling, enforcement refuses the allocation outright and advisory mode
// warns and continues — either way no VM is created just to be sampled at
// t=0 by the in-run monitor. A failed sample fails closed under --enforce
// (an unknown balance is never permission to allocate) and warns otherwise.
func precheckRunCU(ctx context.Context, d *app.Deps, cmd *cobra.Command, maxCU float64, enforce bool) error {
	if maxCU <= 0 || cmd != nil && explainRequested(cmd) {
		return nil
	}
	client, err := d.ColabClient(ctx)
	if err != nil {
		return cuPrecheckUnavailable(d, enforce, err)
	}
	usage, err := sampleCCU(ctx, d, client, "guard")
	if err != nil {
		return cuPrecheckUnavailable(d, enforce, err)
	}
	if usage == nil || usage.PaidComputeUnitsBalance > maxCU {
		return nil
	}
	detail := fmt.Sprintf("balance %.2f compute units <= %.2f compute units (account-level pre-check)", usage.PaidComputeUnitsBalance, maxCU)
	fmt.Fprintf(d.Stderr, "[colab] compute unit ceiling exceeded before allocation: %s.\n", detail)
	if enforce {
		return exitf(1, "[colab] compute unit ceiling exceeded before allocation: %s; allocation refused because --enforce was supplied.", detail)
	}
	return nil
}

func cuPrecheckUnavailable(d *app.Deps, enforce bool, err error) error {
	if enforce {
		return exitf(1, "[colab] compute unit pre-check unavailable: %s; allocation refused because --enforce was supplied.", logx.Redact(err.Error()))
	}
	fmt.Fprintf(d.Stderr, "[colab] compute unit pre-check unavailable (%s); continuing without a pre-check.\n", logx.Redact(err.Error()))
	return nil
}
