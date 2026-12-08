package doctor

import (
	"context"
	"strings"
	"testing"
)

// BUG-10: the re-consent hint must direct the user to host sign-in
// (logout + re-authenticate with --scopes=full). 'golab auth' is the
// in-VM command and must never be suggested as the fix.
func TestWave1ReconsentHintDirectsToLogout(t *testing.T) {
	cfg := prereqConfig(map[string]string{}, t.TempDir(), noADCFile, &fakeGCloudRunner{out: "proj\n"})
	cfg.AuthProvider, cfg.ScopeMode = "oauth2", "minimal"
	p := InspectPrerequisites(context.Background(), cfg)
	if p.ReconsentHint == "" {
		t.Fatal("expected a re-consent hint for oauth2+minimal")
	}
	if strings.Contains(p.ReconsentHint, "re-run 'golab auth'") {
		t.Fatalf("hint still conflates in-VM 'golab auth' with host sign-in: %q", p.ReconsentHint)
	}
	for _, want := range []string{"logout", "--scopes=full"} {
		if !strings.Contains(p.ReconsentHint, want) {
			t.Errorf("hint missing %q: %q", want, p.ReconsentHint)
		}
	}
}
