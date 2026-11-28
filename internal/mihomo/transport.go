package mihomo

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// maxCoreRedirects mirrors the app-update chain limit: GitHub release assets
// hop to objects.githubusercontent.com, two hops is the real chain, five is
// slack.
const maxCoreRedirects = 5

// coreTransportHosts is the allowlist every hop of a kernel manifest/archive
// request must land on: the mirror family (shared with coreMirrorPrefixes,
// rebuilt on each call so test injections stay in sync) plus the GitHub
// release hosts. Loopback http is exempted — but only for tests, see
// validateCoreTransportURL.
func coreTransportHosts() []string {
	hosts := make([]string, 0, len(coreMirrorPrefixes)+3)
	for _, prefix := range coreMirrorPrefixes {
		if parsed, err := url.Parse(prefix); err == nil && parsed.Hostname() != "" {
			hosts = append(hosts, strings.ToLower(parsed.Hostname()))
		}
	}
	return append(hosts,
		"github.com",
		"objects.githubusercontent.com",
		"release-assets.githubusercontent.com",
	)
}

// validateCoreTransportURL enforces "https + allowlisted host" on one hop of a
// kernel fetch. Plain http is allowed only on loopback so httptest servers
// keep working; production traffic is https-only. A mirror 302 to an
// arbitrary host (or an http downgrade) stops the request before any bytes
// are fetched — the kernel runs elevated, so the transport lane must not be
// wider than the manifest intended.
func validateCoreTransportURL(u *url.URL) error {
	if u == nil {
		return fmt.Errorf("invalid url")
	}
	hostname := strings.ToLower(u.Hostname())
	loopback := hostname == "127.0.0.1" || hostname == "localhost"
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback) {
		return fmt.Errorf("unsupported url scheme: %s", u.Scheme)
	}
	if !loopback {
		for _, allowed := range coreTransportHosts() {
			if hostname == allowed {
				return nil
			}
		}
		return fmt.Errorf("host not allowed: %s", u.Hostname())
	}
	return nil
}

// coreRedirectGuard extends the transport allowlist across the whole redirect
// chain of a kernel download/manifest fetch. It mirrors redirectGuard in
// cmd/freev6-helper/update.go (kept separate because cmd/ owns the app-update
// list; A2 will unify them when the core manifest gets its signature).
func coreRedirectGuard(request *http.Request, via []*http.Request) error {
	if len(via) >= maxCoreRedirects {
		return fmt.Errorf("too many redirects")
	}
	return validateCoreTransportURL(request.URL)
}
