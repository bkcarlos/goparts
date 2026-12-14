// Package httpx is a small server-side HTTP helper layer on net/http: strict
// JSON request decoding, JSON responses, pluggable error rendering, pagination
// parsing and a single-page-app file handler. It depends only on the standard
// library; bridging to apperror or other error systems is done through
// ErrorConfig.Map.
package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
)

// RequestError is a client-side failure (bad body, bad parameter) carrying the
// HTTP status and a message that is safe to return to the client: it names the
// field or problem but never echoes submitted values.
type RequestError struct {
	Status  int
	Code    string
	Message string
	Err     error
}

func (e *RequestError) Error() string {
	if e.Err != nil {
		return e.Message + ": " + e.Err.Error()
	}
	return e.Message
}
func (e *RequestError) Unwrap() error         { return e.Err }
func (e *RequestError) HTTPStatus() int       { return e.Status }
func (e *RequestError) ErrorCode() string     { return e.Code }
func (e *RequestError) PublicMessage() string { return e.Message }

type decodeConfig struct {
	maxBytes      int64
	allowUnknown  bool
	allowEmpty    bool
	skipMediaType bool
}

// DecodeOption tunes DecodeJSON.
type DecodeOption func(*decodeConfig)

// MaxBytes limits the body size (default 1 MiB).
func MaxBytes(n int64) DecodeOption { return func(c *decodeConfig) { c.maxBytes = n } }

// AllowUnknownFields accepts JSON members that dst does not declare.
func AllowUnknownFields() DecodeOption { return func(c *decodeConfig) { c.allowUnknown = true } }

// AllowEmptyBody leaves dst untouched and returns nil for an empty body.
func AllowEmptyBody() DecodeOption { return func(c *decodeConfig) { c.allowEmpty = true } }

// SkipMediaTypeCheck disables the Content-Type check.
func SkipMediaTypeCheck() DecodeOption { return func(c *decodeConfig) { c.skipMediaType = true } }

// DecodeJSON reads exactly one JSON value from r.Body into dst. It enforces a
// size limit (413), a JSON Content-Type when one is sent (415), rejects unknown
// fields, wrong types, empty bodies and trailing data (400). Errors are
// *RequestError; pass them to an ErrorResponder or WriteError.
func DecodeJSON(w http.ResponseWriter, r *http.Request, dst any, opts ...DecodeOption) error {
	cfg := decodeConfig{maxBytes: 1 << 20}
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}
	if !cfg.skipMediaType {
		if ct := r.Header.Get("Content-Type"); ct != "" {
			mt, _, err := mime.ParseMediaType(ct)
			if err != nil || (mt != "application/json" && !strings.HasSuffix(mt, "+json")) {
				return &RequestError{Status: http.StatusUnsupportedMediaType, Code: "unsupported_media_type", Message: "content type must be application/json"}
			}
		}
	}
	if r.Body == nil {
		r.Body = http.NoBody
	}
	body := http.MaxBytesReader(w, r.Body, cfg.maxBytes)
	dec := json.NewDecoder(body)
	if !cfg.allowUnknown {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(dst); err != nil {
		return classifyDecode(err, cfg.allowEmpty)
	}
	// A second value (or garbage) after the first is a client error; io.EOF is the only clean end.
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return tooLarge(err)
		}
		return &RequestError{Status: http.StatusBadRequest, Code: "invalid_json", Message: "request body must contain a single JSON value", Err: err}
	}
	return nil
}

func tooLarge(err error) error {
	return &RequestError{Status: http.StatusRequestEntityTooLarge, Code: "request_too_large", Message: "request body too large", Err: err}
}

func classifyDecode(err error, allowEmpty bool) error {
	var (
		mbe *http.MaxBytesError
		syn *json.SyntaxError
		ute *json.UnmarshalTypeError
	)
	bad := func(msg string) error {
		return &RequestError{Status: http.StatusBadRequest, Code: "invalid_json", Message: msg, Err: err}
	}
	switch {
	case errors.As(err, &mbe):
		return tooLarge(err)
	case errors.Is(err, io.EOF):
		if allowEmpty {
			return nil
		}
		return bad("request body is empty")
	case errors.Is(err, io.ErrUnexpectedEOF):
		return bad("request body is truncated JSON")
	case errors.As(err, &syn):
		return bad(fmt.Sprintf("malformed JSON at offset %d", syn.Offset))
	case errors.As(err, &ute):
		if ute.Field != "" {
			return bad(fmt.Sprintf("field %q has the wrong type (expected %s)", ute.Field, ute.Type))
		}
		return bad(fmt.Sprintf("request body has the wrong type (expected %s)", ute.Type))
	case strings.HasPrefix(err.Error(), "json: unknown field "):
		return bad("unknown field " + strings.TrimPrefix(err.Error(), "json: unknown field "))
	}
	var rerr *RequestError
	if errors.As(err, &rerr) {
		return err
	}
	return bad("request body could not be read")
}

// WriteJSON marshals v first and only then writes the status and body, so a
// marshal failure yields a clean 500 instead of a half-written response. 204 and
// 304 send no body.
func WriteJSON(w http.ResponseWriter, status int, v any) error {
	if status == http.StatusNoContent || status == http.StatusNotModified {
		w.WriteHeader(status)
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return err
	}
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, err = w.Write(append(b, '\n'))
	return err
}
