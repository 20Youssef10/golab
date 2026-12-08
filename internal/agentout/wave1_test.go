package agentout

import (
	"bytes"
	"strings"
	"testing"
)

// H-09: CellResult.Data map keys are credential-bearing when they name a
// secret (IsSensitivePayloadKey); their values must be replaced even when
// the value itself is not token-shaped free-form text.
func TestWave1CellDataSensitiveKeysRedacted(t *testing.T) {
	var buf bytes.Buffer
	w, err := NewCellWriter(&buf, "ndjson")
	if err != nil {
		t.Fatal(err)
	}
	rec := CellResult{
		CellIndex: 0,
		Status:    "ok",
		Data: []DataItem{{
			"text/plain":        "hello",
			"token":             "CANARYTOKENVALUE1",
			"x-colab-ssh-token": "CANARYSSHVALUE2",
			"application/json":  map[string]any{"auth_code": "CANARYCODEVALUE3", "keep": "visible"},
		}},
	}
	if err := w.Emit(rec); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, canary := range []string{"CANARYTOKENVALUE1", "CANARYSSHVALUE2", "CANARYCODEVALUE3"} {
		if strings.Contains(out, canary) {
			t.Fatalf("canary %q leaked in cell record: %s", canary, out)
		}
	}
	if !strings.Contains(out, "visible") || !strings.Contains(out, "hello") {
		t.Fatalf("benign values were mangled: %s", out)
	}
}
