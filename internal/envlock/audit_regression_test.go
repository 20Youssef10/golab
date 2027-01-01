package envlock

import "testing"

// BE-46: pip freeze lines can carry VCS URLs whose scheme is not http(s).
// Credential-bearing userinfo must be scrubbed whatever the scheme.
func TestScrubRequirementCoversNonHTTPURLUserinfo(t *testing.T) {
	cases := map[string]string{
		"pkg @ ssh://git:tok123@example.com/o/r.git@v1": "pkg @ ssh://REDACTED@example.com/o/r.git@v1",
		"pkg @ git+ssh://git@github.com/o/r.git@v1":     "pkg @ git+ssh://REDACTED@github.com/o/r.git@v1",
		"pkg @ ftp://user:pw@example.com/pub/pkg.whl":   "pkg @ ftp://REDACTED@example.com/pub/pkg.whl",
		"pkg @ SSH://git:tok123@example.com/o/r.git":    "pkg @ SSH://REDACTED@example.com/o/r.git",
		"pkg @ https://user:pw@example.com/x":           "pkg @ https://REDACTED@example.com/x",
		// No userinfo: nothing to scrub, even with "@" later in the path.
		"pkg @ ssh://example.com/o/r.git":        "pkg @ ssh://example.com/o/r.git",
		"pkg @ git+ssh://github.com/o/repo@v1":   "pkg @ git+ssh://github.com/o/repo@v1",
		"pkg @ git+https://github.com/o/repo@v1": "pkg @ git+https://github.com/o/repo@v1",
	}
	for in, want := range cases {
		if got := scrubRequirement(in); got != want {
			t.Errorf("scrubRequirement(%q) = %q; want %q", in, got, want)
		}
		if g, w := scrubRequirement(in), scrubRequirement(in); g != w {
			t.Errorf("scrubRequirement is not idempotent for %q: %q vs %q", in, g, w)
		}
	}
}
