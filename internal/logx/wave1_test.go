package logx

import (
	"fmt"
	"strings"
	"testing"
)

// H-09: %#v (and %q) must not bypass Secret redaction via String().
func TestWave1SecretFormatRedactsAllVerbs(t *testing.T) {
	const canary = "wave1-format-canary-1234567890"
	s := NewSecret(canary)
	for verb, got := range map[string]string{
		"%v":  fmt.Sprintf("%v", s),
		"%s":  fmt.Sprintf("%s", s),
		"%q":  fmt.Sprintf("%q", s),
		"%#v": fmt.Sprintf("%#v", s),
		"%+v": fmt.Sprintf("%+v", s),
	} {
		if strings.Contains(got, canary) {
			t.Errorf("verb %s leaked the secret: %q", verb, got)
		}
	}
	if got := fmt.Sprintf("%#v", s); !strings.Contains(got, "REDACTED") {
		t.Errorf("%%#v = %q; want REDACTED placeholder", got)
	}
}

// H-09: free-form patterns must cover x-colab-ssh-token and x-goog-api-key
// in header, query and JSON forms, matching the other credential keys.
func TestWave1RedactCoversSSHAndGoogleAPIKeys(t *testing.T) {
	const canary = "wave1-freeform-canary-1234"
	for _, in := range []string{
		"X-Colab-Ssh-Token: " + canary,
		"X-Goog-Api-Key: " + canary,
		"https://example.test/?x-goog-api-key=" + canary,
		"https://example.test/?x-colab-ssh-token=" + canary,
		`{"x-colab-ssh-token":"` + canary + `"}`,
		`{"x-goog-api-key":"` + canary + `"}`,
	} {
		if out := Redact(in); strings.Contains(out, canary) {
			t.Errorf("Redact leaked %q: %q", in, out)
		}
	}
	if !IsSensitiveKey("x-goog-api-key") {
		t.Error("IsSensitiveKey(x-goog-api-key) = false")
	}
	if !IsSensitivePayloadKey("X-Colab-Ssh-Token") {
		t.Error("IsSensitivePayloadKey(X-Colab-Ssh-Token) = false")
	}
}
