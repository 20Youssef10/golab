// Package logx provides typed secret redaction and slog setup.
//
// A Secret is safe to pass to fmt/slog: it always renders as REDACTED. The only
// way to obtain the underlying value is Reveal(). JSON marshalling preserves the
// real value so that credentials can be persisted by internal/state.
package logx

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// Secret wraps a credential so it cannot leak through logs or error messages.
type Secret struct{ v string }

// NewSecret wraps v.
func NewSecret(v string) Secret { return Secret{v: v} }

// Reveal returns the underlying credential. Call this only at the point of use
// (e.g. when setting an HTTP header), never on a logging path.
func (s Secret) Reveal() string { return s.v }

// String implements fmt.Stringer. It never reveals the secret.
func (s Secret) String() string { return "REDACTED" }

// Format implements fmt.Formatter so that %#v (Go-syntax) and %+v cannot
// bypass String() and print the underlying value in struct-literal form.
// Every verb renders exactly the REDACTED placeholder (%q keeps the
// surrounding quotes a quoted verb implies).
func (s Secret) Format(f fmt.State, verb rune) {
	if verb == 'q' {
		_, _ = io.WriteString(f, strconv.Quote("REDACTED"))
		return
	}
	_, _ = io.WriteString(f, "REDACTED")
}

// LogValue implements slog.LogValuer.
func (s Secret) LogValue() slog.Value { return slog.StringValue("REDACTED") }

// MarshalJSON persists the real value (state files must round-trip).
func (s Secret) MarshalJSON() ([]byte, error) { return json.Marshal(s.v) }

// UnmarshalJSON restores a persisted secret.
func (s *Secret) UnmarshalJSON(b []byte) error {
	var v string
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	s.v = v
	return nil
}

var (
	loggerMu sync.RWMutex
	logger   = slog.New(slog.NewTextHandler(io.Discard, nil))
)

// NewHandler returns the redacting handler used by Setup. Tests use it to
// assert that no secret survives on a log sink.
func NewHandler(w io.Writer, debug bool) slog.Handler {
	level := slog.LevelInfo
	if debug {
		level = slog.LevelDebug
	}
	return slog.NewTextHandler(w, &slog.HandlerOptions{Level: level, ReplaceAttr: redactAttr})
}

// Setup configures the process logger. Logging is off unless toStderr or debug
// is requested, matching the "off by default" rule in docs/03 §8.
func Setup(toStderr, debug bool) error {
	w := io.Writer(io.Discard)
	if toStderr || debug {
		w = os.Stderr
	}
	setLogger(slog.New(NewHandler(w, debug)))
	return nil
}

func redactAttr(groups []string, a slog.Attr) slog.Attr {
	// Free-form values (URLs, bodies) get a defensive regex pass too.
	if a.Value.Kind() == slog.KindString {
		a.Value = slog.StringValue(Redact(a.Value.String()))
	}
	if isSensitiveKey(a.Key) {
		if a.Value.Kind() != slog.KindAny || !isSecret(a.Value.Any()) {
			a.Value = slog.StringValue("REDACTED")
		}
	}
	return a
}

// IsSensitiveKey reports whether a payload key is credential-bearing. It is
// the single canonical table for structured redaction across logx, history,
// bundle and auditsec; callers should not maintain their own copies.
func IsSensitiveKey(key string) bool {
	k := strings.ToLower(key)
	k = strings.NewReplacer("_", "", "-", "", ".", "").Replace(k)
	switch k {
	case "authorization", "proxyauthorization", "cookie", "setcookie",
		"xcolabruntimeproxytoken",
		"xgoogcolabtoken", "xcolabtoken", "xcolabsshtoken", "xgoogapikey",
		"token", "accesstoken", "refreshtoken", "idtoken", "sessiontoken",
		"clientsecret", "secret", "code", "authcode", "verifier",
		"codeverifier", "password", "passwd", "assertion",
		"apikey", "credential", "credentials", "privatekey", "key":
		return true
	}
	return false
}

// IsSensitivePayloadKey reports whether a structured payload key is
// credential-bearing. Unlike IsSensitiveKey it does not treat the bare key
// "code" as a secret: history and notebook payloads legitimately store the
// user's Python code under that key. OAuth authorization codes use auth_code.
func IsSensitivePayloadKey(key string) bool {
	if strings.EqualFold(strings.NewReplacer("_", "", "-", "", ".", "").Replace(key), "code") {
		return false
	}
	return IsSensitiveKey(key)
}

// isSensitiveKey matches credential-bearing slog keys. The key is normalised
// (lower-cased with separators removed) so snake_case, kebab-case, camelCase and
// SCREAMING_SNAKE spellings of the same field are all covered — callers do not
// have to agree on a naming convention to stay safe.
func isSensitiveKey(key string) bool { return IsSensitiveKey(key) }

func isSecret(v any) bool {
	_, ok := v.(Secret)
	return ok
}

func setLogger(l *slog.Logger) {
	loggerMu.Lock()
	logger = l
	loggerMu.Unlock()
}

// Logger returns the process logger, never nil.
func Logger() *slog.Logger {
	loggerMu.RLock()
	defer loggerMu.RUnlock()
	return logger
}

var freeFormPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(\bbearer\s+)[A-Za-z0-9._~+/-]{8,}=*`),
	// JSON field forms. [_-]? absorbs snake_case, kebab-case and camelCase;
	// (?i) covers SCREAMING_SNAKE and any other capitalisation.
	// The value may contain escaped quotes (\") and backslashes; `[^"]*`
	// stopped at the first one and leaked the rest of the secret. The
	// replacement keeps the quotes so the field stays a JSON string.
	regexp.MustCompile(`(?i)("(?:id[_-]?token|access[_-]?token|refresh[_-]?token|session[_-]?token|client[_-]?secret|code[_-]?verifier|password|passwd|secret|assertion|x-goog-colab-token|x-colab-token|x-colab-ssh-token|x-goog-api-key|token|code)"\s*:\s*)"(?:[^"\\]|\\.)*"`),
	// Query-string forms (proxy tokens, OAuth codes, password/secret fields).
	regexp.MustCompile(`(?i)([?&](?:colab[_-]runtime[_-]proxy[_-]token|id[_-]?token|access[_-]?token|refresh[_-]?token|session[_-]?token|client[_-]?secret|auth[_-]?code|code[_-]?verifier|password|passwd|secret|assertion|x-goog-colab-token|x-colab-token|x-colab-ssh-token|x-goog-api-key|token|code|verifier)=)[^&\s"'#]+`),
	regexp.MustCompile(`(?i)(\b(?:x-colab-runtime-proxy-token|x-goog-colab-token|x-colab-token|x-colab-ssh-token|x-goog-api-key|authorization|proxy-authorization|cookie|set-cookie)\b[ \t]*:[ \t]*)[^\r\n]+`),
}

// Redact is a defensive pass over free-form bodies before they are logged.
func Redact(s string) string {
	for _, re := range freeFormPatterns {
		// JSON-field captures end just before the opening quote; keep the
		// value quoted so `"token":"REDACTED"` stays a valid JSON string.
		s = re.ReplaceAllStringFunc(s, func(m string) string {
			loc := re.FindStringSubmatchIndex(m)
			if loc == nil {
				return m
			}
			prefix := m[:loc[3]-loc[0]] // group 1 = everything before the secret
			if strings.HasSuffix(prefix, ":") || strings.HasSuffix(strings.TrimRight(prefix, " \t"), ":") {
				return prefix + `"REDACTED"`
			}
			return prefix + "REDACTED"
		})
	}
	return s
}
