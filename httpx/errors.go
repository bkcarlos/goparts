package httpx

import (
	"context"
	"errors"
	"net/http"
)

// Problem is the transport-neutral description of a failed request.
type Problem struct {
	Status  int
	Code    string
	Message string
	// Details is optional structured data, e.g. field errors.
	Details any
}

// ErrorConfig configures an ErrorResponder; every field is optional.
type ErrorConfig struct {
	// Map classifies an error. The default understands, via optional methods,
	// HTTPStatus() int, ErrorCode() string and PublicMessage() string (so
	// *RequestError and middleware.HTTPError work), maps context cancellation to
	// 499/408-style codes, and treats everything else as an opaque 500 whose
	// message never leaks err.Error().
	//
	// To reuse apperror, return Problem{Status: reg.HTTPStatus(err), Code: d.Code,
	// Message: d.Message} using d := apperror.Describe(err).
	Map func(error) Problem
	// Envelope shapes the JSON body; the default is
	// {"error":{"code":...,"message":...,"details":...}}.
	Envelope func(Problem) any
	// OnError is called for every rendered error, e.g. to log 5xx with the
	// original error, which is otherwise not exposed.
	OnError func(r *http.Request, p Problem, err error)
}

// ErrorResponder renders errors as JSON consistently across handlers and
// middleware.
type ErrorResponder struct{ cfg ErrorConfig }

// NewErrorResponder builds a responder.
func NewErrorResponder(cfg ErrorConfig) *ErrorResponder { return &ErrorResponder{cfg: cfg} }

// Write renders err; a nil err is ignored.
func (e *ErrorResponder) Write(w http.ResponseWriter, r *http.Request, err error) {
	if err == nil {
		return
	}
	mapper := e.cfg.Map
	if mapper == nil {
		mapper = DefaultMap
	}
	p := mapper(err)
	if p.Status < 400 || p.Status > 599 {
		p.Status = http.StatusInternalServerError
	}
	if p.Code == "" {
		p.Code = codeForStatus(p.Status)
	}
	if p.Message == "" {
		p.Message = http.StatusText(p.Status)
	}
	if e.cfg.OnError != nil {
		e.cfg.OnError(r, p, err)
	}
	var body any = map[string]any{"error": errorBody(p)}
	if e.cfg.Envelope != nil {
		body = e.cfg.Envelope(p)
	}
	_ = WriteJSON(w, p.Status, body)
}

// Handler returns the responder as func(w, r, err), the shape of
// middleware.ErrorHandler, so middleware failures use the same format:
//
//	middleware.Recover(onPanic, middleware.WithErrorHandler(resp.Handler()))
func (e *ErrorResponder) Handler() func(http.ResponseWriter, *http.Request, error) {
	return e.Write
}

func errorBody(p Problem) map[string]any {
	b := map[string]any{"code": p.Code, "message": p.Message}
	if p.Details != nil {
		b["details"] = p.Details
	}
	return b
}

type statuser interface{ HTTPStatus() int }
type coder interface{ ErrorCode() string }
type publicMessager interface{ PublicMessage() string }

// DefaultMap is the classifier used when ErrorConfig.Map is nil.
func DefaultMap(err error) Problem {
	var p Problem
	var s statuser
	if errors.As(err, &s) {
		p.Status = s.HTTPStatus()
		var c coder
		if errors.As(err, &c) {
			p.Code = c.ErrorCode()
		}
		var m publicMessager
		if errors.As(err, &m) {
			p.Message = m.PublicMessage()
		}
		if p.Status >= 400 && p.Status <= 599 {
			if p.Status >= 500 {
				// Server-side faults never expose their own text unless the error opted in.
				if p.Message == "" {
					p.Message = "internal server error"
				}
			}
			return p
		}
	}
	switch {
	case errors.Is(err, context.Canceled):
		return Problem{Status: 499, Code: "client_closed_request", Message: "request canceled"}
	case errors.Is(err, context.DeadlineExceeded):
		return Problem{Status: http.StatusGatewayTimeout, Code: "timeout", Message: "request timed out"}
	}
	return Problem{Status: http.StatusInternalServerError, Code: "internal_error", Message: "internal server error"}
}

func codeForStatus(status int) string {
	switch status {
	case 400:
		return "bad_request"
	case 401:
		return "unauthorized"
	case 403:
		return "forbidden"
	case 404:
		return "not_found"
	case 405:
		return "method_not_allowed"
	case 409:
		return "conflict"
	case 413:
		return "request_too_large"
	case 415:
		return "unsupported_media_type"
	case 422:
		return "unprocessable_entity"
	case 429:
		return "rate_limited"
	}
	if status >= 500 {
		return "internal_error"
	}
	return "error"
}

// WriteError renders err with the default responder.
func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	defaultResponder.Write(w, r, err)
}

var defaultResponder = NewErrorResponder(ErrorConfig{})
