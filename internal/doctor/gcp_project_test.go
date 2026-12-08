package doctor

import (
	"context"
	"os"
	"strings"
	"testing"
)

// B7: InspectGCPProject is read-only: auth scopes, quota project, project
// existence and colaboratory API status, with no values printed.
type gcpFakeRunner struct {
	calls [][]string
	outs  map[string]string
}

func (f *gcpFakeRunner) run(_ context.Context, args ...string) (string, error) {
	f.calls = append(f.calls, append([]string(nil), args...))
	key := strings.Join(args, " ")
	for prefix, out := range f.outs {
		if strings.HasPrefix(key, prefix) {
			return out, nil
		}
	}
	return "", nil
}

func gcpCfg(run func(context.Context, ...string) (string, error)) PrerequisiteConfig {
	return PrerequisiteConfig{
		Getenv:       func(k string) string { return map[string]string{"GOOGLE_CLOUD_QUOTA_PROJECT": "my-quota-proj"}[k] },
		ReadFile:     noADCFile,
		UserHomeDir:  func() (string, error) { return tHome(), nil },
		RunGCloud:    run,
		AuthProvider: "oauth2",
		ScopeMode:    "full",
	}
}

func tHome() string { return os.TempDir() }

func TestInspectGCPProjectReadOnlyChecks(t *testing.T) {
	fake := &gcpFakeRunner{outs: map[string]string{
		"auth list":         "someone@example.com\n",
		"projects describe": "my-proj\n",
		"services list":     "colaboratory.googleapis.com\n",
		"config get-value":  "my-proj\n",
	}}
	checks := InspectGCPProject(context.Background(), gcpCfg(fake.run), "my-proj")
	byName := map[string]Check{}
	for _, c := range checks {
		byName[c.Name] = c
	}
	for _, want := range []string{"gcp.auth-scopes", "gcp.auth-account", "gcp.project", "gcp.colaboratory-api", "api.quota-project"} {
		c, ok := byName[want]
		if !ok {
			t.Fatalf("missing check %s in %v", want, checks)
		}
		if c.Status != "pass" {
			t.Errorf("%s status=%q detail=%q", want, c.Status, c.Detail)
		}
		if strings.Contains(c.Detail, "someone@example.com") {
			t.Errorf("%s leaked account value: %q", want, c.Detail)
		}
	}
	for _, call := range fake.calls {
		joined := strings.Join(call, " ")
		for _, banned := range []string{" set ", " enable ", "unset", "create", "add-iam"} {
			if strings.Contains(" "+joined+" ", banned) {
				t.Fatalf("mutation in read-only check call: %q", joined)
			}
		}
	}
}

func TestInspectGCPProjectAPIDisabledFails(t *testing.T) {
	fake := &gcpFakeRunner{outs: map[string]string{
		"auth list":         "a@b.c\n",
		"projects describe": "my-proj\n",
		"services list":     "",
	}}
	checks := InspectGCPProject(context.Background(), gcpCfg(fake.run), "my-proj")
	for _, c := range checks {
		if c.Name == "gcp.colaboratory-api" && c.Status != "fail" {
			t.Fatalf("disabled API check = %+v, want fail", c)
		}
	}
}

func TestGCPProjectValidationAndPlan(t *testing.T) {
	for _, bad := range []string{"", "-evil", "--project=x", "a/b", "has space", "UPPER"} {
		if err := ValidateGCPProjectID(bad); err == nil {
			t.Errorf("ValidateGCPProjectID(%q) accepted", bad)
		}
	}
	if err := ValidateGCPProjectID("my-proj-123"); err != nil {
		t.Errorf("valid project rejected: %v", err)
	}
	plan := GCPApplyPlan("my-proj-123")
	if len(plan) != 2 || strings.Join(plan[0], " ") != "config set quota/project my-proj-123" ||
		strings.Join(plan[1], " ") != "services enable colaboratory.googleapis.com --project=my-proj-123" {
		t.Fatalf("plan = %v", plan)
	}
}
