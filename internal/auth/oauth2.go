// Portions derived from google-colab-cli, © Google LLC, Apache-2.0; modified.
package auth

import (
	"bufio"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"

	"github.com/20Youssef10/golab/internal/logx"
)

// bundledOAuthConfig is upstream's cloud-SDK installed client (R-02: the
// remote redirect URI is registered to this client id; BYO clients must use
// their own registered redirect).
//
// BE-01: this is Google's PUBLIC "installed application" OAuth client, as
// shipped in the gcloud SDK — its id and secret are published constants, not
// a credential of this project, and an installed-app secret offers no
// confidentiality by design. The "redirect_uris" array inside the JSON is
// Google's registration metadata and is informational only; the redirect
// actually used is RemoteRedirectURI (auth.go), which this client id is
// registered for. Override with -c/<ClientOAuthConfigPath> to use your own.
//
//go:embed oauth_config.json
var bundledOAuthConfig []byte

// canonicalTokenURI is the only token endpoint a release build may use. A
// stored token blob cannot change it (defect 2.6).
const canonicalTokenURI = "https://oauth2.googleapis.com/token"

// canonicalAuthURI is the only consent-page endpoint a release build may
// send a user to. A malicious -c config could otherwise point the consent
// page at a lookalike that harvests the pasted code.
const canonicalAuthURI = "https://accounts.google.com/o/oauth2/auth"

type clientConfig struct {
	ClientID     string
	ClientSecret string
	AuthURL      string
	TokenURL     string
}

type clientConfigFile struct {
	Installed *clientConfigDetails `json:"installed"`
	Web       *clientConfigDetails `json:"web"`
}

type clientConfigDetails struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	AuthURI      string `json:"auth_uri"`
	TokenURI     string `json:"token_uri"`
}

// storedToken is the on-disk/keyring payload. Security decision (AUDIT-02
// S-4, AGENTS.md "store the refresh token only"): only the refresh token and
// the metadata needed to mint a new access token are persisted. The
// short-lived access token and the OAuth client secret are in-memory only —
// a stolen token file must not grant immediate data-plane access, and the
// bundled public client's secret is not ours to duplicate on disk. If no
// valid access token is available, one is minted from the refresh token at
// startup (one bounded HTTP exchange per process). The `json:"-"` fields stay
// in the Go struct for the one-time legacy import and for in-memory use only.
type storedToken struct {
	AccessToken  logx.Secret `json:"-"`
	RefreshToken logx.Secret `json:"refresh_token,omitempty"`
	TokenType    string      `json:"token_type,omitempty"`
	Expiry       time.Time   `json:"expiry,omitempty"`
	Scopes       []string    `json:"scopes,omitempty"`
	// RequestedScopes records what --scopes asked for at sign-in, separately
	// from the granted set above. A change here forces fresh consent; the
	// granted set stays authoritative for refresh so partial consent survives.
	// Tokens saved before --scopes existed leave it empty (= the full set).
	RequestedScopes []string `json:"requested_scopes,omitempty"`
	// ClientID and TokenURI are legacy metadata for compatibility with files
	// written by earlier versions and Python's token.json. They are NEVER
	// consulted when building the OAuth config: the client config (embedded
	// unless -c is given) is the only source of client identity and endpoint.
	ClientID     string      `json:"client_id,omitempty"`
	ClientSecret logx.Secret `json:"-"`
	TokenURI     string      `json:"token_uri,omitempty"`
}

// decodeStored also accepts Python google.oauth2.credentials' "token" field
// and older golab files that carried an access_token/client_secret. Those
// values are honoured in memory for this process (one-time legacy import) but
// are never written back by save().
func decodeStored(data []byte) (storedToken, error) {
	var s storedToken
	if err := json.Unmarshal(data, &s); err != nil {
		return storedToken{}, err
	}
	var legacy struct {
		Token        string `json:"token"`
		AccessToken  string `json:"access_token"`
		ClientSecret string `json:"client_secret"`
	}
	if err := json.Unmarshal(data, &legacy); err == nil {
		if s.AccessToken.Reveal() == "" {
			if legacy.AccessToken != "" {
				s.AccessToken = logx.NewSecret(legacy.AccessToken)
			} else if legacy.Token != "" {
				s.AccessToken = logx.NewSecret(legacy.Token)
			}
		}
		if s.ClientSecret.Reveal() == "" && legacy.ClientSecret != "" {
			s.ClientSecret = logx.NewSecret(legacy.ClientSecret)
		}
	}
	return s, nil
}

func tokenFromStored(s storedToken) *oauth2.Token {
	return &oauth2.Token{
		AccessToken:  s.AccessToken.Reveal(),
		RefreshToken: s.RefreshToken.Reveal(),
		TokenType:    s.TokenType,
		Expiry:       s.Expiry,
	}
}

type oauth2Provider struct {
	cfg    Config
	store  TokenStore
	logger *slog.Logger
	stderr io.Writer
	stdout io.Writer
	prompt io.Writer // where the "Enter the authorization code:" prompt goes
	// promptSeparate records that Config.PromptWriter was explicitly set
	// (structured-output callers): SetStreams then keeps the prompt on
	// stderr instead of following stdout.
	promptSeparate bool
	stdin          *bufio.Reader
	tokenHTTP      *http.Client
	httpTimeout    time.Duration
	scopeMode      ScopeMode
}

// loadClientConfig reads -c, then ~/.colab-cli-oauth-config.json, then the
// bundled cloud-SDK client (upstream test_get_credentials_fallback_config).
func (p *oauth2Provider) loadClientConfig() (clientConfig, error) {
	path := p.cfg.ClientOAuthConfigPath
	if path == "" {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, ".colab-cli-oauth-config.json")
		}
	}
	var data []byte
	if path != "" {
		b, err := os.ReadFile(path)
		switch {
		case err == nil:
			data = b
		case errors.Is(err, os.ErrNotExist):
			// Fall through to the embedded config.
		default:
			return clientConfig{}, safeWrap("oauth2: reading client config", err)
		}
	}
	if data == nil {
		data = bundledOAuthConfig
	}
	var file clientConfigFile
	if err := json.Unmarshal(data, &file); err != nil {
		return clientConfig{}, safeWrap("oauth2: parsing client config", err)
	}
	details := file.Installed
	if details == nil {
		details = file.Web
	}
	if details == nil || details.ClientID == "" || details.TokenURI == "" {
		return clientConfig{}, fmt.Errorf("%w: no installed/web client_id and token_uri in %q", ErrNoClientConfig, path)
	}
	if !allowedTokenURI(details.TokenURI) {
		return clientConfig{}, fmt.Errorf("%w: token URI must be %q (loopback only in tests)", ErrInsecureTokenURI, canonicalTokenURI)
	}
	authURI := details.AuthURI
	if authURI == "" {
		authURI = canonicalAuthURI
	}
	if !allowedAuthURI(authURI) {
		return clientConfig{}, fmt.Errorf("%w: auth URI must be %q", ErrInsecureTokenURI, canonicalAuthURI)
	}
	return clientConfig{
		ClientID:     details.ClientID,
		ClientSecret: details.ClientSecret,
		AuthURL:      authURI,
		TokenURL:     details.TokenURI,
	}, nil
}

// allowedTokenURI pins the token endpoint to Google's published URL. The only
// exception is a loopback HTTP server in the Go test binary (httptest fakes);
// a release build has no "test.v" flag and cannot be redirected to any other
// host — HTTPS or plaintext. Compare the pinned URL literally so lookalikes
// (extra path, port, userinfo, query) cannot slip through.
func allowedTokenURI(raw string) bool { return allowedCanonicalURI(raw, canonicalTokenURI) }

// allowedAuthURI pins the consent page to Google's published URL under the
// same rules as allowedTokenURI (a lookalike consent page is a phishing
// vector exactly like a lookalike token endpoint).
func allowedAuthURI(raw string) bool { return allowedCanonicalURI(raw, canonicalAuthURI) }

// allowedCanonicalURI is the shared pin: exact match against canonical, else
// a loopback-only plaintext HTTP URL accepted only in the test binary. The
// "test.v" gate is intentionally read from the real flag set rather than an
// overridable seam: nothing in a release build may widen the exception.
// BE-06: previously duplicated verbatim by allowedTokenURI/allowedAuthURI.
func allowedCanonicalURI(raw, canonical string) bool {
	if raw == canonical {
		return true
	}
	if flag.CommandLine.Lookup("test.v") == nil {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "http") {
		return false
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return false
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return strings.EqualFold(host, "localhost")
}

// HTTPClient resolves a cached token, refreshes it when needed (otherwise
// running the remote consent flow), and returns a bearer-authenticated client.
func (p *oauth2Provider) HTTPClient(ctx context.Context, scopes []string) (*http.Client, error) {
	if len(scopes) == 0 {
		// --scopes (carried in Config.ScopeMode) drives the default request.
		scopes = p.scopeMode.Scopes()
	}
	cc, err := p.loadClientConfig()
	if err != nil {
		return nil, err
	}
	conf := &oauth2.Config{
		ClientID:     cc.ClientID,
		ClientSecret: cc.ClientSecret,
		Endpoint:     oauth2.Endpoint{AuthURL: cc.AuthURL, TokenURL: cc.TokenURL},
		RedirectURL:  RemoteRedirectURI,
		Scopes:       append([]string(nil), scopes...),
	}

	raw, loadErr := p.store.Load()
	var s storedToken
	if loadErr == nil {
		s, loadErr = decodeStored(raw)
		if loadErr != nil {
			p.notice("Could not read the cached OAuth token; signing in again.")
		}
	}
	if loadErr != nil {
		if imported, ierr := p.importLegacy(); ierr == nil && imported != nil {
			s = *imported
			loadErr = nil
		}
	}
	// Security (defect 2.6): the stored blob is opaque credential material,
	// not configuration. A planted blob must not be able to redirect the
	// refresh exchange or change the OAuth client identity. Client ID, secret
	// and token endpoint all stay as loaded from the client config above;
	// neither value is ever logged. A legacy token minted under another
	// client simply triggers a fresh consent flow when refresh fails.

	var tok *oauth2.Token
	var granted []string
	// Issue #71: a token minted under a different --scopes mode must never be
	// reused or refreshed — that would silently keep a broader grant (full→
	// minimal) or hand back a grant missing the newly requested scopes
	// (minimal→full). Force the remote consent flow instead. Pre-flag tokens
	// carry no requested set and are treated as full for compatibility.
	modeChanged := false
	if loadErr == nil {
		storedRequested := s.RequestedScopes
		if len(storedRequested) == 0 {
			// Pre-flag tokens are treated as the full set. ScopesList()
			// (not the unexported var, which the scopes parameter of
			// this method shadows) names that set here.
			storedRequested = ScopesList()
		}
		if !sameScopeSet(storedRequested, scopes) {
			modeChanged = true
			p.notice("OAuth scope set changed to " + scopeModeLabel(scopes) +
				"; fresh consent is required.")
		}
	}
	if loadErr == nil && !modeChanged {
		tok = tokenFromStored(s)
		granted = append([]string(nil), s.Scopes...)
		if len(granted) == 0 {
			granted = append([]string(nil), scopes...)
		}
		if !tok.Valid() {
			if tok.RefreshToken == "" {
				tok = nil
			} else {
				refreshed, refreshedScopes, rerr := p.refresh(ctx, conf, tok, granted)
				if rerr != nil {
					p.notice("Cached OAuth token could not be refreshed; signing in again.")
					tok = nil
				} else {
					tok, granted = refreshed, refreshedScopes
					p.save(s, tok, granted, scopes, cc)
				}
			}
		}
	}
	if tok == nil || !tok.Valid() {
		tok, granted, err = p.runRemoteFlow(ctx, conf)
		if err != nil {
			return nil, err
		}
		p.save(s, tok, granted, scopes, cc)
	}

	conf.Scopes = granted
	return authenticatedClient(ctx, p.tokenSource(ctx, conf, tok, s, granted, scopes, cc), p.httpTimeout), nil
}

// refreshHTTPClient returns the bounded client used for background token
// refreshes performed by the oauth2 library on behalf of a TokenSource
// (long after HTTPClient has returned). It clones the provider's
// token-exchange client — preserving any injected transport — and applies
// the provider's per-request HTTP timeout, instead of letting the library
// fall back to http.DefaultClient (unbounded Timeout).
func (p *oauth2Provider) refreshHTTPClient() *http.Client {
	client := &http.Client{Transport: newBaseTransport(), Timeout: p.httpTimeout}
	if p.tokenHTTP != nil {
		clone := *p.tokenHTTP
		if p.httpTimeout > 0 {
			clone.Timeout = p.httpTimeout
		}
		client = &clone
	}
	return client
}

// tokenSource builds the TokenSource handed to authenticatedClient. Two
// things the bare conf.TokenSource(ctx, tok) got wrong (H-06):
//
//  1. The refresh HTTP client: oauth2.TokenSource refreshes use the client
//     found in ctx under oauth2.HTTPClient, falling back to
//     http.DefaultClient. We attach the bounded refresh client explicitly.
//  2. Rotated refresh tokens: Google may return a NEW refresh_token on
//     refresh; the bare reuse source would keep it only in memory and the
//     next process would present the stale (possibly revoked) one. The
//     wrapper persists a changed refresh token via the same save() path
//     (refresh token + metadata only, S-4) exactly once per rotation.
func (p *oauth2Provider) tokenSource(ctx context.Context, conf *oauth2.Config, tok *oauth2.Token, old storedToken, granted, requested []string, cc clientConfig) oauth2.TokenSource {
	rctx := context.WithValue(ctx, oauth2.HTTPClient, p.refreshHTTPClient())
	return &persistingTokenSource{
		src:         conf.TokenSource(rctx, tok),
		p:           p,
		old:         old,
		granted:     append([]string(nil), granted...),
		requested:   append([]string(nil), requested...),
		cc:          cc,
		lastRefresh: tok.RefreshToken,
	}
}

// persistingTokenSource wraps an oauth2.TokenSource and persists rotated
// refresh tokens as they appear. Token() is safe for concurrent use (the
// oauth2 transport may call it from many goroutines).
type persistingTokenSource struct {
	mu          sync.Mutex
	src         oauth2.TokenSource
	p           *oauth2Provider
	old         storedToken
	granted     []string
	requested   []string
	cc          clientConfig
	lastRefresh string
}

func (t *persistingTokenSource) Token() (*oauth2.Token, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tok, err := t.src.Token()
	if err != nil || tok == nil {
		return tok, err
	}
	if tok.RefreshToken != "" && tok.RefreshToken != t.lastRefresh {
		t.p.save(t.old, tok, t.granted, t.requested, t.cc)
		t.lastRefresh = tok.RefreshToken
	}
	return tok, nil
}

func (p *oauth2Provider) refresh(ctx context.Context, conf *oauth2.Config, tok *oauth2.Token, granted []string) (*oauth2.Token, []string, error) {
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {tok.RefreshToken},
		"client_id":     {conf.ClientID},
		"scope":         {strings.Join(granted, " ")},
	}
	if conf.ClientSecret != "" {
		form.Set("client_secret", conf.ClientSecret)
	}
	refreshed, scope, err := p.postToken(ctx, conf.Endpoint.TokenURL, form, "refresh")
	if err != nil {
		return nil, nil, err
	}
	if refreshed.RefreshToken == "" {
		refreshed.RefreshToken = tok.RefreshToken
	}
	return refreshed, grantedScopes(scope, granted), nil
}

// runRemoteFlow implements the upstream copy-paste flow (no localhost server,
// no blocked OOB redirect). The URL goes to stderr, the prompt to stdout, and
// the code is read from injectable stdin. Neither code nor verifier is logged.
//
// BE-07 (known limitation of the manual flow): the OAuth `state` parameter is
// generated and embedded in the URL, but a bare authorization code pasted at
// the prompt carries no state to compare it with, so CSRF protection relies on
// the PKCE verifier (bound to this process) rather than on state. Users who
// paste the full redirect URL get no additional check today.
func (p *oauth2Provider) runRemoteFlow(ctx context.Context, conf *oauth2.Config) (*oauth2.Token, []string, error) {
	verifier, err := randomOpaque(32)
	if err != nil {
		return nil, nil, safeWrap("oauth2: generating PKCE verifier", err)
	}
	state, err := randomOpaque(16)
	if err != nil {
		return nil, nil, safeWrap("oauth2: generating state", err)
	}
	authURL := conf.AuthCodeURL(state,
		oauth2.SetAuthURLParam("prompt", "consent"),
		oauth2.SetAuthURLParam("token_usage", "remote"),
		oauth2.AccessTypeOffline,
		oauth2.S256ChallengeOption(verifier),
	)
	fmt.Fprintln(p.stderr)
	fmt.Fprintln(p.stderr, "To authorize golab, visit this URL in any browser:")
	fmt.Fprintln(p.stderr)
	fmt.Fprintln(p.stderr, "  "+authURL)
	fmt.Fprintln(p.stderr)
	fmt.Fprintln(p.stderr, "After approving, Google will display an authorization code.")

	fmt.Fprint(p.prompt, "Enter the authorization code: ")
	line, readErr := p.stdin.ReadString('\n')
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return nil, nil, safeWrap("oauth2: reading authorization code", readErr)
	}
	code := strings.TrimSpace(line)
	if code == "" {
		return nil, nil, ErrNoAuthCode
	}

	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {RemoteRedirectURI},
		"client_id":     {conf.ClientID},
		"code_verifier": {verifier},
	}
	if conf.ClientSecret != "" {
		form.Set("client_secret", conf.ClientSecret)
	}
	tok, scope, err := p.postToken(ctx, conf.Endpoint.TokenURL, form, "exchange")
	if err != nil {
		return nil, nil, err
	}
	return tok, grantedScopes(scope, conf.Scopes), nil
}

// postToken performs a bounded token request. Response bodies are never
// included in errors: an endpoint may echo the code or client_secret.
func (p *oauth2Provider) postToken(ctx context.Context, tokenURI string, form url.Values, operation string) (*oauth2.Token, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, "", safeWrap("oauth2: "+operation+" request", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := p.tokenHTTP.Do(req)
	if err != nil {
		return nil, "", safeWrap("oauth2: "+operation+" request failed", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, "", &TokenExchangeError{Operation: operation, StatusCode: resp.StatusCode}
	}
	var payload struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Scope        string `json:"scope"`
		TokenType    string `json:"token_type"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return nil, "", &TokenExchangeError{Operation: operation, StatusCode: resp.StatusCode}
	}
	if payload.AccessToken == "" {
		return nil, "", &TokenExchangeError{Operation: operation, StatusCode: resp.StatusCode}
	}
	tok := &oauth2.Token{
		AccessToken:  payload.AccessToken,
		RefreshToken: payload.RefreshToken,
		TokenType:    payload.TokenType,
	}
	if tok.TokenType == "" {
		tok.TokenType = "Bearer"
	}
	if payload.ExpiresIn > 0 {
		tok.Expiry = time.Now().Add(time.Duration(payload.ExpiresIn) * time.Second)
	}
	return tok, payload.Scope, nil
}

func grantedScopes(scope string, fallback []string) []string {
	if fields := strings.Fields(scope); len(fields) > 0 {
		return fields
	}
	return append([]string(nil), fallback...)
}

// sameScopeSet compares two scope sets order-insensitively. Both arguments
// come from our own constants (or a token response we persisted), so treating
// them as sets is enough and avoids false positives from ordering changes.
func sameScopeSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	set := make(map[string]struct{}, len(a))
	for _, s := range a {
		set[s] = struct{}{}
	}
	if len(set) != len(a) {
		return false
	}
	for _, s := range b {
		if _, ok := set[s]; !ok {
			return false
		}
	}
	return true
}

// scopeModeLabel describes a scope set for the re-consent notice. It derives
// from the set itself so the message is accurate even when a caller overrides
// Config.ScopeMode by passing scopes explicitly.
func scopeModeLabel(scopes []string) string {
	if sameScopeSet(scopes, minimalScopes) {
		return string(ScopeModeMinimal)
	}
	return string(ScopeModeFull)
}

func (p *oauth2Provider) save(old storedToken, tok *oauth2.Token, granted, requested []string, cc clientConfig) {
	refresh := tok.RefreshToken
	if refresh == "" {
		refresh = old.RefreshToken.Reveal()
	}
	// S-4: persist refresh token + metadata only. The access token and client
	// secret deliberately use json:"-" and never reach the token file/keyring.
	out := storedToken{
		RefreshToken:    logx.NewSecret(refresh),
		TokenType:       tok.TokenType,
		Expiry:          tok.Expiry,
		Scopes:          append([]string(nil), granted...),
		RequestedScopes: append([]string(nil), requested...),
		ClientID:        cc.ClientID,
		TokenURI:        cc.TokenURL,
	}
	data, err := json.Marshal(out)
	if err != nil {
		// BE-05: never fail silently — a storedToken cannot legitimately fail
		// to marshal, so reaching here means the token was NOT persisted and
		// the user must be told rather than discover it on the next command.
		p.notice(fmt.Sprintf("Could not encode the OAuth token; you may be asked to sign in again: %v", err))
		return
	}
	if err := p.store.Save(data); err != nil {
		p.notice("Could not save the OAuth token; you may be asked to sign in again. Use --auth=adc to avoid token storage.")
	}
}

// importLegacy performs the one-time migration of Python's token.json. A
// corrupt file holds nothing worth keeping and is removed; a usable file is
// deleted only after a successful write to the new store.
//
// P1-1: only the default account owns the legacy file. A named account
// must never import it (silently inheriting the default identity) or
// delete it (destroying the default account's one-time migration source),
// so the same predicate that guards legacy clearing gates import here.
//
// BE-02: only a refresh token is worth persisting — AccessToken is json:"-"
// (S-4: short-lived secrets never reach the store). A legacy file holding
// just an access token therefore migrates to an empty, token-less blob; it
// is left untouched instead of being overwritten into the store and then
// deleted, which silently signed the user out of their only credential.
// The next sign-in simply replaces it; `golab logout` still removes it.
func (p *oauth2Provider) importLegacy() (*storedToken, error) {
	if !p.clearsLegacyToken() {
		return nil, nil
	}
	path := filepath.Join(p.cfg.ConfigDir, LegacyTokenFileName)
	// Use the same symlink/FIFO/TOCTOU refusal as the token store: a planted
	// token.json must not inject credential material into the new store.
	data, err := readPrivateFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s, err := decodeStored(data)
	if err != nil || (s.AccessToken.Reveal() == "" && s.RefreshToken.Reveal() == "") {
		_ = os.Remove(path)
		return nil, ErrLegacyToken
	}
	if s.RefreshToken.Reveal() == "" {
		p.notice("Legacy token.json holds only an access token, which cannot be migrated; it was left in place. Sign in again to refresh credentials (golab logout removes the file).")
		return nil, ErrLegacyToken
	}
	canonical, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	if err := p.store.Save(canonical); err != nil {
		return &s, err // keep the only copy
	}
	_ = os.Remove(path)
	return &s, nil
}

func (p *oauth2Provider) notice(msg string) {
	fmt.Fprintln(p.stderr, "[colab] "+msg)
	if p.logger != nil {
		p.logger.Debug("oauth2: " + msg)
	}
}

func randomOpaque(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
