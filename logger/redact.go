package logger

import (
	"context"
	"encoding/json"
	"log/slog"
	"regexp"
	"strings"
)

var bearerPattern = regexp.MustCompile(`(?i)Bearer\s+[^\s,;"']+`)
var sensitiveKeys = map[string]bool{"authorization": true, "proxy_authorization": true, "token": true, "access_token": true, "refresh_token": true, "api_key": true, "apikey": true, "password": true, "secret": true, "app_secret": true, "cookie": true, "set_cookie": true}

// RedactConfig extends the built-in redaction rules. Keys are matched
// case-insensitively with "-" treated as "_".
type RedactConfig struct {
	// ExtraKeys are additional sensitive field names, e.g. "session_id".
	ExtraKeys []string
	// ExcludeKeys are never redacted by key, and their values are emitted
	// verbatim, e.g. "initial_password" for a one-time first-start credential.
	ExcludeKeys []string
	// ExtraPatterns mask matching text in string/error values and messages, e.g.
	// regexp.MustCompile(`vmcp_[A-Za-z0-9_-]+`). Matches become "[REDACTED]".
	ExtraPatterns []*regexp.Regexp
}

type redactor struct {
	extra, exclude map[string]bool
	patterns       []*regexp.Regexp
}

var defaultRedactor = &redactor{}

func normalizeKey(key string) string { return strings.ReplaceAll(strings.ToLower(key), "-", "_") }

func newRedactor(cfg RedactConfig) *redactor {
	r := &redactor{extra: map[string]bool{}, exclude: map[string]bool{}}
	for _, k := range cfg.ExtraKeys {
		r.extra[normalizeKey(k)] = true
	}
	for _, k := range cfg.ExcludeKeys {
		r.exclude[normalizeKey(k)] = true
	}
	for _, p := range cfg.ExtraPatterns {
		if p != nil {
			r.patterns = append(r.patterns, p)
		}
	}
	return r
}

func (r *redactor) sensitive(key string) bool {
	n := normalizeKey(key)
	if r.exclude[n] {
		return false
	}
	return sensitiveKeys[n] || r.extra[n] || strings.HasSuffix(n, "_token") || strings.HasSuffix(n, "_secret")
}

func (r *redactor) text(s string) string {
	s = bearerPattern.ReplaceAllString(s, "Bearer [REDACTED]")
	for _, p := range r.patterns {
		s = p.ReplaceAllString(s, "[REDACTED]")
	}
	return s
}

// plain marks a value that must bypass redaction for one log call.
type plain struct{ v any }

func (p plain) LogValue() slog.Value { return slog.AnyValue(p.v) }

// Plain returns an attribute that redacting handlers emit verbatim, for the
// rare deliberate case such as printing a generated initial password once:
//
//	slog.Info("bootstrap admin created", logger.Plain("initial_password", pw))
//
// Without a redacting handler it behaves like slog.Any.
func Plain(key string, value any) slog.Attr { return slog.Any(key, plain{value}) }

// RedactValue masks credential fields recursively and Bearer values in strings.
// Unserializable structured values are omitted rather than formatted unsafely.
func RedactValue(key string, value any) any { return defaultRedactor.value(key, value) }

func (r *redactor) value(key string, value any) any {
	if r.exclude[normalizeKey(key)] {
		return value
	}
	if r.sensitive(key) {
		return "[REDACTED]"
	}
	switch v := value.(type) {
	case nil:
		return nil
	case string:
		return r.text(v)
	case error:
		return r.text(v.Error())
	case map[string]any:
		result := make(map[string]any, len(v))
		for k, x := range v {
			result[k] = r.value(k, x)
		}
		return result
	case []any:
		result := make([]any, len(v))
		for i, x := range v {
			result[i] = r.value("", x)
		}
		return result
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return "[UNSERIALIZABLE]"
		}
		var decoded any
		if json.Unmarshal(b, &decoded) != nil {
			return "[UNSERIALIZABLE]"
		}
		switch decoded.(type) {
		case map[string]any, []any, string:
			return r.value(key, decoded)
		default:
			return decoded
		}
	}
}

func (r *redactor) attr(a slog.Attr) slog.Attr {
	if a.Value.Kind() == slog.KindLogValuer {
		if p, ok := a.Value.Any().(plain); ok {
			return slog.Any(a.Key, p.v)
		}
	}
	a.Value = a.Value.Resolve()
	if a.Value.Kind() == slog.KindGroup {
		children := a.Value.Group()
		args := make([]any, len(children))
		for i, child := range children {
			args[i] = r.attr(child)
		}
		if r.sensitive(a.Key) {
			return slog.String(a.Key, "[REDACTED]")
		}
		return slog.Group(a.Key, args...)
	}
	return slog.Any(a.Key, r.value(a.Key, a.Value.Any()))
}

type redactingHandler struct {
	next slog.Handler
	r    *redactor
}

// RedactingHandler also sanitizes messages and attributes supplied by With.
func RedactingHandler(next slog.Handler) slog.Handler {
	return &redactingHandler{next, defaultRedactor}
}

// NewRedactingHandler is RedactingHandler with custom keys, exemptions and patterns.
func NewRedactingHandler(next slog.Handler, cfg RedactConfig) slog.Handler {
	return &redactingHandler{next, newRedactor(cfg)}
}
func (h *redactingHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return h.next.Enabled(ctx, l)
}
func (h *redactingHandler) Handle(ctx context.Context, r slog.Record) error {
	out := slog.NewRecord(r.Time, r.Level, h.r.text(r.Message), r.PC)
	r.Attrs(func(a slog.Attr) bool { out.AddAttrs(h.r.attr(a)); return true })
	return h.next.Handle(ctx, out)
}
func (h *redactingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	out := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		out[i] = h.r.attr(a)
	}
	return &redactingHandler{h.next.WithAttrs(out), h.r}
}
func (h *redactingHandler) WithGroup(name string) slog.Handler {
	return &redactingHandler{h.next.WithGroup(name), h.r}
}
