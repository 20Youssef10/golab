package colabapi

// Regression tests for the 2026-01-01 codebase audit (colabapi findings
// BE-13, BE-14, BE-16, BE-17, BE-18). No upstream Python port: these pin
// golab-side hardening that the upstream client does not implement.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/20Youssef10/golab/internal/testutil/fakecolab"
)

func newPublicTestClient(t *testing.T, fake *fakecolab.Server) *client {
	t.Helper()
	c, err := New(Config{
		Domain: fake.TunURL(), PublicAPI: fake.PublicURL(),
		HTTPClient: fake.Client(), ClientAgent: "colab-go-test", UsePublicAPI: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	impl, ok := c.(*client)
	if !ok {
		t.Fatalf("unexpected client type %T", c)
	}
	return impl
}

// BE-13: an absent or unparseable expireTime means the token lifetime is
// unknown. It must be reported as zero (types.go: "zero means unknown"),
// never fabricated as an hour, or callers persist a token expiry that the
// server never stated.
func TestMapPublicRuntimeReportsUnknownTokenLifetimeAsZero(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cases := map[string]string{
		"absent":       "",
		"blank":        "   ",
		"unparseable":  "not-a-timestamp",
		"already past": now.Add(-time.Minute).Format(time.RFC3339),
	}
	for name, expireTime := range cases {
		var r publicRuntime
		r.Name = "runtimes/r-1"
		r.ConnectionInfo.ExpireTime = expireTime
		got := mapPublicRuntime(r, now)
		if got.RuntimeProxyInfo.TokenExpiresInSeconds != 0 || got.ExpiresInSeconds != 0 || got.ExpireTime != "" {
			t.Errorf("%s: expireTime=%q mapped to token lifetime %d / expiresInSeconds %d / expireTime %q; want all zero/empty",
				name, expireTime, got.RuntimeProxyInfo.TokenExpiresInSeconds, got.ExpiresInSeconds, got.ExpireTime)
		}
	}

	// A real future expiry is still reported as the remaining lifetime.
	var r publicRuntime
	r.Name = "runtimes/r-1"
	r.ConnectionInfo.ExpireTime = now.Add(2 * time.Hour).Format(time.RFC3339)
	got := mapPublicRuntime(r, now)
	if got.RuntimeProxyInfo.TokenExpiresInSeconds != 7200 || got.ExpiresInSeconds != 7200 {
		t.Fatalf("future expiry mapped to token lifetime %d / expiresInSeconds %d; want 7200",
			got.RuntimeProxyInfo.TokenExpiresInSeconds, got.ExpiresInSeconds)
	}
}

// BE-14: a runtime name is server-returned (or persisted from an earlier
// response), so it is untrusted path input. unassignPublic must refuse a
// name that would steer the DELETE outside /v1beta/runtimes — traversal,
// query/fragment markers, backslashes and percent-escaped segments — and
// must send nothing for it, exactly like escapeOperationName does for
// operation names.
func TestPublicUnassignRejectsUnsafeRuntimeNames(t *testing.T) {
	for _, name := range []string{
		"runtimes/../../v1/operations/op-1",
		"/v1beta/runtimes/../../../v1/operations/op-1",
		"runtimes/./r-1",
		"runtimes//r-1",
		"runtimes/r-1?allowMissing=false",
		"runtimes/r-1#frag",
		`runtimes\r-1`,
		"runtimes/%2e%2e/v1/operations/op-1",
		"runtimes/r%2f1",
		// Whitespace-only trims to an empty name. (A genuinely empty name is
		// not hostile: it asks unassignPublic to resolve the runtime from the
		// listing and is a no-op when none matches.)
		"   ",
	} {
		fake := fakecolab.New()
		c := newPublicTestClient(t, fake)
		err := c.unassignPublic(context.Background(), "", name)
		fake.Close()
		if !errors.Is(err, ErrUnexpectedResponse) {
			t.Errorf("unassignPublic(name=%q) error = %v, want ErrUnexpectedResponse", name, err)
		}
		if reqs := fake.Requests(); len(reqs) != 0 {
			t.Errorf("unassignPublic(name=%q) sent %d request(s): %+v", name, len(reqs), reqs)
		}
		if deleted := fake.PublicDeleted(); len(deleted) != 0 {
			t.Errorf("unassignPublic(name=%q) deleted %v", name, deleted)
		}
	}
	// The same rule applies when the name is taken from a bare-id endpoint.
	fake := fakecolab.New()
	defer fake.Close()
	c := newPublicTestClient(t, fake)
	if err := c.UnassignRuntime(context.Background(), "r-1?x=1", ""); !errors.Is(err, ErrUnexpectedResponse) {
		t.Fatalf("UnassignRuntime(endpoint=%q) error = %v, want ErrUnexpectedResponse", "r-1?x=1", err)
	}
	if reqs := fake.Requests(); len(reqs) != 0 {
		t.Fatalf("unsafe endpoint name sent %d request(s): %+v", len(reqs), reqs)
	}
}

// BE-14: validation must not change the wire path of a well-formed name in
// any of the accepted spellings.
func TestRuntimeNamePathKeepsValidNamesUnchanged(t *testing.T) {
	cases := map[string]string{
		"runtimes/r-gone":            "/v1beta/runtimes/r-gone",
		"r-gone":                     "/v1beta/runtimes/r-gone",
		"/v1beta/runtimes/r-gone":    "/v1beta/runtimes/r-gone",
		" runtimes/r-gone ":          "/v1beta/runtimes/r-gone",
		"runtimes/r-1":               "/v1beta/runtimes/r-1",
		"runtimes/r-1.with_dots-abc": "/v1beta/runtimes/r-1.with_dots-abc",
	}
	for in, want := range cases {
		got, err := runtimeNamePath(in)
		if err != nil || got != want {
			t.Errorf("runtimeNamePath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

// BE-16: the proxy token is wrapped as logx.Secret the moment the response
// is decoded, so formatting a decoded runtime never prints it.
func TestDecodedPublicRuntimeTokenIsSecret(t *testing.T) {
	fake := fakecolab.New()
	defer fake.Close()
	fake.SetPublicGetRuntime(fakecolab.Runtime{
		Name: "runtimes/r-1", Endpoint: "m-s-1", URL: "https://r.example",
		Token: "tok-secret-123", Variant: "VARIANT_CPU", Accelerator: "NONE", Shape: "SHAPE_STANDARD",
	}, 0)
	c := newPublicTestClient(t, fake)
	rt, err := c.getRuntimePublic(context.Background(), "r-1")
	if err != nil {
		t.Fatal(err)
	}
	if got := rt.ConnectionInfo.Token.Reveal(); got != "tok-secret-123" {
		t.Fatalf("decoded token = %q; want the wire value", got)
	}
	if formatted := fmt.Sprintf("%+v %v %s", rt, rt.ConnectionInfo, rt.ConnectionInfo.Token); strings.Contains(formatted, "tok-secret-123") {
		t.Fatalf("formatting a decoded runtime printed the proxy token: %s", formatted)
	}
}

// BE-17: CheckAPIAccess reports per-API failures only through its booleans.
// The underlying errors must still reach the debug log so a 401, a network
// failure and an unsupported API can be told apart when diagnosing.
func TestCheckAPIAccessLogsProbeErrorsAtDebug(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	fake := fakecolab.New()
	defer fake.Close()
	fake.SetFault(fakecolab.Fault{PathContains: "/v1beta/runtimes", Status: http.StatusForbidden, Body: "denied"})
	c, err := New(Config{
		Domain: fake.TunURL(), PublicAPI: fake.PublicURL(),
		HTTPClient: fake.Client(), ClientAgent: "colab-go-test", UsePublicAPI: true,
		Logger: logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	pubOK, tunOK, err := c.CheckAPIAccess(context.Background())
	if err != nil || pubOK || !tunOK {
		t.Fatalf("CheckAPIAccess = %v, %v, %v; want false, true, nil", pubOK, tunOK, err)
	}
	out := logs.String()
	if !strings.Contains(out, "colab control-plane API probe failed") || !strings.Contains(out, "public") || !strings.Contains(out, "403") {
		t.Fatalf("debug log does not name the failed probe and its status:\n%s", out)
	}
	if strings.Contains(out, "tunnel") {
		t.Fatalf("a successful probe was logged as failed:\n%s", out)
	}
}

// BE-18: a credential value containing an escaped quote must be redacted in
// full. The previous pattern stopped at the first quote, leaking the tail of
// the value.
func TestRedactBodyHandlesEscapedQuotes(t *testing.T) {
	// In isolation, the field pattern replaces the whole quoted value —
	// escape sequences included — with a quoted marker.
	for in, want := range map[string]string{
		`{"token":"ab\"cd"}`:                       `{"token":"REDACTED"}`,
		`{"access_token":"ab\\\"cd"}`:              `{"access_token":"REDACTED"}`,
		`{"refresh_token":"ab\\cd"}`:               `{"refresh_token":"REDACTED"}`,
		`{"client_secret":"line\nbreak"}`:          `{"client_secret":"REDACTED"}`,
		`{"token":"a\"b","other":"keep"}`:          `{"token":"REDACTED","other":"keep"}`,
		`{"x-goog-colab-token":"ab\"cd"}`:          `{"x-goog-colab-token":"REDACTED"}`,
		`{"x-colab-runtime-proxy-token":"ab\"cd"}`: `{"x-colab-runtime-proxy-token":"REDACTED"}`,
		`{"authorization":"Bearer ab\"cd"}`:        `{"authorization":"REDACTED"}`,
		`{"token":""}`:                             `{"token":"REDACTED"}`,
		`{"TOKEN" : "ab\"cd"}`:                     `{"TOKEN" : "REDACTED"}`,
		`{"token_type":"Bearer","token":"ab\"cd"}`: `{"token_type":"Bearer","token":"REDACTED"}`,
	} {
		if got := jsonTokenField.ReplaceAllString(in, `${1}"REDACTED"`); got != want {
			t.Errorf("jsonTokenField on %s = %s; want %s", in, got, want)
		}
	}
	// Through the full redactBody pipeline no fragment of the value may
	// survive, while neighbouring fields stay intact.
	for _, in := range []string{
		`{"token":"ab\"cd"}`,
		`{"access_token":"ab\\\"cd"}`,
		`{"token":"a\"b","other":"keep"}`,
		`{"x-colab-runtime-proxy-token":"ab\"cd"}`,
	} {
		got := redactBody([]byte(in))
		// Fragments are quote-anchored so they can only match a value, never
		// a key such as "x-colab-runtime-proxy-token".
		for _, leaked := range []string{`"ab`, `cd"`, `b"`, `b,`} {
			if strings.Contains(got, leaked) {
				t.Errorf("redactBody(%s) = %s; leaked %q", in, got, leaked)
			}
		}
		if !strings.Contains(got, "REDACTED") {
			t.Errorf("redactBody(%s) = %s; want a REDACTED marker", in, got)
		}
	}
	if got := redactBody([]byte(`{"token":"a\"b","other":"keep"}`)); !strings.HasSuffix(got, `"other":"keep"}`) {
		t.Errorf("redactBody dropped a neighbouring field: %s", got)
	}
}
