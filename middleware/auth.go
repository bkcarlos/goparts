package middleware

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// TokenExtractor pulls a credential out of a request. ok=false means absent.
type TokenExtractor func(r *http.Request) (token string, ok bool)

// BearerToken reads "Authorization: Bearer <token>".
func BearerToken(r *http.Request) (string, bool) {
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return "", false
	}
	return parts[1], true
}

// HeaderToken reads a custom header such as X-API-Key.
func HeaderToken(name string) TokenExtractor {
	return func(r *http.Request) (string, bool) {
		v := strings.TrimSpace(r.Header.Get(name))
		return v, v != ""
	}
}

// CookieToken reads a cookie value such as a session ID.
func CookieToken(name string) TokenExtractor {
	return func(r *http.Request) (string, bool) {
		c, err := r.Cookie(name)
		if err != nil || c.Value == "" {
			return "", false
		}
		return c.Value, true
	}
}

// BearerChallenge builds a WWW-Authenticate value carrying the RFC 9728
// resource_metadata parameter, for use with WithChallenge.
func BearerChallenge(resourceMetadataURL string) string {
	if resourceMetadataURL == "" {
		return "Bearer"
	}
	clean := strings.NewReplacer(`"`, "", `\`, "", "\r", "", "\n", "").Replace(resourceMetadataURL)
	return `Bearer resource_metadata="` + clean + `"`
}

type principalKey[P any] struct{}

// WithPrincipal stores a principal in ctx under the type P. Auth does this
// itself; exposing it helps handler tests.
func WithPrincipal[P any](ctx context.Context, p P) context.Context {
	return context.WithValue(ctx, principalKey[P]{}, p)
}

// Principal returns the authenticated principal of type P stored by Auth.
func Principal[P any](ctx context.Context) (P, bool) {
	p, ok := ctx.Value(principalKey[P]{}).(P)
	return p, ok
}

// Auth authenticates requests with any credential kind. extract defaults to
// BearerToken. verify returns the principal, which handlers read with
// Principal[P]. A missing credential yields 401. A verifier error wrapping
// ErrForbidden yields 403 (valid identity, no permission / disabled account);
// anything else yields 401 unless WithStatusFunc says otherwise. Failures go
// through WithErrorHandler and 401s carry the WWW-Authenticate challenge.
// verify must be safe for concurrent use. A nil verify denies every request.
func Auth[P any](extract TokenExtractor, verify func(context.Context, string) (P, error), opts ...Option) Middleware {
	return authenticate(extract, verify, true, opts)
}

func authenticate[P any](extract TokenExtractor, verify func(context.Context, string) (P, error), store bool, opts []Option) Middleware {
	cfg := newOptions(opts)
	if extract == nil {
		extract = BearerToken
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token, ok := extract(r)
			if !ok {
				cfg.deny(w, r, http.StatusUnauthorized, ErrMissingToken)
				return
			}
			if verify == nil {
				cfg.deny(w, r, http.StatusUnauthorized, ErrUnauthorized)
				return
			}
			p, err := verify(r.Context(), token)
			if err != nil {
				status := http.StatusUnauthorized
				if errors.Is(err, ErrForbidden) {
					status = http.StatusForbidden
				}
				if cfg.statusFor != nil {
					if s := cfg.statusFor(err); s >= 400 && s <= 599 {
						status = s
					}
				}
				cause := err
				switch status {
				case http.StatusUnauthorized:
					if !errors.Is(err, ErrUnauthorized) {
						cause = fmt.Errorf("%w: %w", ErrUnauthorized, err)
					}
				case http.StatusForbidden:
					if !errors.Is(err, ErrForbidden) {
						cause = fmt.Errorf("%w: %w", ErrForbidden, err)
					}
				}
				cfg.deny(w, r, status, cause)
				return
			}
			if store {
				r = r.WithContext(WithPrincipal(r.Context(), p))
			}
			next.ServeHTTP(w, r)
		})
	}
}

func (o *options) deny(w http.ResponseWriter, r *http.Request, status int, cause error) {
	message := http.StatusText(status)
	switch status {
	case http.StatusUnauthorized:
		message = "unauthorized"
		challenge := "Bearer"
		if o.challengeSet {
			challenge = o.challenge
		}
		if challenge != "" {
			w.Header().Set("WWW-Authenticate", challenge)
		}
	case http.StatusForbidden:
		message = "forbidden"
	}
	o.fail(w, r, status, strings.ToLower(message), cause)
}
