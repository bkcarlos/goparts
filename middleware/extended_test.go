package middleware

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func ok(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }

func TestMiddlewareAliasWorksWithPlainFuncs(t *testing.T) {
	var use func(func(http.Handler) http.Handler)
	var captured []func(http.Handler) http.Handler
	use = func(f func(http.Handler) http.Handler) { captured = append(captured, f) }
	use(RequestID(false)) // would not compile with a distinct named type
	if len(captured) != 1 {
		t.Fatal("not accepted")
	}
}

func jsonHandler(w http.ResponseWriter, _ *http.Request, err error) {
	var he *HTTPError
	if !errors.As(err, &he) {
		he = &HTTPError{Status: 500, Message: "x"}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(he.Status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": he.Message}})
}

func TestErrorHandlerRecoverBodyLimitCORS(t *testing.T) {
	rec := httptest.NewRecorder()
	Recover(nil, WithErrorHandler(jsonHandler))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("x") })).ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), `"message":"internal server error"`) {
		t.Fatalf("recover %d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/", strings.NewReader("12345"))
	BodyLimit(2, WithErrorHandler(jsonHandler))(http.HandlerFunc(ok)).ServeHTTP(rec, req)
	if rec.Code != 413 || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("limit %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Origin", "https://evil")
	CORS(CORSConfig{Origins: []string{"https://good"}}, WithErrorHandler(jsonHandler))(http.HandlerFunc(ok)).ServeHTTP(rec, req)
	if rec.Code != 403 || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("cors %d", rec.Code)
	}
}

func TestRecoverDoesNotAppendAfterWrite(t *testing.T) {
	rec := httptest.NewRecorder()
	Recover(nil)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(202)
		_, _ = w.Write([]byte("partial"))
		panic("late")
	})).ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != 202 || rec.Body.String() != "partial" {
		t.Fatalf("%d %q", rec.Code, rec.Body)
	}
}

type user struct{ Name string }

func TestAuthPrincipalAndStatuses(t *testing.T) {
	verify := func(_ context.Context, tok string) (user, error) {
		switch tok {
		case "good":
			return user{"ann"}, nil
		case "disabled":
			return user{}, ErrForbidden
		case "outage":
			return user{}, errors.New("db down")
		}
		return user{}, errors.New("bad")
	}
	var got user
	h := Auth(nil, verify, WithChallenge(BearerChallenge("https://x/.well-known/oauth-protected-resource")))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ = Principal[user](r.Context())
		w.WriteHeader(204)
	}))
	call := func(auth string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/", nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		h.ServeHTTP(rec, req)
		return rec
	}
	if r := call("Bearer good"); r.Code != 204 || got.Name != "ann" {
		t.Fatalf("ok %d %+v", r.Code, got)
	}
	r := call("Bearer nope")
	if r.Code != 401 || r.Header().Get("WWW-Authenticate") != `Bearer resource_metadata="https://x/.well-known/oauth-protected-resource"` {
		t.Fatalf("401 %d %q", r.Code, r.Header().Get("WWW-Authenticate"))
	}
	if r := call(""); r.Code != 401 {
		t.Fatal("missing")
	}
	if r := call("Bearer disabled"); r.Code != 403 || r.Header().Get("WWW-Authenticate") != "" {
		t.Fatalf("403 %d", r.Code)
	}
	// custom status func + error handler see the cause
	var seen error
	h2 := Auth(CookieToken("sid"), verify, WithChallenge(""), WithStatusFunc(func(err error) int {
		if err.Error() == "db down" {
			return 503
		}
		return 0
	}), WithErrorHandler(func(w http.ResponseWriter, _ *http.Request, err error) {
		seen = err
		jsonHandler(w, nil, err)
	}))(http.HandlerFunc(ok))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: "sid", Value: "outage"})
	h2.ServeHTTP(rec, req)
	if rec.Code != 503 || rec.Header().Get("WWW-Authenticate") != "" || seen == nil {
		t.Fatalf("outage %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: "sid", Value: "bad"})
	h2.ServeHTTP(rec, req)
	if rec.Code != 401 || !errors.Is(seen, ErrUnauthorized) || rec.Header().Get("WWW-Authenticate") != "" {
		t.Fatalf("cookie %d %v", rec.Code, seen)
	}
}

func TestAuthBearerStillWorks(t *testing.T) {
	h := AuthBearer(StaticToken("s"))(http.HandlerFunc(ok))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != 401 || rec.Header().Get("WWW-Authenticate") != "Bearer" || strings.TrimSpace(rec.Body.String()) != "unauthorized" {
		t.Fatalf("%d %q", rec.Code, rec.Body)
	}
}

func TestSecurityHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	SecurityHeaders(SecurityHeadersConfig{ReferrerPolicy: "-", HSTSMaxAge: time.Hour, HSTSIncludeSubdomains: true})(http.HandlerFunc(ok)).ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	h := rec.Header()
	if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("X-Frame-Options") != "DENY" || h.Get("Referrer-Policy") != "" || h.Get("Strict-Transport-Security") != "max-age=3600; includeSubDomains" {
		t.Fatalf("%v", h)
	}
}

func TestSameOriginCSRF(t *testing.T) {
	h := SameOriginCSRF(CSRFConfig{TrustedOrigins: []string{"https://admin.example.com"}, Skip: func(r *http.Request) bool { return r.URL.Path == "/hook" }})(http.HandlerFunc(ok))
	cases := []struct {
		name, method, path string
		hdr                map[string]string
		want               int
	}{
		{"get", "GET", "/", map[string]string{"Origin": "https://evil"}, 204},
		{"same origin", "POST", "/", map[string]string{"Origin": "https://app.test"}, 204},
		{"cross origin", "POST", "/", map[string]string{"Origin": "https://evil.test"}, 403},
		{"suffix spoof", "POST", "/", map[string]string{"Origin": "https://app.test.evil.com"}, 403},
		{"null", "POST", "/", map[string]string{"Origin": "null"}, 403},
		{"trusted", "DELETE", "/", map[string]string{"Origin": "https://admin.example.com"}, 204},
		{"fetch site cross", "POST", "/", map[string]string{"Sec-Fetch-Site": "cross-site"}, 403},
		{"fetch site same", "POST", "/", map[string]string{"Sec-Fetch-Site": "same-origin"}, 204},
		{"referer ok", "PUT", "/", map[string]string{"Referer": "https://app.test/page"}, 204},
		{"referer bad", "PUT", "/", map[string]string{"Referer": "https://evil.test/page"}, 403},
		{"no headers", "POST", "/", nil, 204},
		{"skip", "POST", "/hook", map[string]string{"Origin": "https://evil.test"}, 204},
	}
	for _, c := range cases {
		req := httptest.NewRequest(c.method, "https://app.test"+c.path, nil)
		for k, v := range c.hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("%s: %d want %d", c.name, rec.Code, c.want)
		}
	}
	strict := SameOriginCSRF(CSRFConfig{RejectMissing: true})(http.HandlerFunc(ok))
	rec := httptest.NewRecorder()
	strict.ServeHTTP(rec, httptest.NewRequest("POST", "https://app.test/", nil))
	if rec.Code != 403 {
		t.Fatal("strict")
	}
}

func TestRealIP(t *testing.T) {
	trusted, err := ParseTrusted("10.0.0.0/8", "::1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseTrusted("nope"); err == nil {
		t.Fatal("expected error")
	}
	var seen string
	h := RealIP(trusted)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen = ClientIP(r) }))
	cases := []struct{ remote, xff, xri, want string }{
		{"203.0.113.9:1", "1.2.3.4", "", "203.0.113.9"},                       // untrusted peer: headers ignored
		{"10.0.0.2:1", "198.51.100.7", "", "198.51.100.7"},                    // trusted proxy
		{"10.0.0.2:1", "6.6.6.6, 198.51.100.7, 10.1.1.1", "", "198.51.100.7"}, // forged left entry ignored
		{"10.0.0.2:1", "", "198.51.100.8", "198.51.100.8"},
		{"10.0.0.2:1", "garbage", "", "10.0.0.2"},
		{"[::1]:80", "2001:db8::1", "", "2001:db8::1"},
		{"10.0.0.2:1", "10.0.0.3, 10.0.0.4", "", "10.0.0.3"},
	}
	for _, c := range cases {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = c.remote
		if c.xff != "" {
			req.Header.Set("X-Forwarded-For", c.xff)
		}
		if c.xri != "" {
			req.Header.Set("X-Real-IP", c.xri)
		}
		h.ServeHTTP(httptest.NewRecorder(), req)
		if seen != c.want {
			t.Errorf("%+v got %s", c, seen)
		}
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "192.0.2.1:99"
	if ClientIP(req) != "192.0.2.1" {
		t.Fatal("fallback")
	}
}

func TestAccessLogWith(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	var events []AccessEvent
	var ctxSeen bool
	trusted, _ := ParseTrusted("10.0.0.0/8")
	h := Chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/boom" {
			w.WriteHeader(500)
		}
	}), RealIP(trusted), AccessLogWith(AccessLogConfig{
		Logger: logger,
		LevelFor: LevelByPath(slog.LevelInfo, map[string]slog.Level{
			"/healthz": slog.LevelDebug, "/boom": slog.LevelDebug,
		}),
		Skip:            func(r *http.Request) bool { return r.URL.Path == "/readyz" },
		Observer:        func(e AccessEvent) { events = append(events, e) },
		ObserverRequest: func(r *http.Request, _ AccessEvent) { ctxSeen = r.Context() != nil },
	}))
	for _, p := range []string{"/healthz", "/readyz", "/api", "/boom"} {
		req := httptest.NewRequest("GET", p, nil)
		req.RemoteAddr = "10.0.0.1:5"
		req.Header.Set("X-Forwarded-For", "198.51.100.1")
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	out := buf.String()
	if strings.Contains(out, "path=/healthz") || strings.Contains(out, "path=/readyz") {
		t.Fatalf("noisy paths logged:\n%s", out)
	}
	if !strings.Contains(out, "path=/api") || !strings.Contains(out, "remote_addr=198.51.100.1") {
		t.Fatalf("missing:\n%s", out)
	}
	if !strings.Contains(out, "path=/boom") { // 5xx promoted to Warn despite Debug override
		t.Fatalf("5xx hidden:\n%s", out)
	}
	if len(events) != 3 || events[0].RemoteAddr != "198.51.100.1" || !ctxSeen {
		t.Fatalf("events %+v", events)
	}
}
