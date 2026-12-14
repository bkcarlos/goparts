package middleware

import (
	"errors"
	"net/http"
)

// Sentinel causes carried inside *HTTPError so an ErrorHandler can classify a
// failure with errors.Is without parsing messages.
var (
	ErrPanic           = errors.New("middleware: handler panicked")
	ErrBodyTooLarge    = errors.New("middleware: request body too large")
	ErrUnauthorized    = errors.New("middleware: unauthorized")
	ErrForbidden       = errors.New("middleware: forbidden")
	ErrMissingToken    = errors.New("middleware: missing credentials")
	ErrOriginForbidden = errors.New("middleware: origin forbidden")
	ErrInvalidConfig   = errors.New("middleware: invalid configuration")
)

// HTTPError is what middleware hands to an ErrorHandler. Status and Message
// are the defaults the built-in plain-text responder would use; Err is the
// classifying cause (one of the sentinels above, possibly joined with the
// error returned by a verifier).
type HTTPError struct {
	Status  int
	Message string
	Err     error
}

func (e *HTTPError) Error() string {
	if e.Err != nil {
		return e.Message + ": " + e.Err.Error()
	}
	return e.Message
}
func (e *HTTPError) Unwrap() error { return e.Err }

// HTTPStatus and PublicMessage let error renderers such as httpx.DefaultMap
// understand an *HTTPError without importing this package.
func (e *HTTPError) HTTPStatus() int       { return e.Status }
func (e *HTTPError) PublicMessage() string { return e.Message }

// ErrorHandler renders a middleware failure. err is always an *HTTPError
// (use errors.As). It is called before any response bytes are written by the
// middleware, and must write the full response itself. A nil handler selects
// the default plain-text http.Error responder.
//
// To unify with apperror, map by sentinel:
//
//	func(w http.ResponseWriter, r *http.Request, err error) {
//	    var he *middleware.HTTPError
//	    errors.As(err, &he)
//	    writeJSON(w, he.Status, map[string]any{"error": map[string]any{"code": code(err), "message": he.Message}})
//	}
type ErrorHandler func(w http.ResponseWriter, r *http.Request, err error)

// Option customizes error rendering and authentication challenges. Options
// that do not apply to a middleware are ignored.
type Option func(*options)

type options struct {
	onError      ErrorHandler
	challenge    string
	challengeSet bool
	statusFor    func(error) int
}

// WithErrorHandler replaces the plain-text failure responses of Recover,
// BodyLimit, CORS, Auth/AuthBearer, SameOriginCSRF.
func WithErrorHandler(h ErrorHandler) Option { return func(o *options) { o.onError = h } }

// WithChallenge sets the WWW-Authenticate value sent with 401 responses
// (default "Bearer"). An empty value omits the header, e.g. for cookie
// sessions. See BearerChallenge for RFC 9728 resource_metadata.
func WithChallenge(value string) Option {
	return func(o *options) { o.challenge, o.challengeSet = value, true }
}

// WithStatusFunc overrides how Auth maps a verifier error to 401 or 403. The
// default maps errors.Is(err, ErrForbidden) to 403 and everything else to 401.
// Return a value other than 401/403 (e.g. 503 for a backend outage) to pass it through.
func WithStatusFunc(f func(error) int) Option { return func(o *options) { o.statusFor = f } }

func newOptions(opts []Option) *options {
	o := &options{challenge: "Bearer", challengeSet: false}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}
	return o
}

func (o *options) fail(w http.ResponseWriter, r *http.Request, status int, message string, cause error) {
	o.failErr(w, r, &HTTPError{Status: status, Message: message, Err: cause})
}

func (o *options) failErr(w http.ResponseWriter, r *http.Request, err *HTTPError) {
	if o.onError != nil {
		o.onError(w, r, err)
		return
	}
	http.Error(w, err.Message, err.Status)
}

// trackWriter notes whether the response has started, so Recover does not
// append an error body to a partially written reply.
type trackWriter struct {
	http.ResponseWriter
	wrote bool
}

func (w *trackWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *trackWriter) WriteHeader(status int) {
	if status >= 100 && status < 200 && status != 101 {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	w.wrote = true
	w.ResponseWriter.WriteHeader(status)
}
func (w *trackWriter) Write(b []byte) (int, error) {
	w.wrote = true
	return w.ResponseWriter.Write(b)
}
func (w *trackWriter) Flush() {
	w.wrote = true
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}
