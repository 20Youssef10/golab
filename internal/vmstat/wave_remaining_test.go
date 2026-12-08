package vmstat

import (
	"strings"
	"testing"
)

// A2: a >1MiB follow burst must report truncated=true and an offset at the
// bytes actually read (start+1MiB), not the file size, so the next poll
// resumes there instead of skipping bytes.
func TestBuildTailCodeTruncatedFlagAndResumeOffset(t *testing.T) {
	code := BuildTailCode("/content/app.log", 10, 100, false)
	for _, want := range []string{`"truncated"`, "next_offset", "start + len(data)"} {
		if !strings.Contains(code, want) {
			t.Fatalf("tail snippet missing %q:\n%s", want, code)
		}
	}
	res, err := ParseTail(envelope(TailResult{Offset: 100 + 1048576, Chunk: "x", Exists: true, Truncated: true}))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated || res.Offset != 100+1048576 {
		t.Fatalf("truncated tail not round-tripped: %+v", res)
	}
	// Legacy envelopes without the field decode as not truncated.
	legacy, err := ParseTail(envelope(map[string]any{"offset": 5, "chunk": "hi", "exists": true, "error": ""}))
	if err != nil || legacy.Truncated {
		t.Fatalf("legacy tail: %+v err=%v", legacy, err)
	}
}
