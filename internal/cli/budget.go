package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/20Youssef10/golab/internal/app"
	"github.com/20Youssef10/golab/internal/budget"
	"github.com/20Youssef10/golab/internal/colabapi"
	"github.com/20Youssef10/golab/internal/logx"
)

// NewBudgetCommand reports an advisory compute-unit budget decision. It only
// calls GET /tun/m/ccu-info; it never allocates and never computes a price.
func NewBudgetCommand() *cobra.Command {
	var profile, profileName string
	var maxBalance, minBalance, maxHourly float64
	var enforce, asJSON bool
	cmd := &cobra.Command{
		Use:         "budget",
		Annotations: map[string]string{noTTLEnforcementAnnotation: "true"},
		Short:       "Show an advisory compute-unit budget decision (no allocation)",
		Args:        noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			d := depsOf(cmd)
			if profile == "" && strings.TrimSpace(profileName) != "" {
				return usagef("[colab] budget: --profile-name requires --profile.")
			}
			// BE-45: --min-balance names the reserve floor accurately;
			// --max-balance is its legacy alias. Conflicting values are refused.
			if cmd.Flags().Changed("min-balance") && cmd.Flags().Changed("max-balance") && minBalance != maxBalance {
				return usagef("[colab] budget: --min-balance (%g) and --max-balance (%g) disagree; they name the same reserve floor.", minBalance, maxBalance)
			}
			if cmd.Flags().Changed("min-balance") {
				maxBalance = minBalance
			}
			policy := budget.Policy{
				MaxBalance: maxBalance, MaxHourly: maxHourly, Enforce: enforce,
			}
			if profile != "" {
				p, err := budget.LoadProfile(cmd.Context(), profile, profileName)
				if err != nil {
					return exitf(2, "[colab] budget: %s", err)
				}
				if !cmd.Flags().Changed("max-balance") {
					policy.MaxBalance = p.MaxBalance
				}
				if !cmd.Flags().Changed("max-hourly") {
					policy.MaxHourly = p.MaxHourly
				}
			}
			var usage *colabapi.Consumption
			client, err := d.ColabClient(cmd.Context())
			if err != nil {
				return err
			}
			// Tier 1 item 3: sample ccu-info into the private CU ledger.
			// H-03: a failed sample is surfaced on stderr rather than
			// silently swallowed; the decision then reports usage as
			// unknown (and --enforce denies) instead of looking routine.
			consumption, err := sampleCCU(cmd.Context(), d, client, "budget")
			if err != nil {
				fmt.Fprintf(d.Stderr, "[colab] budget: ccu-info unavailable (%s); decision will be reported as unknown.\n", logx.Redact(err.Error()))
			} else {
				usage = consumption
			}
			decision, err := budget.Check(cmd.Context(), usage, policy)
			if err != nil {
				return err
			}
			if asJSON {
				b, err := json.MarshalIndent(decision, "", "  ")
				if err != nil {
					return err
				}
				fmt.Fprintln(d.Stdout, string(b))
			} else {
				status := "allowed"
				if !decision.Allowed {
					status = "denied"
				}
				fmt.Fprintf(d.Stdout, "[budget] status=%s enforced=%t source=%s\n",
					status, decision.Enforced, decision.Source)
				for _, reason := range decision.Reasons {
					fmt.Fprintf(d.Stdout, "[budget] - %s\n", reason)
				}
			}
			if !decision.Allowed {
				return errors.New("budget: allocation denied by --enforce")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&profile, "profile", "", "Optional golab.yaml profile file")
	cmd.Flags().StringVar(&profileName, "profile-name", "", "Named profile inside golab.yaml")
	cmd.Flags().Float64Var(&minBalance, "min-balance", 0, "Minimum compute-unit balance to keep in reserve")
	cmd.Flags().Float64Var(&maxBalance, "max-balance", 0, "Legacy alias of --min-balance: minimum compute-unit balance to keep in reserve")
	cmd.Flags().Float64Var(&maxHourly, "max-hourly", 0, "Advisory maximum compute units/hour")
	cmd.Flags().BoolVar(&enforce, "enforce", false, "Refuse an allocation when a threshold is tripped")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Emit the decision as JSON")
	return cmd
}

// RegisterBudgetCommands adds `budget` to the root command tree.
func RegisterBudgetCommands(root *cobra.Command) { root.AddCommand(NewBudgetCommand()) }

// budgetCheckFn is the decision hook used by guardBudget. The policy is a
// pointer so a test can inject `--enforce` into the same value the guard uses
// to choose denial over an advisory. Production delegates to budget.Check.
var budgetCheckFn = func(ctx context.Context, usage *colabapi.Consumption, policy *budget.Policy) (budget.Decision, error) {
	return budget.Check(ctx, usage, *policy)
}

// guardBudget applies an OPTIONAL golab.yaml profile before a billable call.
// Without a profile it is a no-op; with one it is advisory unless the profile
// sets enforce: true. Thresholds are compute units only — no dollar prices are
// invented. Auth/network failures are reported by the real command, not here.
//
// B-05 (WS4 F-02): if the caller explicitly requested a profile (see
// budgetProfileExplicitlyRequested) and the file or the named profile is
// missing, the guard fails closed with a usage error (exit 2), exactly like
// a malformed profile. Only the never-configured default keeps the silent
// no-op; no warning is emitted there, preserving the advisory noise
// contract (see TestGuardBudgetAdvisoryStaysSilentOnUsageError).
func guardBudget(ctx context.Context, d *app.Deps, cmd *cobra.Command) error {
	if cmd == nil || explainRequested(cmd) {
		return nil
	}
	path := os.Getenv("GOLAB_BUDGET_FILE")
	if path == "" {
		path = "golab.yaml"
	}
	policy, err := budget.LoadProfile(ctx, path, budgetProfileName(cmd))
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, budget.ErrProfileNotFound) {
		if budgetProfileExplicitlyRequested(cmd) {
			return exitf(2, "[colab] invalid budget profile: %s", logx.Redact(err.Error()))
		}
		return nil
	}
	if err != nil {
		return exitf(2, "[colab] invalid budget profile: %s", logx.Redact(err.Error()))
	}
	return guardBudgetWithPolicy(ctx, d, policy)
}

// budgetProfileExplicitlyRequested reports whether the caller explicitly
// asked for a budget profile (B-05). Explicit means any of: the persistent
// --budget-profile flag was changed on the command line (the root flag's
// default is seeded from GOLAB_BUDGET_PROFILE or "default", so Changed —
// not the value — distinguishes an explicit request, including an explicit
// "default", from the never-configured default), or GOLAB_BUDGET_FILE is
// set, or GOLAB_BUDGET_PROFILE is set to a non-blank value (including an
// explicit "default"). Commands without the root flag (bare cobra commands)
// fall back to the two environment checks.
func budgetProfileExplicitlyRequested(cmd *cobra.Command) bool {
	if cmd != nil && cmd.Root() != nil {
		if f := cmd.Root().PersistentFlags().Lookup("budget-profile"); f != nil && f.Changed {
			return true
		}
	}
	if strings.TrimSpace(os.Getenv("GOLAB_BUDGET_FILE")) != "" {
		return true
	}
	return strings.TrimSpace(os.Getenv("GOLAB_BUDGET_PROFILE")) != ""
}

// budgetProfileName resolves the profile the guard loads. The persistent flag
// already defaults to GOLAB_BUDGET_PROFILE (or "default"), so an explicit flag
// wins over the environment. Commands invoked without the root flag (for
// example, unit calls with a bare cobra command) fall back to the environment
// and then to "default", preserving the historical behaviour.
func budgetProfileName(cmd *cobra.Command) string {
	if cmd != nil && cmd.Root() != nil {
		if v, err := cmd.Root().PersistentFlags().GetString("budget-profile"); err == nil && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return envOr("GOLAB_BUDGET_PROFILE", "default")
}

// guardBudgetWithPolicy applies a resolved policy before a billable call. The
// policy is passed in so the usage-unavailable behaviour can be tested with an
// injected Enforce value without depending on profile parsing.
func guardBudgetWithPolicy(ctx context.Context, d *app.Deps, policy budget.Policy) error {
	client, err := d.ColabClient(ctx)
	if err != nil {
		return budgetUsageUnavailable(policy, err)
	}
	// Tier 1 item 3: every ccu-info fetch is sampled into the private ledger.
	usage, err := sampleCCU(ctx, d, client, "guard")
	if err != nil {
		return budgetUsageUnavailable(policy, err)
	}
	decision, err := budgetCheckFn(ctx, usage, &policy)
	if err != nil {
		return errors.New("budget check: " + err.Error())
	}
	if decision.Allowed {
		return nil
	}
	msg := strings.Join(decision.Reasons, "; ")
	if policy.Enforce {
		return fmt.Errorf("budget guard: %s", msg)
	}
	fmt.Fprintf(d.Stderr, "[colab] budget advisory: %s\n", msg)
	return nil
}

// budgetUsageUnavailable fails closed when an enforced guard cannot read
// ccu-info: an unknown balance is never permission to allocate. Advisory mode
// keeps the historical silent no-op.
func budgetUsageUnavailable(policy budget.Policy, err error) error {
	if !policy.Enforce {
		return nil
	}
	return errors.New("budget guard: usage unavailable: " + err.Error())
}
