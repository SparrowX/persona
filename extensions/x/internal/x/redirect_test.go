package x

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// The X connector carries credentials on every authenticated request: a
// Bearer or OAuth 1.0a Authorization header for the REST API, and HTTP Basic
// authentication plus the refresh_token form on the confidential OAuth2 token
// exchange. A 3xx answer must be returned to the caller instead of being
// followed, because Go replays request headers (and, for 307/308, the body) on
// the redirect target.

// redirectCloseBody counts how many times a response body is closed.
type redirectCloseBody struct {
	io.ReadCloser
	closes *atomic.Int32
}

func (b *redirectCloseBody) Close() error {
	b.closes.Add(1)
	return b.ReadCloser.Close()
}

// redirectCloseTransport wraps a transport so a test can prove the caller
// closes the body of the 3xx response returned when CheckRedirect answers
// http.ErrUseLastResponse.
type redirectCloseTransport struct {
	base   http.RoundTripper
	opens  atomic.Int32
	closes atomic.Int32
}

func (t *redirectCloseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	t.opens.Add(1)
	resp.Body = &redirectCloseBody{ReadCloser: resp.Body, closes: &t.closes}
	return resp, nil
}

// redirectPair is a source server that bounces every request to a second
// listener on another port. The target records every credential header and
// form body it receives. All shared state is guarded by mu or atomics.
type redirectPair struct {
	status int

	source *httptest.Server
	target *httptest.Server

	sourceHits atomic.Int32
	targetHits atomic.Int32

	mu sync.Mutex

	sourceAuth    string
	sourceBasic   string
	sourceBasicOK bool
	sourceForm    string

	targetAuth []string
	targetForm []string
}

// newRedirectPair starts a redirecting source and an honest target that
// answers every endpoint successfully. The two listeners must use different
// ports, so a followed redirect crosses an authority.
func newRedirectPair(t *testing.T, status int) *redirectPair {
	t.Helper()
	p := &redirectPair{status: status}

	p.target = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.targetHits.Add(1)
		body, _ := io.ReadAll(r.Body)
		p.mu.Lock()
		p.targetAuth = append(p.targetAuth, r.Header.Get("Authorization"))
		p.targetForm = append(p.targetForm, string(body))
		p.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"id":"1234","username":"example","name":"Example"},"access_token":"target-access","refresh_token":"target-refresh","expires_in":7200,"token_type":"bearer"}`)
	}))
	t.Cleanup(p.target.Close)

	p.source = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.sourceHits.Add(1)
		auth := r.Header.Get("Authorization")
		user, pass, basicOK := r.BasicAuth()
		form := ""
		if r.Method == http.MethodPost {
			_ = r.ParseForm()
			form = r.PostForm.Encode()
		}
		p.mu.Lock()
		p.sourceAuth = auth
		p.sourceBasic = user + ":" + pass
		p.sourceBasicOK = basicOK
		p.sourceForm = form
		p.mu.Unlock()

		w.Header().Set("Location", p.target.URL+r.URL.RequestURI())
		w.WriteHeader(p.status)
		_, _ = io.WriteString(w, "redirect")
	}))
	t.Cleanup(p.source.Close)

	if p.source.URL == p.target.URL {
		t.Fatalf("redirect servers must listen on different authorities: %s", p.source.URL)
	}
	return p
}

func (p *redirectPair) sourceSnapshot() (auth, basic string, basicOK bool, form string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sourceAuth, p.sourceBasic, p.sourceBasicOK, p.sourceForm
}

// assertTargetUntouched fails unless the source was called exactly once and
// the redirect target was never contacted or handed a credential/body.
func (p *redirectPair) assertTargetUntouched(t *testing.T) {
	t.Helper()
	if hits := p.sourceHits.Load(); hits != 1 {
		t.Fatalf("source received %d request(s), want exactly 1", hits)
	}
	if hits := p.targetHits.Load(); hits != 0 {
		t.Fatalf("redirect target received %d request(s); redirects must not be followed", hits)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, auth := range p.targetAuth {
		if auth != "" {
			t.Fatalf("redirect target request %d carried Authorization %q", i, auth)
		}
	}
	for i, form := range p.targetForm {
		if form != "" {
			t.Fatalf("redirect target request %d carried body %q", i, form)
		}
	}
}

// attachCloseCounter wraps the connector's transport so opened and closed
// response bodies can be counted. An injected client may leave Transport nil,
// which net/http serves with DefaultTransport.
func attachCloseCounter(c *Connector) *redirectCloseTransport {
	base := c.api.http.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	tr := &redirectCloseTransport{base: base}
	c.api.http.Transport = tr
	return tr
}

const (
	testBearerSecret = "test-bearer-secret-7f3a9c2e"
	testAPIKey       = "test-api-key-1b5d"
	testAPISecret    = "test-api-secret-2d4c"
	testAccessToken  = "1000-test-access-token-6e8f"
	testTokenSecret  = "test-access-token-secret-9a10"
	testClientID     = "test-confidential-client"
	testClientSecret = "test-confidential-secret-4b6d"
	testRefreshToken = "test-refresh-token-3c5e8a"
)

// TestAuthenticatedRequestsDoNotFollowRedirects covers the REST Bearer and
// OAuth 1.0a paths and the confidential OAuth2 token exchange for both 302 and
// 307 bounces. The target is a separate authority that must never be reached;
// the call must fail, the credential must stay on the source request, and the
// 3xx response body must be closed.
func TestAuthenticatedRequestsDoNotFollowRedirects(t *testing.T) {
	statuses := []struct {
		name string
		code int
	}{
		{"302", http.StatusFound},
		{"307", http.StatusTemporaryRedirect},
	}
	for _, status := range statuses {
		t.Run(status.name, func(t *testing.T) {
			t.Run("bearer", func(t *testing.T) {
				pair := newRedirectPair(t, status.code)
				c := New(Settings{AuthMode: "bearer"}, Options{Base: pair.source.URL, Locale: "en"})
				tr := attachCloseCounter(c)

				var user oneUser
				err := c.api.getOnce(t.Context(), Keys{AuthMode: "bearer", BearerToken: testBearerSecret},
					"/2/users/me", nil, &user)
				if err == nil {
					t.Fatal("a 3xx answer must make the authenticated REST call fail")
				}
				if strings.Contains(err.Error(), testBearerSecret) {
					t.Fatalf("error text leaks the bearer token: %v", err)
				}
				auth, _, _, _ := pair.sourceSnapshot()
				if want := "Bearer " + testBearerSecret; auth != want {
					t.Fatalf("source received Authorization %q, want %q", auth, want)
				}
				pair.assertTargetUntouched(t)
				assertRedirectBodyClosed(t, tr)
			})

			t.Run("oauth1", func(t *testing.T) {
				pair := newRedirectPair(t, status.code)
				c := New(Settings{}, Options{Base: pair.source.URL, Locale: "en"})
				tr := attachCloseCounter(c)

				var user oneUser
				err := c.api.getOnce(t.Context(), Keys{
					APIKey: testAPIKey, APISecret: testAPISecret,
					AccessToken: testAccessToken, AccessTokenSecret: testTokenSecret,
				}, "/2/users/me", nil, &user)
				if err == nil {
					t.Fatal("a 3xx answer must make the OAuth 1.0a REST call fail")
				}
				for _, secret := range []string{testAccessToken, testTokenSecret, testAPISecret} {
					if strings.Contains(err.Error(), secret) {
						t.Fatalf("error text leaks an OAuth 1.0a secret: %v", err)
					}
				}
				auth, _, _, _ := pair.sourceSnapshot()
				if !strings.HasPrefix(auth, "OAuth ") {
					t.Fatalf("source Authorization = %q, want an OAuth 1.0a header", auth)
				}
				if !strings.Contains(auth, `oauth_token="`+testAccessToken+`"`) {
					t.Fatalf("source OAuth header does not carry the access token: %q", auth)
				}
				if !strings.Contains(auth, `oauth_consumer_key="`+testAPIKey+`"`) {
					t.Fatalf("source OAuth header does not carry the consumer key: %q", auth)
				}
				pair.assertTargetUntouched(t)
				assertRedirectBodyClosed(t, tr)
			})

			t.Run("oauth2_confidential_exchange", func(t *testing.T) {
				pair := newRedirectPair(t, status.code)
				c := New(Settings{AuthMode: "oauth2_confidential"}, Options{Base: pair.source.URL, Locale: "en"})
				tr := attachCloseCounter(c)

				_, err := c.exchangeOAuth(t.Context(), Keys{
					AuthMode: "oauth2_confidential", ClientID: testClientID, ClientSecret: testClientSecret,
				}, url.Values{
					"grant_type":    {"refresh_token"},
					"refresh_token": {testRefreshToken},
				})
				if err == nil {
					t.Fatal("a 3xx answer must make the token exchange fail")
				}
				for _, secret := range []string{testClientSecret, testRefreshToken} {
					if strings.Contains(err.Error(), secret) {
						t.Fatalf("exchange error text leaks a secret: %v", err)
					}
				}
				_, basic, basicOK, form := pair.sourceSnapshot()
				if !basicOK {
					t.Fatal("source request did not carry HTTP Basic authentication")
				}
				if want := testClientID + ":" + testClientSecret; basic != want {
					t.Fatalf("source Basic auth = %q, want %q", basic, want)
				}
				if !strings.Contains(form, "grant_type=refresh_token") ||
					!strings.Contains(form, "refresh_token="+testRefreshToken) ||
					!strings.Contains(form, "client_id="+testClientID) {
					t.Fatalf("source form missing the refresh grant or client id: %q", form)
				}
				pair.assertTargetUntouched(t)
				assertRedirectBodyClosed(t, tr)
			})
		})
	}
}

// assertRedirectBodyClosed pins that exactly one response was opened (the
// 3xx answer) and its body was closed by the connector.
func assertRedirectBodyClosed(t *testing.T, tr *redirectCloseTransport) {
	t.Helper()
	if opens := tr.opens.Load(); opens != 1 {
		t.Fatalf("transport opened %d response(s), want exactly 1 (the 3xx answer)", opens)
	}
	if closes := tr.closes.Load(); closes != 1 {
		t.Fatalf("response body closed %d time(s), want 1", closes)
	}
}

// TestNoRedirectsPolicy is the unit-level pin on the policy itself.
func TestNoRedirectsPolicy(t *testing.T) {
	err := noRedirects(&http.Request{}, nil)
	if err != http.ErrUseLastResponse {
		t.Fatalf("noRedirects = %v, want http.ErrUseLastResponse", err)
	}
}

// TestGuardRedirectsShallowCopiesCallerClient pins the client boundary for an
// externally injected client: the caller's client is never mutated, the copy
// enforces the policy, and a nil client yields a guarded default.
func TestGuardRedirectsShallowCopiesCallerClient(t *testing.T) {
	if got := guardedHTTPClient(nil); got == nil || got.CheckRedirect == nil {
		t.Fatal("guardedHTTPClient(nil) returned a client without CheckRedirect")
	}

	caller := &http.Client{Timeout: 42}
	guarded := guardedHTTPClient(caller)
	if guarded == caller {
		t.Fatal("guardedHTTPClient reused the caller client; it must shallow-copy it")
	}
	if caller.CheckRedirect != nil {
		t.Fatal("guardedHTTPClient mutated the caller client's CheckRedirect")
	}
	if caller.Timeout != 42 || guarded.Timeout != 42 {
		t.Fatal("shallow copy must preserve Timeout")
	}
	if guarded.CheckRedirect == nil {
		t.Fatal("guarded client has no CheckRedirect")
	}
	if err := guarded.CheckRedirect(&http.Request{}, nil); err != http.ErrUseLastResponse {
		t.Fatalf("guarded CheckRedirect = %v, want http.ErrUseLastResponse", err)
	}

	// A caller policy must not weaken the credential policy: the copy always
	// enforces the no-redirect answer while the caller keeps its own policy.
	custom := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return nil }}
	guardedCustom := guardedHTTPClient(custom)
	if custom.CheckRedirect == nil {
		t.Fatal("caller policy was removed")
	}
	if err := guardedCustom.CheckRedirect(&http.Request{}, nil); err != http.ErrUseLastResponse {
		t.Fatalf("injected custom policy weakened the guard: %v", err)
	}
}

// TestInjectedClientIsCopiedAndGuarded runs the REST call through a
// caller-supplied client and proves the caller's client is left untouched.
func TestInjectedClientIsCopiedAndGuarded(t *testing.T) {
	pair := newRedirectPair(t, http.StatusTemporaryRedirect)
	caller := &http.Client{}
	c := New(Settings{AuthMode: "bearer"}, Options{Base: pair.source.URL, Locale: "en", HTTPClient: caller})
	if c.api.http == caller {
		t.Fatal("New reused the injected client instead of a shallow copy")
	}
	if caller.CheckRedirect != nil {
		t.Fatal("New mutated the injected client's CheckRedirect")
	}
	tr := attachCloseCounter(c)

	var user oneUser
	if err := c.api.getOnce(t.Context(), Keys{AuthMode: "bearer", BearerToken: testBearerSecret},
		"/2/users/me", nil, &user); err == nil {
		t.Fatal("a 307 answer must fail through the injected client")
	}
	pair.assertTargetUntouched(t)
	assertRedirectBodyClosed(t, tr)

	// The caller's own client remains usable with its original (unset) policy.
	if caller.CheckRedirect != nil {
		t.Fatal("caller client policy changed after the request")
	}
}
