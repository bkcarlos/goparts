package middleware

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// SecurityHeadersConfig selects response headers. Blank FrameOptions,
// ReferrerPolicy default to "DENY" and "strict-origin-when-cross-origin"; use
// "-" to omit one. X-Content-Type-Options: nosniff is always sent. Optional
// headers are sent only when configured. Handlers may still override them.
type SecurityHeadersConfig struct {
	FrameOptions          string
	ReferrerPolicy        string
	ContentSecurityPolicy string
	PermissionsPolicy     string
	// HSTSMaxAge > 0 adds Strict-Transport-Security. Enable only on HTTPS-only hosts.
	HSTSMaxAge            time.Duration
	HSTSIncludeSubdomains bool
	// Extra headers are set verbatim.
	Extra map[string]string
}

// SecurityHeaders sets common defensive response headers.
func SecurityHeaders(cfg SecurityHeadersConfig) Middleware {
	h := http.Header{}
	h.Set("X-Content-Type-Options", "nosniff")
	pick := func(name, value, def string) {
		switch value {
		case "-":
		case "":
			h.Set(name, def)
		default:
			h.Set(name, value)
		}
	}
	pick("X-Frame-Options", cfg.FrameOptions, "DENY")
	pick("Referrer-Policy", cfg.ReferrerPolicy, "strict-origin-when-cross-origin")
	if cfg.ContentSecurityPolicy != "" {
		h.Set("Content-Security-Policy", cfg.ContentSecurityPolicy)
	}
	if cfg.PermissionsPolicy != "" {
		h.Set("Permissions-Policy", cfg.PermissionsPolicy)
	}
	if cfg.HSTSMaxAge > 0 {
		v := "max-age=" + strconv.FormatInt(int64(cfg.HSTSMaxAge/time.Second), 10)
		if cfg.HSTSIncludeSubdomains {
			v += "; includeSubDomains"
		}
		h.Set("Strict-Transport-Security", v)
	}
	for k, v := range cfg.Extra {
		h.Set(k, v)
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			dst := w.Header()
			for k, v := range h {
				dst[k] = append([]string(nil), v...)
			}
			next.ServeHTTP(w, r)
		})
	}
}

// CSRFConfig tunes SameOriginCSRF.
type CSRFConfig struct {
	// TrustedOrigins are extra allowed origins ("https://admin.example.com").
	TrustedOrigins []string
	// Skip exempts a request, e.g. machine clients under /api/token or webhooks.
	Skip func(*http.Request) bool
	// RejectMissing rejects unsafe requests that carry no Origin, Sec-Fetch-Site
	// or Referer. The default allows them, since browsers always send at least
	// one of these on cross-site writes while CLIs and servers send none.
	RejectMissing bool
}

// SameOriginCSRF rejects state-changing requests (anything but GET, HEAD,
// OPTIONS, TRACE) whose Origin, or else Sec-Fetch-Site, or else Referer does
// not match the request Host or a trusted origin. It does not replace SameSite
// cookies; it is a stateless, token-free second layer. Failures yield 403.
func SameOriginCSRF(cfg CSRFConfig, opts ...Option) Middleware {
	o := newOptions(opts)
	trusted := map[string]struct{}{}
	for _, v := range cfg.TrustedOrigins {
		trusted[strings.ToLower(strings.TrimRight(v, "/"))] = struct{}{}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
				next.ServeHTTP(w, r)
				return
			}
			if cfg.Skip != nil && cfg.Skip(r) {
				next.ServeHTTP(w, r)
				return
			}
			allowed, known := csrfDecision(r, trusted)
			if !known {
				allowed = !cfg.RejectMissing
			}
			if !allowed {
				o.fail(w, r, http.StatusForbidden, "cross-origin request forbidden", ErrOriginForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func csrfDecision(r *http.Request, trusted map[string]struct{}) (allowed, known bool) {
	if origin := r.Header.Get("Origin"); origin != "" {
		return originOK(origin, r.Host, trusted), true
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		return site == "same-origin" || site == "none", true
	}
	if ref := r.Header.Get("Referer"); ref != "" {
		return originOK(ref, r.Host, trusted), true
	}
	return false, false
}

func originOK(raw, host string, trusted map[string]struct{}) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	if strings.EqualFold(u.Host, host) {
		return true
	}
	_, ok := trusted[strings.ToLower(u.Scheme+"://"+u.Host)]
	return ok
}

type clientIPKey struct{}

// ParseTrusted parses CIDRs or bare IPs ("10.0.0.0/8", "::1") for RealIP.
func ParseTrusted(items ...string) ([]netip.Prefix, error) {
	out := make([]netip.Prefix, 0, len(items))
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if p, err := netip.ParsePrefix(item); err == nil {
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(item)
		if err != nil {
			return nil, fmt.Errorf("middleware: invalid trusted proxy %q", item)
		}
		a = a.Unmap()
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out, nil
}

func inPrefixes(a netip.Addr, ps []netip.Prefix) bool {
	for _, p := range ps {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

func peerAddr(remote string) (netip.Addr, bool) {
	if ap, err := netip.ParseAddrPort(remote); err == nil {
		return ap.Addr().Unmap(), true
	}
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, false
	}
	return a.Unmap(), true
}

// RealIP resolves the client address and exposes it through ClientIP. The
// X-Forwarded-For / X-Real-IP headers are honored only when the direct peer is
// inside trusted; otherwise they are ignored, so clients cannot forge their
// address. X-Forwarded-For is walked right to left, skipping trusted proxies.
// r.RemoteAddr is left untouched. Put it outside AccessLog and rate limiters.
func RealIP(trusted []netip.Prefix) Middleware {
	trusted = append([]netip.Prefix(nil), trusted...)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ip := ""
			if peer, ok := peerAddr(r.RemoteAddr); ok {
				ip = peer.String()
				if inPrefixes(peer, trusted) {
					if c, ok := forwardedClient(r, trusted); ok {
						ip = c.String()
					}
				}
			} else {
				ip = r.RemoteAddr
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), clientIPKey{}, ip)))
		})
	}
}

func forwardedClient(r *http.Request, trusted []netip.Prefix) (netip.Addr, bool) {
	var chain []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		chain = append(chain, strings.Split(v, ",")...)
	}
	for i := len(chain) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(chain[i]))
		if err != nil {
			return netip.Addr{}, false
		}
		a = a.Unmap()
		if !inPrefixes(a, trusted) || i == 0 {
			return a, true
		}
	}
	if a, err := netip.ParseAddr(strings.TrimSpace(r.Header.Get("X-Real-IP"))); err == nil {
		return a.Unmap(), true
	}
	return netip.Addr{}, false
}

// ClientIP returns the address resolved by RealIP, or the host part of
// r.RemoteAddr when RealIP did not run. Suitable as a rate-limit key.
func ClientIP(r *http.Request) string {
	if v, ok := r.Context().Value(clientIPKey{}).(string); ok && v != "" {
		return v
	}
	if a, ok := peerAddr(r.RemoteAddr); ok {
		return a.String()
	}
	return r.RemoteAddr
}
