// Package middleware supplies composable standard net/http handlers.
package middleware

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Middleware is a type alias, so chi/net-http style routers accept it directly
// (r.Use(middleware.RequestID(false))) and plain func values interchange freely.
type Middleware = func(http.Handler) http.Handler

func Chain(h http.Handler, m ...Middleware) http.Handler {
	for i := len(m) - 1; i >= 0; i-- {
		h = m[i](h)
	}
	return h
}

type requestIDKey struct{}

func ID(ctx context.Context) string { s, _ := ctx.Value(requestIDKey{}).(string); return s }

var validID = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,128}$`)

// RequestID ignores untrusted incoming IDs unless trustIncoming is explicitly true.
func RequestID(trustIncoming bool) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := r.Header.Get("X-Request-Id")
			if !trustIncoming || !validID.MatchString(id) {
				var b [16]byte
				if _, err := rand.Read(b[:]); err != nil {
					http.Error(w, "request ID unavailable", 500)
					return
				}
				id = hex.EncodeToString(b[:])
			}
			w.Header().Set("X-Request-Id", id)
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestIDKey{}, id)))
		})
	}
}

type AccessEvent struct {
	Method, Path, RequestID string
	Status                  int
	Bytes                   int64
	Duration                time.Duration
	// RemoteAddr is ClientIP(r): the RealIP result when that middleware ran
	// outside AccessLog, otherwise the host part of r.RemoteAddr.
	RemoteAddr string
}
type recorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *recorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *recorder) FlushError() error {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}
func (w *recorder) Flush() { _ = w.FlushError() }
func (w *recorder) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	if status >= 100 && status < 200 && status != 101 {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}
func (w *recorder) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(200)
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

// AccessLog logs every request at Info. It is AccessLogWith with only Logger
// and Observer set. See AccessLogWith for level control and skipping.
func AccessLog(logger *slog.Logger, observer func(AccessEvent)) Middleware {
	return AccessLogWith(AccessLogConfig{Logger: logger, Observer: observer})
}

// AccessLogConfig tunes AccessLogWith. All fields are optional and every
// callback must be safe for concurrent use.
type AccessLogConfig struct {
	Logger *slog.Logger
	// Observer receives each event without request access.
	Observer func(AccessEvent)
	// ObserverRequest also receives the request (context, headers, ...).
	ObserverRequest func(*http.Request, AccessEvent)
	// LevelFor picks the log level per request and final status; nil means Info.
	// Use it to demote health/verify endpoints to Debug, e.g. with LevelByPath.
	LevelFor func(r *http.Request, status int) slog.Level
	// Skip suppresses both the log line and the observers for a request.
	Skip func(*http.Request) bool
}

// LevelByPath returns a LevelFor that maps exact URL paths to levels and uses
// def for the rest. Failures (status >= 500) are never demoted below Warn.
func LevelByPath(def slog.Level, overrides map[string]slog.Level) func(*http.Request, int) slog.Level {
	snapshot := make(map[string]slog.Level, len(overrides))
	for k, v := range overrides {
		snapshot[k] = v
	}
	return func(r *http.Request, status int) slog.Level {
		level := def
		if v, ok := snapshot[r.URL.Path]; ok {
			level = v
		}
		if status >= 500 && level < slog.LevelWarn {
			level = slog.LevelWarn
		}
		return level
	}
}

// AccessLogWith never logs queries, headers or bodies. ResponseController can
// reach Flush/Hijack through Unwrap. Place RealIP and RequestID outside it so
// the event carries the resolved client address and request ID.
func AccessLogWith(cfg AccessLogConfig) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if cfg.Skip != nil && cfg.Skip(r) {
				next.ServeHTTP(w, r)
				return
			}
			start := time.Now()
			rw := &recorder{ResponseWriter: w}
			defer func() {
				status := rw.status
				if status == 0 {
					status = 200
				}
				e := AccessEvent{Method: r.Method, Path: r.URL.Path, RequestID: ID(r.Context()), Status: status, Bytes: rw.bytes, Duration: time.Since(start), RemoteAddr: ClientIP(r)}
				if cfg.Observer != nil {
					cfg.Observer(e)
				}
				if cfg.ObserverRequest != nil {
					cfg.ObserverRequest(r, e)
				}
				if cfg.Logger != nil {
					level := slog.LevelInfo
					if cfg.LevelFor != nil {
						level = cfg.LevelFor(r, status)
					}
					cfg.Logger.Log(r.Context(), level, "http_request", "method", e.Method, "path", e.Path, "request_id", e.RequestID, "status", e.Status, "bytes", e.Bytes, "duration", e.Duration, "remote_addr", e.RemoteAddr)
				}
			}()
			next.ServeHTTP(rw, r)
		})
	}
}

// Recover converts handler panics into a 500 response (unless the response was
// already started) after calling onPanic. http.ErrAbortHandler is re-panicked.
// Use WithErrorHandler to render a custom body.
func Recover(onPanic func(context.Context, any), opts ...Option) Middleware {
	cfg := newOptions(opts)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tw := &trackWriter{ResponseWriter: w}
			defer func() {
				if p := recover(); p != nil {
					if p == http.ErrAbortHandler {
						panic(p)
					}
					if onPanic != nil {
						onPanic(r.Context(), p)
					}
					if tw.wrote {
						return
					}
					cfg.fail(w, r, http.StatusInternalServerError, "internal server error", ErrPanic)
				}
			}()
			next.ServeHTTP(tw, r)
		})
	}
}

// Timeout uses net/http's buffered TimeoutHandler; it is not for SSE/WebSockets.
func Timeout(d time.Duration) Middleware {
	return func(next http.Handler) http.Handler { return http.TimeoutHandler(next, d, "request timed out") }
}

// BodyLimit rejects declared oversize bodies with 413 and caps streamed bodies
// via http.MaxBytesReader. Use WithErrorHandler to render the 413 as JSON.
func BodyLimit(bytes int64, opts ...Option) Middleware {
	cfg := newOptions(opts)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if bytes < 0 {
				cfg.fail(w, r, http.StatusInternalServerError, "invalid body limit", ErrInvalidConfig)
				return
			}
			if r.ContentLength > bytes {
				cfg.fail(w, r, http.StatusRequestEntityTooLarge, "request too large", ErrBodyTooLarge)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, bytes)
			next.ServeHTTP(w, r)
		})
	}
}

// AuthBearer accepts a validator so keys may rotate without rebuilding handlers.
// It only answers allow/deny; use Auth to carry a principal or return 403.
func AuthBearer(validate func(context.Context, string) bool, opts ...Option) Middleware {
	var verify func(context.Context, string) (struct{}, error)
	if validate != nil {
		verify = func(ctx context.Context, token string) (struct{}, error) {
			if !validate(ctx, token) {
				return struct{}{}, ErrUnauthorized
			}
			return struct{}{}, nil
		}
	}
	return authenticate(BearerToken, verify, false, opts)
}
func StaticToken(expected string) func(context.Context, string) bool {
	return func(_ context.Context, actual string) bool {
		return expected != "" && subtle.ConstantTimeCompare([]byte(expected), []byte(actual)) == 1
	}
}

type CORSConfig struct {
	Origins, Methods, Headers []string
	Credentials               bool
	MaxAge                    time.Duration
}

func CORS(cfg CORSConfig, opts ...Option) Middleware {
	fail := newOptions(opts)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := r.Header.Get("Origin")
			if origin == "" {
				next.ServeHTTP(w, r)
				return
			}
			w.Header().Add("Vary", "Origin")
			allowed := false
			for _, v := range cfg.Origins {
				if v == origin || v == "*" && !cfg.Credentials {
					allowed = true
				}
			}
			if !allowed {
				fail.fail(w, r, http.StatusForbidden, "origin forbidden", ErrOriginForbidden)
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			if cfg.Credentials {
				w.Header().Set("Access-Control-Allow-Credentials", "true")
			}
			if r.Method == "OPTIONS" && r.Header.Get("Access-Control-Request-Method") != "" {
				w.Header().Add("Vary", "Access-Control-Request-Method")
				w.Header().Add("Vary", "Access-Control-Request-Headers")
				method := r.Header.Get("Access-Control-Request-Method")
				if !contains(cfg.Methods, method) {
					fail.fail(w, r, http.StatusForbidden, "method forbidden", ErrOriginForbidden)
					return
				}
				for _, h := range strings.Split(r.Header.Get("Access-Control-Request-Headers"), ",") {
					if h = strings.TrimSpace(h); h != "" && !containsFold(cfg.Headers, h) {
						fail.fail(w, r, http.StatusForbidden, "header forbidden", ErrOriginForbidden)
						return
					}
				}
				if cfg.MaxAge > 0 {
					w.Header().Set("Access-Control-Max-Age", strconv.FormatInt(int64(cfg.MaxAge/time.Second), 10))
				}
				w.Header().Set("Access-Control-Allow-Methods", strings.Join(cfg.Methods, ", "))
				w.Header().Set("Access-Control-Allow-Headers", strings.Join(cfg.Headers, ", "))
				w.WriteHeader(204)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
func containsFold(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(v, s) {
			return true
		}
	}
	return false
}
