package extension

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"golang.org/x/net/publicsuffix"
)

// BrowserPermission is permissions.browser: the sites browser.run may open, the manifest's contract type. The zero
// value is no declaration; a nil Browser with a browser.run grant is the legacy all-site behavior kept for one
// compatibility release.
type BrowserPermission = wire.BrowserPermission

// validateBrowser holds a browser declaration to exact HTTPS origins and to the browser.run scope that uses it.
func validateBrowser(p *BrowserPermission, hub []string) error {
	if p == nil {
		return nil
	}
	var errs []error
	if !slices.Contains(hub, ScopeBrowserRun) {
		errs = append(errs, errors.New("permissions.browser.sites requires permissions.hub to name browser.run"))
	}
	if len(p.Sites) == 0 {
		errs = append(errs, errors.New("permissions.browser.sites: at least one HTTPS origin is required"))
	}
	if len(p.Sites) > 64 {
		errs = append(errs, errors.New("permissions.browser.sites: at most 64 origins"))
	}
	seen := map[string]bool{}
	for _, raw := range p.Sites {
		origin, err := ParseBrowserOrigin(raw)
		if err != nil {
			errs = append(errs, fmt.Errorf("permissions.browser.sites: %q: %w", raw, err))
			continue
		}
		if seen[origin] {
			errs = append(errs, fmt.Errorf("permissions.browser.sites: %q names the same origin twice", raw))
		}
		seen[origin] = true
	}
	return errors.Join(errs...)
}

// normalizedBrowser is p with its origins canonical, sorted and unique.
func normalizedBrowser(p *BrowserPermission) *BrowserPermission {
	if p == nil {
		return nil
	}
	out := &BrowserPermission{Sites: make([]string, 0, len(p.Sites))}
	for _, raw := range p.Sites {
		origin, err := ParseBrowserOrigin(raw)
		if err != nil {
			continue
		}
		out.Sites = append(out.Sites, origin)
	}
	out.Sites = slices.Compact(slices.Sorted(slices.Values(out.Sites)))
	return out
}

// ParseBrowserOrigin returns the canonical origin of an exact HTTPS origin declaration. It accepts a trailing slash
// and an explicit default port 443; the returned origin has neither. User information, a non-root path, a query, a
// fragment, a wildcard and every scheme other than HTTPS are refused.
func ParseBrowserOrigin(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("an HTTPS origin is required")
	}
	if raw != strings.TrimSpace(raw) {
		return "", errors.New("surrounding whitespace is not allowed")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return "", errors.New("only https origins are allowed")
	}
	if u.User != nil {
		return "", errors.New("user information is not allowed")
	}
	if u.Host == "" {
		return "", errors.New("a host is required")
	}
	if u.Path != "" && u.Path != "/" {
		return "", errors.New("a path is not allowed")
	}
	if strings.ContainsAny(raw, "?#") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return "", errors.New("a query or fragment is not allowed")
	}
	hostname := strings.ToLower(u.Hostname())
	if hostname == "" {
		return "", errors.New("a host is required")
	}
	if strings.Contains(hostname, "*") {
		return "", errors.New("host wildcards are not supported")
	}
	if ip := net.ParseIP(hostname); ip == nil {
		if len(hostname) > 253 || !hostPattern.MatchString(hostname) {
			return "", errors.New("a DNS host or IP address is required")
		}
	} else {
		hostname = strings.ToLower(ip.String())
	}
	port := u.Port()
	if strings.HasSuffix(u.Host, ":") {
		return "", errors.New("a port after ':' is required")
	}
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", errors.New("the port must be between 1 and 65535")
		}
		if n == 443 {
			port = ""
		}
	}
	host := hostname
	if strings.Contains(hostname, ":") {
		host = "[" + hostname + "]"
	}
	if port != "" {
		host = net.JoinHostPort(hostname, port)
	}
	return "https://" + host, nil
}

// BrowserOriginAllowed says whether raw is an HTTPS URL whose exact origin is one of sites.
func BrowserOriginAllowed(raw string, sites []string) bool {
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.User != nil || u.Host == "" {
		return false
	}
	origin, err := ParseBrowserOrigin("https://" + u.Host)
	if err != nil {
		return false
	}
	for _, site := range sites {
		canonical, err := ParseBrowserOrigin(site)
		if err == nil && canonical == origin {
			return true
		}
	}
	return false
}

// FillSiteMatches reports whether origin, an https page's or frame's, is on one of websites (a secret item's, as its
// provider describes them), as 1Password matches an item: the website's host or a subdomain of it ("www." left off
// the website), the same port when the website names one. A website whose host is a public suffix (com, co.uk) or an
// IP address matches only itself. The manager holds a secret fill's page to it, and the node a frame the fill goes
// into (docs/extensions/secret-providers.md "Filling a page in the browser").
func FillSiteMatches(origin string, websites []string) bool {
	page, err := url.Parse(origin)
	if err != nil || page.Scheme != "https" || page.Hostname() == "" {
		return false
	}
	host, port := strings.ToLower(page.Hostname()), page.Port()
	for _, w := range websites {
		w = strings.TrimSpace(w)
		if !strings.Contains(w, "://") {
			w = "https://" + w
		}
		site, err := url.Parse(w)
		if err != nil || (site.Scheme != "https" && site.Scheme != "http") || site.Hostname() == "" {
			continue
		}
		wHost, wPort := strings.ToLower(strings.TrimSuffix(site.Hostname(), ".")), site.Port()
		if wPort != port && (wPort != "" || port != "") {
			continue
		}
		if host == wHost {
			return true
		}
		if net.ParseIP(wHost) != nil {
			continue
		}
		wHost = strings.TrimPrefix(wHost, "www.")
		if host == wHost {
			return true
		}
		if suffix, err := publicsuffix.EffectiveTLDPlusOne(wHost); err != nil || suffix == "" {
			continue // a public suffix itself
		}
		if strings.HasSuffix(host, "."+wHost) {
			return true
		}
	}
	return false
}

// browserCovers says whether p granted at least q's browser site authority.
func (p Permissions) browserCovers(q Permissions) bool {
	qHasRun := slices.Contains(q.Hub, ScopeBrowserRun)
	pHasRun := slices.Contains(p.Hub, ScopeBrowserRun)
	if q.Browser != nil {
		if !pHasRun {
			return false
		}
		if p.Browser == nil {
			return true // a legacy all-site grant covers a narrowed declaration
		}
		for _, site := range normalizedBrowser(q.Browser).Sites {
			if !slices.Contains(normalizedBrowser(p.Browser).Sites, site) {
				return false
			}
		}
		return true
	}
	if !qHasRun {
		return true
	}
	if !pHasRun {
		return false
	}
	// p named sites and q dropped them: q widens back to the legacy all-site grant.
	return p.Browser == nil
}
