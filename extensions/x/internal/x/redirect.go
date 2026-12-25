package x

import "net/http"

// noRedirects is the CheckRedirect policy for every request the connector
// sends. The REST client attaches a Bearer or OAuth 1.0a Authorization header,
// and the confidential OAuth2 token exchange attaches HTTP Basic credentials
// and a form carrying the client's refresh_token. A 3xx answer is therefore
// returned to the caller instead of being followed: Go keeps request headers
// on redirects and replays the body for 307/308, which would hand credentials
// or the refresh grant to the redirect target. The caller owns closing the
// response body (api.go and oauth2.go already defer Close).
func noRedirects(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// guardedHTTPClient returns a client with noRedirects installed without
// mutating a client the caller supplied. The shallow copy shares the
// transport and every other setting; only CheckRedirect is replaced on the
// copy. A nil client yields a guarded default client.
func guardedHTTPClient(c *http.Client) *http.Client {
	if c == nil {
		return &http.Client{CheckRedirect: noRedirects}
	}
	guarded := *c
	guarded.CheckRedirect = noRedirects
	return &guarded
}
