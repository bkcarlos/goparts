package httpx

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

type payload struct {
	Name string `json:"name"`
	Age  int    `json:"age"`
}

func decode(t *testing.T, body string, header map[string]string, opts ...DecodeOption) (payload, error) {
	t.Helper()
	req := httptest.NewRequest("POST", "/", strings.NewReader(body))
	for k, v := range header {
		req.Header.Set(k, v)
	}
	var p payload
	err := DecodeJSON(httptest.NewRecorder(), req, &p, opts...)
	return p, err
}

func status(err error) int {
	var re *RequestError
	if errors.As(err, &re) {
		return re.Status
	}
	return 0
}

func TestDecodeJSONHappyAndStrictness(t *testing.T) {
	if p, err := decode(t, `{"name":"a","age":3}`, map[string]string{"Content-Type": "application/json; charset=utf-8"}); err != nil || p.Name != "a" || p.Age != 3 {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := decode(t, `{"name":"a"}`, map[string]string{"Content-Type": "application/vnd.api+json"}); err != nil {
		t.Fatalf("+json: %v", err)
	}
	if _, err := decode(t, `{"name":"a"}`, nil); err != nil {
		t.Fatalf("absent content type: %v", err)
	}
	cases := []struct {
		name, body string
		hdr        map[string]string
		opts       []DecodeOption
		want       int
		contains   string
	}{
		{"unknown field", `{"name":"a","extra":1}`, nil, nil, 400, `unknown field "extra"`},
		{"wrong type", `{"age":"secret-value"}`, nil, nil, 400, `field "age"`},
		{"syntax", `{"name":`, nil, nil, 400, "truncated"},
		{"syntax2", `{name:1}`, nil, nil, 400, "malformed JSON"},
		{"empty", ``, nil, nil, 400, "empty"},
		{"trailing value", `{"name":"a"}{"name":"b"}`, nil, nil, 400, "single JSON value"},
		{"trailing garbage", `{"name":"a"} x`, nil, nil, 400, "single JSON value"},
		{"media type", `{}`, map[string]string{"Content-Type": "text/plain"}, nil, 415, "application/json"},
		{"too large", `{"name":"` + strings.Repeat("x", 100) + `"}`, nil, []DecodeOption{MaxBytes(32)}, 413, "too large"},
		{"too large trailing", `{} ` + strings.Repeat(" ", 100) + `{}`, nil, []DecodeOption{MaxBytes(16)}, 413, "too large"},
	}
	for _, c := range cases {
		_, err := decode(t, c.body, c.hdr, c.opts...)
		if status(err) != c.want {
			t.Errorf("%s: status %d err %v", c.name, status(err), err)
			continue
		}
		var re *RequestError
		errors.As(err, &re)
		if !strings.Contains(re.Message, c.contains) {
			t.Errorf("%s: message %q", c.name, re.Message)
		}
		if strings.Contains(re.Message, "secret-value") {
			t.Errorf("%s: leaked submitted value", c.name)
		}
	}
	if _, err := decode(t, `{"name":"a","extra":1}`, nil, AllowUnknownFields()); err != nil {
		t.Fatal(err)
	}
	if _, err := decode(t, ``, nil, AllowEmptyBody()); err != nil {
		t.Fatal(err)
	}
	if _, err := decode(t, `{}`, map[string]string{"Content-Type": "text/plain"}, SkipMediaTypeCheck()); err != nil {
		t.Fatal(err)
	}
	var p payload
	req := httptest.NewRequest("POST", "/", nil)
	req.Body = nil
	if err := DecodeJSON(httptest.NewRecorder(), req, &p); status(err) != 400 {
		t.Fatal("nil body")
	}
}

func TestWriteJSON(t *testing.T) {
	rec := httptest.NewRecorder()
	if err := WriteJSON(rec, 201, map[string]int{"a": 1}); err != nil {
		t.Fatal(err)
	}
	if rec.Code != 201 || rec.Header().Get("Content-Type") != "application/json; charset=utf-8" || strings.TrimSpace(rec.Body.String()) != `{"a":1}` {
		t.Fatalf("%d %v %q", rec.Code, rec.Header(), rec.Body)
	}
	rec = httptest.NewRecorder()
	if err := WriteJSON(rec, 200, make(chan int)); err == nil || rec.Code != 500 {
		t.Fatalf("marshal failure must be a clean 500, got %d %v", rec.Code, err)
	}
	rec = httptest.NewRecorder()
	_ = WriteJSON(rec, 204, "ignored")
	if rec.Code != 204 || rec.Body.Len() != 0 {
		t.Fatal("204 must be empty")
	}
}

type teapot struct{}

func (teapot) Error() string         { return "internal detail with password=hunter2" }
func (teapot) HTTPStatus() int       { return 418 }
func (teapot) ErrorCode() string     { return "teapot" }
func (teapot) PublicMessage() string { return "short and stout" }

func render(t *testing.T, r *ErrorResponder, err error) (int, map[string]map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	r.Write(rec, httptest.NewRequest("GET", "/", nil), err)
	var body map[string]map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec.Code, body
}

func TestErrorResponderDefaults(t *testing.T) {
	r := NewErrorResponder(ErrorConfig{})
	code, body := render(t, r, &RequestError{Status: 400, Code: "invalid_json", Message: "bad body"})
	if code != 400 || body["error"]["code"] != "invalid_json" || body["error"]["message"] != "bad body" {
		t.Fatalf("%d %v", code, body)
	}
	code, body = render(t, r, errors.New("sql: connection refused to 10.0.0.5 password=hunter2"))
	if code != 500 || strings.Contains(body["error"]["message"].(string), "hunter2") || body["error"]["code"] != "internal_error" {
		t.Fatalf("leak or wrong: %d %v", code, body)
	}
	code, body = render(t, r, teapot{})
	if code != 418 || body["error"]["message"] != "short and stout" || body["error"]["code"] != "teapot" {
		t.Fatalf("%d %v", code, body)
	}
	if code, _ = render(t, r, context.DeadlineExceeded); code != 504 {
		t.Fatal(code)
	}
	if code, _ = render(t, r, errors.Join(context.Canceled)); code != 499 {
		t.Fatal(code)
	}
	rec := httptest.NewRecorder()
	r.Write(rec, httptest.NewRequest("GET", "/", nil), nil)
	if rec.Body.Len() != 0 {
		t.Fatal("nil error must write nothing")
	}
}

func TestErrorResponderCustomMapEnvelopeAndHook(t *testing.T) {
	var seen []string
	r := NewErrorResponder(ErrorConfig{
		Map: func(err error) Problem {
			return Problem{Status: 409, Code: "app.conflict", Message: "already exists", Details: map[string]string{"field": "name"}}
		},
		Envelope: func(p Problem) any { return map[string]any{"ok": false, "code": p.Code, "details": p.Details} },
		OnError:  func(_ *http.Request, p Problem, err error) { seen = append(seen, p.Code+":"+err.Error()) },
	})
	rec := httptest.NewRecorder()
	r.Write(rec, httptest.NewRequest("GET", "/", nil), errors.New("dup"))
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if rec.Code != 409 || body["ok"] != false || body["code"] != "app.conflict" || len(seen) != 1 || seen[0] != "app.conflict:dup" {
		t.Fatalf("%d %v %v", rec.Code, body, seen)
	}
	// invalid mapped status is coerced to 500
	bad := NewErrorResponder(ErrorConfig{Map: func(error) Problem { return Problem{Status: 200} }})
	if code, _ := render(t, bad, errors.New("x")); code != 500 {
		t.Fatal(code)
	}
	// Handler matches the middleware.ErrorHandler shape
	var h func(http.ResponseWriter, *http.Request, error) = r.Handler()
	rec = httptest.NewRecorder()
	h(rec, httptest.NewRequest("GET", "/", nil), errors.New("x"))
	if rec.Code != 409 {
		t.Fatal(rec.Code)
	}
	WriteError(rec, httptest.NewRequest("GET", "/", nil), nil)
}

func TestParsePage(t *testing.T) {
	get := func(q string) (Page, error) {
		return ParsePage(httptest.NewRequest("GET", "/?"+q, nil), PageConfig{DefaultSize: 10, MaxSize: 50})
	}
	if p, err := get(""); err != nil || p != (Page{1, 10, 0, 10}) {
		t.Fatalf("%+v %v", p, err)
	}
	if p, err := get("page=3&page_size=25"); err != nil || p.Offset != 50 || p.Limit != 25 || p.Number != 3 {
		t.Fatalf("%+v %v", p, err)
	}
	for _, q := range []string{"page=0", "page=-1", "page=x", "page_size=51", "page_size=0", "page_size=1.5", "page=99999999999999999999", "page=2000000000&page_size=50"} {
		if _, err := get(q); status(err) != 400 {
			t.Errorf("%q accepted: %v", q, err)
		}
	}
	p, _ := ParsePage(httptest.NewRequest("GET", "/?p=2&n=5", nil), PageConfig{PageParam: "p", SizeParam: "n"})
	if p.Offset != 5 || p.Size != 5 {
		t.Fatalf("%+v", p)
	}
	if p, _ := ParsePage(httptest.NewRequest("GET", "/", nil), PageConfig{DefaultSize: 500, MaxSize: 30}); p.Size != 30 {
		t.Fatalf("default capped by max: %+v", p)
	}
}

func spaFS() fstest.MapFS {
	return fstest.MapFS{
		"index.html":        {Data: []byte("<html>app</html>")},
		"assets/app.abc.js": {Data: []byte("console.log(1)")},
		"favicon.ico":       {Data: []byte("ico")},
		"docs/index.html":   {Data: []byte("docs")},
	}
}

func TestSPAHandler(t *testing.T) {
	h := SPAHandler(spaFS(), SPAConfig{NoFallbackPrefixes: []string{"api/"}})
	do := func(method, target string, hdr map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if r := do("GET", "/", nil); r.Code != 200 || !strings.Contains(r.Body.String(), "app") || r.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("root: %d %v", r.Code, r.Header())
	}
	r := do("GET", "/assets/app.abc.js", nil)
	if r.Code != 200 || r.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" || !strings.Contains(r.Header().Get("Content-Type"), "javascript") {
		t.Fatalf("asset: %d %v", r.Code, r.Header())
	}
	etag := r.Header().Get("Etag")
	if etag == "" {
		t.Fatal("no etag")
	}
	if r2 := do("GET", "/assets/app.abc.js", map[string]string{"If-None-Match": etag}); r2.Code != 304 {
		t.Fatalf("conditional: %d", r2.Code)
	}
	if r := do("GET", "/users/42/profile", nil); r.Code != 200 || !strings.Contains(r.Body.String(), "app") {
		t.Fatalf("history fallback: %d", r.Code)
	}
	if r := do("GET", "/assets/missing.js", nil); r.Code != 404 {
		t.Fatalf("missing asset must 404, got %d", r.Code)
	}
	if r := do("GET", "/api/v1/users", nil); r.Code != 404 {
		t.Fatalf("api prefix must 404, got %d", r.Code)
	}
	if r := do("GET", "/docs", nil); r.Code != 200 || !strings.Contains(r.Body.String(), "app") {
		t.Fatalf("directory path falls back to index: %d %q", r.Code, r.Body)
	}
	if r := do("HEAD", "/favicon.ico", nil); r.Code != 200 || r.Body.Len() != 0 {
		t.Fatalf("head: %d", r.Code)
	}
	if r := do("POST", "/", nil); r.Code != 405 || r.Header().Get("Allow") == "" {
		t.Fatalf("post: %d", r.Code)
	}
	if r := do("GET", "/../../etc/passwd", nil); r.Code == 200 && strings.Contains(r.Body.String(), "root:") {
		t.Fatal("traversal")
	}
	if r := do("GET", "/index.html", nil); r.Code != 200 {
		t.Fatalf("explicit index must be served directly, got %d", r.Code)
	}
}

func TestSPAHandlerWithoutIndex(t *testing.T) {
	h := SPAHandler(fstest.MapFS{"a.txt": {Data: []byte("a")}}, SPAConfig{})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/route", nil))
	if rec.Code != 404 {
		t.Fatal(rec.Code)
	}
}
