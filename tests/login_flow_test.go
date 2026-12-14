package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bkcarlos/goparts/authutil"
	"github.com/bkcarlos/goparts/httpx"
	"github.com/bkcarlos/goparts/middleware"
	"github.com/bkcarlos/goparts/ratelimit"
	"github.com/bkcarlos/goparts/scheduler"
)

// A login endpoint assembled from the new modules: RealIP + Keyed limiter keyed
// by the trusted client address, httpx decoding/errors, Argon2id with dummy
// verification, and middleware failures rendered by the same httpx responder.
func TestLoginFlowComposition(t *testing.T) {
	hasher, err := authutil.NewPasswordHasher(authutil.Params{Memory: 64, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32})
	if err != nil {
		t.Fatal(err)
	}
	stored, _ := hasher.Hash("s3cret-pass")
	limiter, _ := ratelimit.NewKeyed(ratelimit.KeyedConfig{Limit: 3, Window: time.Minute})
	responder := httpx.NewErrorResponder(httpx.ErrorConfig{})
	var dummyCalls atomic.Int32

	login := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ User, Password string }
		if err := httpx.DecodeJSON(w, r, &in, httpx.MaxBytes(1024)); err != nil {
			responder.Write(w, r, err)
			return
		}
		key := middleware.ClientIP(r) + "|" + in.User
		if ok, retry := limiter.Check(key); !ok {
			w.Header().Set("Retry-After", "60")
			_ = retry
			_ = httpx.WriteJSON(w, http.StatusTooManyRequests, map[string]any{"error": map[string]any{"code": "rate_limited"}})
			return
		}
		ok := false
		if in.User == "ann" {
			ok, _ = hasher.Verify(in.Password, stored)
		} else {
			dummyCalls.Add(1)
			hasher.DummyVerify(in.Password)
		}
		if !ok {
			limiter.Record(key)
			responder.Write(w, r, &httpx.RequestError{Status: 401, Code: "invalid_credentials", Message: "invalid credentials"})
			return
		}
		limiter.Reset(key)
		_ = httpx.WriteJSON(w, 200, map[string]string{"user": in.User})
	})

	trusted, _ := middleware.ParseTrusted("10.0.0.0/8")
	handler := middleware.Chain(login,
		middleware.RealIP(trusted),
		middleware.Recover(nil, middleware.WithErrorHandler(responder.Handler())),
		middleware.SameOriginCSRF(middleware.CSRFConfig{}, middleware.WithErrorHandler(responder.Handler())),
		middleware.BodyLimit(4096, middleware.WithErrorHandler(responder.Handler())),
	)

	post := func(body, xff string, hdr map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "https://app.test/login", strings.NewReader(body))
		req.RemoteAddr = "10.0.0.9:1234"
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	decodeCode := func(rec *httptest.ResponseRecorder) string {
		var b struct{ Error struct{ Code string } }
		_ = json.Unmarshal(rec.Body.Bytes(), &b)
		return b.Error.Code
	}

	// three failures from one client are counted against that client only
	for i := 0; i < 3; i++ {
		if rec := post(`{"user":"ann","password":"wrong"}`, "198.51.100.1", nil); rec.Code != 401 || decodeCode(rec) != "invalid_credentials" {
			t.Fatalf("failure %d: %d %s", i, rec.Code, rec.Body)
		}
	}
	if rec := post(`{"user":"ann","password":"s3cret-pass"}`, "198.51.100.1", nil); rec.Code != 429 || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("expected lockout even with the right password: %d", rec.Code)
	}
	// another client (different X-Forwarded-For behind the same trusted proxy) is unaffected
	if rec := post(`{"user":"ann","password":"s3cret-pass"}`, "198.51.100.2", nil); rec.Code != 200 {
		t.Fatalf("other client blocked: %d %s", rec.Code, rec.Body)
	}
	// a forged X-Forwarded-For chain cannot dodge the limiter: only the rightmost untrusted hop counts
	if rec := post(`{"user":"ann","password":"x"}`, "203.0.113.77, 198.51.100.1", nil); rec.Code != 429 {
		t.Fatalf("forged left entry bypassed the limiter: %d", rec.Code)
	}
	// unknown user takes the dummy-verify path and is indistinguishable from a bad password
	rec := post(`{"user":"nobody","password":"x"}`, "198.51.100.3", nil)
	if rec.Code != 401 || decodeCode(rec) != "invalid_credentials" || dummyCalls.Load() != 1 {
		t.Fatalf("enumeration: %d %s dummy=%d", rec.Code, rec.Body, dummyCalls.Load())
	}
	// httpx and middleware failures share one JSON format
	if rec := post(`{"user":"ann","extra":1}`, "198.51.100.4", nil); rec.Code != 400 || decodeCode(rec) != "invalid_json" {
		t.Fatalf("unknown field: %d %s", rec.Code, rec.Body)
	}
	if rec := post(`{"user":"`+strings.Repeat("a", 5000)+`"}`, "198.51.100.4", nil); rec.Code != 413 || rec.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("body limit not rendered as JSON: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if rec := post(`{"user":"ann","password":"s3cret-pass"}`, "198.51.100.5", map[string]string{"Origin": "https://evil.test"}); rec.Code != 403 || decodeCode(rec) != "forbidden" {
		t.Fatalf("csrf: %d %s", rec.Code, rec.Body)
	}
}

func TestSchedulerSweepsExpiredLimiterKeys(t *testing.T) {
	now := time.Unix(1_000, 0)
	limiter, _ := ratelimit.NewKeyed(ratelimit.KeyedConfig{Limit: 1, Window: time.Minute, Now: func() time.Time { return now }})
	limiter.Record("a")
	limiter.Record("b")
	now = now.Add(2 * time.Minute)

	swept := make(chan int, 1)
	s := scheduler.New(scheduler.Config{})
	_ = s.Add(scheduler.Job{Name: "limiter-cleanup", Interval: time.Hour, RunOnStart: true, Run: func(context.Context) error {
		swept <- limiter.Cleanup()
		return nil
	}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	select {
	case n := <-swept:
		if n != 2 || limiter.Len() != 0 {
			t.Fatalf("swept %d, left %d", n, limiter.Len())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("job did not run")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
