package doctor

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// GCP project setup checks (B7, AUDIT-05 Track 2): read-only diagnosis for
// `golab init-gcp-project`. Everything here is a GET-shaped gcloud probe:
// auth scopes/account presence, quota-project signal (via
// InspectPrerequisites), project existence, and whether
// colaboratory.googleapis.com is enabled. No value read from gcloud (the
// account name in particular) is copied into a check detail. Mutation is
// expressed only as a pure argv plan (GCPApplyPlan) for the CLI to run
// after an explicit --explain/confirm gate; this package never executes it.

// ValidateGCPProjectID guards every place a user-supplied project reaches
// an argv element: lowercase GCP-style ids only, never a leading dash
// (flag injection), slash, space or uppercase surprise.
var gcpProjectIDRE = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)

func ValidateGCPProjectID(id string) error {
	if !gcpProjectIDRE.MatchString(id) {
		return fmt.Errorf("invalid GCP project id %q: want lowercase letters, digits and hyphens (6-30 chars, no leading dash)", id)
	}
	return nil
}

// GCPApplyPlan returns the exact mutating argv the CLI would run for
// `init-gcp-project --apply`, in order. It is pure data: executing it is
// the caller's job, gated by explain/confirm. The project is validated by
// the caller before any argv is built.
func GCPApplyPlan(project string) [][]string {
	// Defence in depth: never build a mutating plan for an invalid id even
	// if a future caller forgets to validate first.
	if err := ValidateGCPProjectID(project); err != nil {
		return nil
	}
	return [][]string{
		{"config", "set", "quota/project", project},
		{"services", "enable", "colaboratory.googleapis.com", "--project=" + project},
	}
}

// readOnlyGCloudPrefixes are the argv prefixes DefaultGCloudRunner will
// execute. Anything else falls back to the historical quota/project probe
// so a caller-supplied mutation verb can never reach gcloud through the
// default runner.
var readOnlyGCloudPrefixes = [][]string{
	{"config", "get-value"},
	{"auth", "list"},
	{"projects", "describe"},
	{"services", "list"},
}

func isReadOnlyGCloudArgs(args []string) bool {
	for _, prefix := range readOnlyGCloudPrefixes {
		if len(args) < len(prefix) {
			continue
		}
		ok := true
		for i, p := range prefix {
			if args[i] != p {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// InspectGCPProject runs the read-only check suite for one target project
// ("" means derive what we can from local signals and skip project-scoped
// checks). It builds on InspectPrerequisites for the quota-project and
// re-consent signals.
func InspectGCPProject(ctx context.Context, cfg PrerequisiteConfig, project string) []Check {
	prereq := InspectPrerequisites(ctx, cfg)
	checks := PrerequisiteChecks(prereq)

	// Auth scopes: a re-consent hint means minimal OAuth2 scopes were seen.
	scopes := Check{Name: "gcp.auth-scopes", Status: "pass", Detail: "no re-consent hint from local scope indicators"}
	if prereq.ReconsentHint != "" {
		scopes.Status = "skip"
		scopes.Detail = prereq.ReconsentHint
	}
	checks = append(checks, scopes)

	run := cfg.RunGCloud
	if run == nil {
		run = DefaultGCloudRunner
	}
	probe := func(args ...string) (string, bool) {
		out, err := run(ctx, args...)
		if err != nil {
			return "", false
		}
		return out, true
	}
	nonEmptyToken := func(out string) bool {
		for _, line := range strings.Split(out, "\n") {
			v := strings.TrimSpace(line)
			if v == "" || strings.EqualFold(v, "(unset)") {
				continue
			}
			if len(strings.Fields(v)) == 1 {
				return true
			}
		}
		return false
	}

	// Active gcloud account presence (value never printed).
	account := Check{Name: "gcp.auth-account", Status: "skip", Detail: "gcloud unavailable or no signed-in account detected", Remediation: "run 'gcloud auth login' (human-only) and 'gcloud auth application-default login' if your workflow uses ADC"}
	if out, ok := probe("auth", "list", "--filter=status:ACTIVE", "--format=value(account)"); ok && nonEmptyToken(out) {
		account.Status = "pass"
		account.Detail = "an active gcloud account is present; value not printed"
		account.Remediation = ""
	}
	checks = append(checks, account)

	if project == "" {
		checks = append(checks,
			Check{Name: "gcp.project", Status: "skip", Detail: "no --project given and no project could be derived from read-only probes", Remediation: "pass --project ID (e.g. golab init-gcp-project --project my-proj)"},
			Check{Name: "gcp.colaboratory-api", Status: "skip", Detail: "project unknown; API status not checked", Remediation: "pass --project ID to check colaboratory.googleapis.com"},
		)
		return checks
	}

	proj := Check{Name: "gcp.project", Status: "fail", Detail: "gcloud could not describe the project", Remediation: "check the project id and 'gcloud projects describe' access, or create the project in the GCP console first"}
	if out, ok := probe("projects", "describe", project, "--format=value(projectId)"); ok && nonEmptyToken(out) {
		proj.Status = "pass"
		proj.Detail = "project exists; id not re-printed"
		proj.Remediation = ""
	}
	checks = append(checks, proj)

	api := Check{Name: "gcp.colaboratory-api", Status: "fail", Detail: "colaboratory.googleapis.com is not enabled (or could not be read) for the project", Remediation: "enable it with 'gcloud services enable colaboratory.googleapis.com --project=<id>' (golab init-gcp-project --apply does this after confirmation)"}
	if out, ok := probe("services", "list", "--enabled", "--project="+project, "--filter=config.name:colaboratory.googleapis.com", "--format=value(config.name)"); ok && strings.Contains(out, "colaboratory.googleapis.com") {
		api.Status = "pass"
		api.Detail = "colaboratory.googleapis.com is enabled for the project"
		api.Remediation = ""
	}
	checks = append(checks, api)
	return checks
}
