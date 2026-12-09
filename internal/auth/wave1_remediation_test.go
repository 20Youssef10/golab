package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/20Youssef10/golab/internal/logx"
)

// wave1RecordingTransport counts requests that actually pass through the
// provider's token HTTP client. If the oauth2 refresh fell back to
// http.DefaultClient, this counter would stay at zero.
type wave1RecordingTransport struct{ hits *atomic.Int32 }

func (r wave1RecordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.hits.Add(1)
	return http.DefaultTransport.RoundTrip(req)
}

// H-06.1: TokenSource refreshes must use the provider's bounded HTTP client
// (attached via oauth2.HTTPClient ctx), and a rotated refresh_token returned
// by such a refresh must be persisted back to the store.
func TestWave1TokenSourceRefreshPersistsRotatedRefreshToken(t *testing.T) {
	var sawRefresh atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
		}
		sawRefresh.Store(r.Form.Get("refresh_token"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(tokenJSON("fresh-access", "rotated-refresh", 3600, ScopesList())))
	}))
	defer srv.Close()

	cfg, kr, _, _ := testConfig(t, srv.URL, "")
	prov := mustProvider(t, cfg).(*oauth2Provider)
	var hits atomic.Int32
	prov.tokenHTTP = &http.Client{Transport: wave1RecordingTransport{hits: &hits}, Timeout: 5 * time.Second}
	prov.httpTimeout = 5 * time.Second

	conf := &oauth2.Config{
		ClientID:     "test-client",
		ClientSecret: "test-secret",
		Endpoint:     oauth2.Endpoint{TokenURL: srv.URL},
		Scopes:       append([]string(nil), ScopesList()...),
	}
	tok := &oauth2.Token{
		AccessToken:  "expired-access",
		RefreshToken: "old-refresh",
		TokenType:    "Bearer",
		Expiry:       time.Now().Add(-time.Hour),
	}
	old := storedToken{RefreshToken: logx.NewSecret("old-refresh")}
	cc := clientConfig{ClientID: "test-client", TokenURL: srv.URL}
	src := prov.tokenSource(context.Background(), conf, tok, old, append([]string(nil), ScopesList()...), append([]string(nil), ScopesList()...), cc)

	got, err := src.Token()
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if got.AccessToken != "fresh-access" || got.RefreshToken != "rotated-refresh" {
		t.Fatalf("token = %+v", got)
	}
	if sawRefresh.Load() != "old-refresh" {
		t.Fatalf("refresh_token sent = %v", sawRefresh.Load())
	}
	if hits.Load() == 0 {
		t.Fatal("refresh did not use the provider HTTP client (oauth2.HTTPClient ctx not attached)")
	}
	if !strings.Contains(kr.value(), "rotated-refresh") {
		t.Fatalf("rotated refresh token was not persisted: %s", kr.value())
	}
	var out storedToken
	if err := json.Unmarshal([]byte(kr.value()), &out); err != nil {
		t.Fatal(err)
	}
	if out.RefreshToken.Reveal() != "rotated-refresh" {
		t.Fatalf("persisted refresh = %q", out.RefreshToken.Reveal())
	}
	if strings.Contains(kr.value(), "fresh-access") {
		t.Fatalf("S-4: access token persisted: %s", kr.value())
	}
}

// H-06.2: after a keyring probe timeout, ClearToken must skip the remaining
// keyring Get/Delete (bounding total wait) while still clearing the local
// file tier, and must say so clearly.
func TestWave1ClearTokenSkipsKeyringOpsAfterProbeTimeout(t *testing.T) {
	dir := t.TempDir()
	block := make(chan struct{})
	defer close(block)
	kr := &memKeyring{data: map[string]string{}, blockGet: block}
	tokenFile := filepath.Join(dir, OAuthTokenFileName)
	if err := os.WriteFile(tokenFile, []byte(`{"refresh_token":"file-tier"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _, _, _ := testConfig(t, "http://127.0.0.1:1", "")
	cfg.ConfigDir = dir
	cfg.Keyring = kr
	cfg.ProbeTimeout = 30 * time.Millisecond

	start := time.Now()
	_, err := ClearToken(context.Background(), cfg)
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "timed out") {
		t.Fatalf("err = %v; want a clear keyring-timeout message", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("ClearToken took %v; total wait not bounded", elapsed)
	}
	kr.mu.Lock()
	gets, dels := kr.gets, kr.dels
	kr.mu.Unlock()
	if gets != 1 {
		t.Fatalf("keyring gets = %d; want 1 (probe only, remaining ops skipped)", gets)
	}
	if dels != 0 {
		t.Fatalf("keyring deletes = %d; want 0 (skipped after timeout)", dels)
	}
	if _, serr := os.Stat(tokenFile); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("file tier token was not cleared: %v", serr)
	}
}

// H-07 (app.SetStreams): the provider's streams must follow cobra's writers.
func TestWave1OAuth2ProviderSetStreamsRedirects(t *testing.T) {
	cfg, _, _, _ := testConfig(t, "http://127.0.0.1:1", "code-line\n")
	p := mustProvider(t, cfg).(*oauth2Provider)
	var out, errb bytes.Buffer
	p.SetStreams(strings.NewReader("code-line\n"), &out, &errb)
	p.notice("wave1-notice")
	if !strings.Contains(errb.String(), "wave1-notice") {
		t.Fatalf("notice did not reach the new stderr: %q", errb.String())
	}
	line, err := p.stdin.ReadString('\n')
	if err != nil || line != "code-line\n" {
		t.Fatalf("stdin after SetStreams = %q, %v", line, err)
	}
	_ = io.Discard
}

func TestWave1ADCProviderSetStreamsRedirects(t *testing.T) {
	pAny, err := New(Config{Provider: AuthADC, Stderr: io.Discard, Stdout: io.Discard, Stdin: strings.NewReader("")})
	if err != nil {
		t.Fatal(err)
	}
	p := pAny.(*adcProvider)
	var errb bytes.Buffer
	p.SetStreams(strings.NewReader(""), &bytes.Buffer{}, &errb)
	_ = p.fail(errors.New("wave1-probe-failure"), false)
	if !strings.Contains(errb.String(), "gcloud auth application-default login") {
		t.Fatalf("ADC hint did not reach the new stderr: %q", errb.String())
	}
}
