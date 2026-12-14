package authutil

import (
	"errors"
	"net/url"
	"strings"
)

// ErrUnsafeRedirect is returned by ValidateRedirect for any rejected target.
var ErrUnsafeRedirect = errors.New("authutil: unsafe redirect target")

// ValidateRedirect checks a post-login/logout redirect target taken from user
// input (query parameter, form field) and returns the value to redirect to.
//
// Accepted:
//   - same-site paths: begin with a single "/", e.g. "/dashboard?tab=1#x";
//   - absolute http(s) URLs whose host is in allowedHosts. An entry is an exact
//     host[:port] or "*.example.com" which matches subdomains at a label
//     boundary (not "example.com" itself and not "evilexample.com").
//
// Rejected: empty or whitespace-padded values, control characters (browsers
// strip tab/CR/LF, so "/\t/evil.com" would become "//evil.com"), backslashes
// (browsers treat "\" as "/"), protocol-relative "//host", non-http(s) schemes
// such as javascript: and data:, userinfo ("https://good.com@evil.com"), and
// hosts not on the allow list. Matching is case-insensitive and based on the
// parsed host, never on string prefixes or suffixes.
func ValidateRedirect(target string, allowedHosts ...string) (string, error) {
	if target == "" || strings.TrimSpace(target) != target || len(target) > 2048 {
		return "", ErrUnsafeRedirect
	}
	for i := 0; i < len(target); i++ {
		if c := target[i]; c < 0x20 || c == 0x7f || c == '\\' {
			return "", ErrUnsafeRedirect
		}
	}
	u, err := url.Parse(target)
	if err != nil {
		return "", ErrUnsafeRedirect
	}
	if u.Scheme == "" && u.Host == "" {
		// A relative reference: must be an absolute path and not "//" or "/\".
		if !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") || strings.HasPrefix(u.Path, "//") {
			return "", ErrUnsafeRedirect
		}
		// Encoded leading slashes/backslashes ("/%2Fevil.com", "/%5Cevil.com") are
		// refused as well: some servers and proxies decode before redirecting.
		if p := strings.ToLower(u.EscapedPath()); strings.HasPrefix(p, "/%5c") || strings.HasPrefix(p, "/%2f") {
			return "", ErrUnsafeRedirect
		}
		return target, nil
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "https" && scheme != "http") || u.Host == "" || u.User != nil || u.Opaque != "" {
		return "", ErrUnsafeRedirect
	}
	host := strings.ToLower(u.Host)
	for _, allowed := range allowedHosts {
		if hostAllowed(host, strings.ToLower(strings.TrimSpace(allowed))) {
			return target, nil
		}
	}
	return "", ErrUnsafeRedirect
}

func hostAllowed(host, allowed string) bool {
	if allowed == "" {
		return false
	}
	if rest, ok := strings.CutPrefix(allowed, "*."); ok {
		if rest == "" || strings.ContainsAny(rest, "*/") {
			return false
		}
		hostname, port := splitPort(host)
		allowedName, allowedPort := splitPort(rest)
		if allowedPort != "" && allowedPort != port {
			return false
		}
		return strings.HasSuffix(hostname, "."+allowedName) && len(hostname) > len(allowedName)+1
	}
	return host == allowed
}

func splitPort(h string) (name, port string) {
	if strings.HasPrefix(h, "[") { // IPv6 literal: never matches wildcards sensibly
		return h, ""
	}
	if i := strings.LastIndexByte(h, ':'); i >= 0 {
		return h[:i], h[i+1:]
	}
	return h, ""
}

// SafeRedirect returns target when ValidateRedirect accepts it, otherwise
// fallback (typically "/"), so callers cannot forget the failure branch.
func SafeRedirect(target, fallback string, allowedHosts ...string) string {
	if v, err := ValidateRedirect(target, allowedHosts...); err == nil {
		return v
	}
	return fallback
}
