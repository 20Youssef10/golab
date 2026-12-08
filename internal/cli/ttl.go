package cli

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/20Youssef10/golab/internal/app"
	"github.com/20Youssef10/golab/internal/logx"
)

// ttlNow is a test seam with a time.Now default. The TTL check is deliberately
// LOCAL: it reads sessions.json only, starts no daemon and installs no timer.
var ttlNow = time.Now

const (
	ttlActionWarn = "warn"
	ttlActionStop = "stop"
)

// parseTTLAction validates the additive --ttl-action flag before allocation.
func parseTTLAction(value string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(value))
	if v == "" {
		return ttlActionWarn, nil
	}
	switch v {
	case ttlActionWarn, ttlActionStop:
		return v, nil
	default:
		return "", usagef("[colab] Invalid --ttl-action %q: expected warn or stop.", value)
	}
}

// ttlExpiry turns a --ttl duration into an absolute expiry. A non-positive
// duration means "no expiry" and is rejected by the command before this point.
func ttlExpiry(ttl time.Duration) *time.Time {
	if ttl <= 0 {
		return nil
	}
	v := ttlNow().Add(ttl).UTC()
	return &v
}

// humanDuration renders an elapsed duration the way the warning reads:
// "12m ago", "2h3m ago", "45s ago". No fractional seconds leak into output.
func humanDuration(d time.Duration) string {
	if d < 0 {
		d = -d
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	d = d.Round(time.Minute)
	h := int(d / time.Hour)
	m := int((d % time.Hour) / time.Minute)
	if h > 0 {
		return fmt.Sprintf("%dh%dm", h, m)
	}
	return fmt.Sprintf("%dm", m)
}

// checkExpiredSessions runs on every command invocation (from the root's
// PersistentPreRunE) after app.Deps has been resolved. It never calls the
// control plane to discover sessions: only local records carry ExpiresAt.
func checkExpiredSessions(ctx context.Context, d *app.Deps) {
	if d == nil || d.Store == nil {
		return
	}
	local, err := d.Store.List()
	if err != nil || len(local) == 0 {
		return
	}
	now := ttlNow()
	// Deterministic order (H-01): warnings and stops follow sorted session
	// names, never Go map iteration order.
	names := make([]string, 0, len(local))
	for name := range local {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		s := local[name]
		if s.ExpiresAt == nil || !now.After(*s.ExpiresAt) {
			continue
		}
		fmt.Fprintf(d.Stderr, "[colab] session %s expired %s ago.\n", name, humanDuration(now.Sub(*s.ExpiresAt)))
		if s.TTLAction != ttlActionStop {
			continue
		}
		// H-01: the local record is deleted ONLY after UnassignRuntime
		// succeeds. Deleting it after a failed unassign (transient 503,
		// expired auth) would orphan a billable VM with no local tracking.
		// On failure the record is kept — prune pending — the failure is
		// surfaced on stderr, and the next invocation retries. The check
		// itself stays non-fatal for the invoking command.
		var stopErr error
		client, err := d.ColabClient(ctx)
		if err != nil {
			stopErr = err
		} else {
			stopErr = client.UnassignRuntime(ctx, s.Endpoint, s.RuntimeName)
		}
		if stopErr != nil {
			// Persist the pending state so later commands (and `sessions`)
			// can tell this record is awaiting a remote stop that has not
			// succeeded yet, instead of inferring it from the failure text.
			if !s.TTLPrunePending {
				s.TTLPrunePending = true
				_ = d.Store.Put(s)
			}
			fmt.Fprintf(d.Stderr, "[colab] session %s expired %s ago; stopping it failed (%s): local record kept (prune pending) so the runtime stays tracked.\n",
				name, humanDuration(now.Sub(*s.ExpiresAt)), logx.Redact(stopErr.Error()))
			continue
		}
		if err := d.Store.Delete(name); err != nil {
			if !s.TTLPrunePending {
				s.TTLPrunePending = true
				_ = d.Store.Put(s)
			}
			fmt.Fprintf(d.Stderr, "[colab] session %s expired %s ago; runtime stopped but removing the local record failed (%s): prune pending.\n",
				name, humanDuration(now.Sub(*s.ExpiresAt)), logx.Redact(err.Error()))
		}
	}
}
