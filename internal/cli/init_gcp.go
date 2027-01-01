package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/20Youssef10/golab/internal/doctor"
)

// initGCPGCloudRunner is the test seam for every gcloud invocation this
// command makes (nil in production -> execGCloudArgv). Tests inject a fake
// recorder; no real gcloud is ever spawned by a test.
var initGCPGCloudRunner doctor.GCloudRunner

// execGCloudArgv runs gcloud with an explicit argv slice only (never a
// shell, never string splicing), bounded per call. The binary is resolved
// via PATH at call time; argv elements are the fixed/validated ones built
// by this package.
func execGCloudArgv(ctx context.Context, args ...string) (string, error) {
	path, err := exec.LookPath("gcloud")
	if err != nil {
		return "", err
	}
	probeCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	out, err := exec.CommandContext(probeCtx, path, args...).CombinedOutput()
	return string(out), err
}

func gcpRunner() doctor.GCloudRunner {
	if initGCPGCloudRunner != nil {
		return initGCPGCloudRunner
	}
	return execGCloudArgv
}

func initGCPProjectCommand() *cobra.Command {
	var project string
	var dryRun, apply, check bool
	var asJSON bool
	cmd := &cobra.Command{
		Use:         "init-gcp-project",
		Annotations: map[string]string{noTTLEnforcementAnnotation: "true"},
		Short:       "Check (and, only after explain + confirm, set up) a GCP project for the Public API",
		Long: "Read-only checks report auth scopes, the ADC/quota-project signal and " +
			"whether colaboratory.googleapis.com is enabled for --project. --apply " +
			"prints the exact gcloud commands first and runs them only after an " +
			"explicit --yes or interactive confirmation; --dry-run and --explain " +
			"never call gcloud mutating verbs.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			d := depsOf(cmd)
			ctx := cmd.Context()
			if project != "" {
				if err := doctor.ValidateGCPProjectID(project); err != nil {
					return usagef("[colab] init-gcp-project: %v", err)
				}
			}
			plan := doctor.GCPApplyPlan(project)
			printPlan := func() {
				fmt.Fprintln(d.Stdout, "[colab] init-gcp-project plan:")
				fmt.Fprintf(d.Stdout, "  project: %s\n", projectOrPlaceholder(project))
				for _, argv := range plan {
					fmt.Fprintf(d.Stdout, "  would run: gcloud %s\n", strings.Join(argv, " "))
				}
			}
			if explainRequested(cmd) || dryRun {
				printPlan()
				if dryRun && !explainRequested(cmd) {
					fmt.Fprintln(d.Stdout, "[colab] dry-run: no gcloud commands were run")
				}
				return nil
			}
			if apply {
				if project == "" {
					return usagef("[colab] init-gcp-project --apply requires --project ID")
				}
				// Explain-first + explicit confirm: the plan is printed
				// before any mutation, and mutation needs --yes or an
				// interactive yes on a TTY (confirmPrompt refuses otherwise).
				printPlan()
				if !assumeYes(cmd) {
					ok, err := confirmPrompt(d, fmt.Sprintf("[colab] Apply GCP project setup for %s? [y/N] ", project),
						"Refusing to mutate GCP without confirmation: re-run with --yes (or COLAB_ASSUME_YES=1) in a terminal after reviewing the plan above.")
					if err != nil {
						return err
					}
					if !ok {
						fmt.Fprintln(d.Stderr, "[colab] Aborted; no changes made.")
						return nil
					}
				}
				runner := gcpRunner()
				for _, argv := range plan {
					if _, err := runner(ctx, argv...); err != nil {
						return errors.New("init-gcp-project: gcloud " + strings.Join(argv[:2], " ") + " failed: " + err.Error())
					}
				}
				fmt.Fprintf(d.Stderr, "[colab] GCP project setup applied for %s.\n", project)
				return nil
			}
			// Default / --check: read-only diagnosis only. Probes go through
			// doctor.DefaultGCloudRunner (1.2s bound + read-only allowlist)
			// unless a test seam is injected; the 60s apply runner below is
			// only for the fixed, already-confirmed mutating plan.
			_ = check
			readRunner := gcpRunner()
			if initGCPGCloudRunner == nil {
				readRunner = doctor.DefaultGCloudRunner
			}
			// AUTH-02: resolve provider and scopes for the ACTIVE account, as
			// whoami does (utility_extra.go); the global config can disagree
			// with a named profile and misreported the prerequisite checks.
			activeAccount := d.CurrentAccountName()
			cfg := doctor.PrerequisiteConfig{
				Getenv:       os.Getenv,
				AuthProvider: string(d.EffectiveAuthProvider(activeAccount)),
				ScopeMode:    string(d.EffectiveScopeMode(activeAccount)),
				RunGCloud:    readRunner,
			}
			checks := doctor.InspectGCPProject(ctx, cfg, project)
			if asJSON {
				b, err := json.MarshalIndent(struct {
					Schema  string         `json:"schema"`
					Project string         `json:"project,omitempty"`
					Checks  []doctor.Check `json:"checks"`
				}{Schema: "golab/init-gcp-project/1", Project: project, Checks: checks}, "", "  ")
				if err != nil {
					return err
				}
				fmt.Fprintln(d.Stdout, string(b))
			} else {
				for _, c := range checks {
					fmt.Fprintf(d.Stdout, "[doctor] %s: %s — %s\n", c.Name, c.Status, c.Detail)
					if c.Remediation != "" && c.Status != "pass" {
						fmt.Fprintf(d.Stdout, "         -> %s\n", c.Remediation)
					}
				}
			}
			for _, c := range checks {
				if c.Status == "fail" {
					return exitf(1, "")
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&project, "project", "", "GCP project ID to check (and set up with --apply)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Print the apply plan only; run no gcloud commands")
	cmd.Flags().BoolVar(&apply, "apply", false, "Apply the plan after printing it and obtaining explicit confirmation (--yes or interactive)")
	cmd.Flags().BoolVar(&check, "check", false, "Run read-only checks only (the default when neither --dry-run nor --apply is given)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Emit the check report as a single JSON document")
	return cmd
}

func projectOrPlaceholder(project string) string {
	if project == "" {
		return "<not specified; pass --project ID>"
	}
	return project
}

func registerInitGCPCommand(root *cobra.Command) { root.AddCommand(initGCPProjectCommand()) }
