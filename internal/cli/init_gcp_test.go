package cli

import (
	"context"
	"strings"
	"testing"
)

// B7: init-gcp-project against an injected gcloud seam (no real gcloud).
type fakeInitGCP struct{ calls [][]string }

func (f *fakeInitGCP) run(_ context.Context, args ...string) (string, error) {
	f.calls = append(f.calls, append([]string(nil), args...))
	key := strings.Join(args, " ")
	switch {
	case strings.HasPrefix(key, "auth list"):
		return "someone@example.com\n", nil
	case strings.HasPrefix(key, "projects describe"):
		return "my-proj-123\n", nil
	case strings.HasPrefix(key, "services list"):
		return "colaboratory.googleapis.com\n", nil
	case strings.HasPrefix(key, "config get-value"):
		return "my-proj-123\n", nil
	}
	return "", nil
}

func setInitGCPFake(t *testing.T) *fakeInitGCP {
	t.Helper()
	f := &fakeInitGCP{}
	prev := initGCPGCloudRunner
	initGCPGCloudRunner = f.run
	t.Cleanup(func() { initGCPGCloudRunner = prev })
	return f
}

func TestInitGCPProjectCheckIsReadOnly(t *testing.T) {
	fake := setInitGCPFake(t)
	h := newHarness(t)
	if code := h.run(t, "", "init-gcp-project", "--project", "my-proj-123", "--check"); code != 0 {
		t.Fatalf("exit=%d stderr=%q stdout=%q", code, h.stderr.String(), h.stdout.String())
	}
	if len(fake.calls) == 0 {
		t.Fatal("check made no gcloud calls")
	}
	for _, call := range fake.calls {
		joined := strings.Join(call, " ")
		if strings.Contains(joined, " set ") || strings.Contains(joined, " enable ") || strings.HasPrefix(joined, "config set") || strings.HasPrefix(joined, "services enable") {
			t.Fatalf("check mutated: %q", joined)
		}
	}
	if !strings.Contains(h.stdout.String(), "gcp.colaboratory-api") {
		t.Fatalf("stdout lacks checks: %q", h.stdout.String())
	}
}

func TestInitGCPProjectDryRunMakesNoCalls(t *testing.T) {
	fake := setInitGCPFake(t)
	h := newHarness(t)
	if code := h.run(t, "", "init-gcp-project", "--project", "my-proj-123", "--dry-run"); code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
	}
	if len(fake.calls) != 0 {
		t.Fatalf("dry-run called gcloud: %v", fake.calls)
	}
	for _, want := range []string{"config set quota/project my-proj-123", "services enable colaboratory.googleapis.com"} {
		if !strings.Contains(h.stdout.String(), want) {
			t.Fatalf("plan lacks %q: %q", want, h.stdout.String())
		}
	}
}

func TestInitGCPProjectApplyRequiresConfirm(t *testing.T) {
	fake := setInitGCPFake(t)
	h := newHarness(t)
	// No --yes and stdin is not a TTY in the harness: must refuse, zero calls.
	code := h.run(t, "", "init-gcp-project", "--project", "my-proj-123", "--apply")
	if code == 0 {
		t.Fatalf("apply without confirm succeeded: stdout=%q", h.stdout.String())
	}
	if len(fake.calls) != 0 {
		t.Fatalf("unconfirmed apply called gcloud: %v", fake.calls)
	}
}

func TestInitGCPProjectApplyWithYesRunsPlan(t *testing.T) {
	fake := setInitGCPFake(t)
	h := newHarness(t)
	if code := h.run(t, "", "--yes", "init-gcp-project", "--project", "my-proj-123", "--apply"); code != 0 {
		t.Fatalf("exit=%d stderr=%q stdout=%q", code, h.stderr.String(), h.stdout.String())
	}
	if len(fake.calls) != 2 {
		t.Fatalf("calls = %v", fake.calls)
	}
	if got := strings.Join(fake.calls[0], " "); got != "config set quota/project my-proj-123" {
		t.Fatalf("call0 = %q", got)
	}
	if got := strings.Join(fake.calls[1], " "); got != "services enable colaboratory.googleapis.com --project=my-proj-123" {
		t.Fatalf("call1 = %q", got)
	}
	// Explain-first: the plan is printed before/with the apply.
	if !strings.Contains(h.stdout.String()+h.stderr.String(), "config set quota/project") {
		t.Fatalf("explain plan not printed: stdout=%q stderr=%q", h.stdout.String(), h.stderr.String())
	}
}

func TestInitGCPProjectExplainApplyMakesNoCalls(t *testing.T) {
	fake := setInitGCPFake(t)
	h := newHarness(t)
	if code := h.run(t, "", "--explain", "init-gcp-project", "--project", "my-proj-123", "--apply"); code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
	}
	if len(fake.calls) != 0 {
		t.Fatalf("explain+apply called gcloud: %v", fake.calls)
	}
}

func TestInitGCPProjectInvalidProjectRejectedBeforeCalls(t *testing.T) {
	fake := setInitGCPFake(t)
	h := newHarness(t)
	if code := h.run(t, "", "--yes", "init-gcp-project", "--project", "--evil", "--apply"); code == 0 {
		t.Fatal("invalid project accepted")
	}
	if len(fake.calls) != 0 {
		t.Fatalf("invalid project reached gcloud: %v", fake.calls)
	}
}
