package logger

import (
	"bytes"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"testing"
)

func TestRedactConfigExtendsRules(t *testing.T) {
	var b bytes.Buffer
	l, err := New(Config{Writer: &b, RedactConfig: &RedactConfig{
		ExtraKeys:     []string{"Session-ID"},
		ExcludeKeys:   []string{"initial_password"},
		ExtraPatterns: []*regexp.Regexp{regexp.MustCompile(`vmcp_[A-Za-z0-9_-]+`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	l.Info("token vmcp_abc123 issued", "session_id", "s-1", "initial_password", "hunter2", "password", "p", "note", "got vmcp_zzz", "err", errors.New("bad vmcp_qq"),
		"nested", map[string]any{"initial_password": "keep", "token": "x"})
	out := b.String()
	for _, leaked := range []string{"vmcp_abc123", "s-1", `"p"`, "vmcp_zzz", "vmcp_qq", `"token":"x"`} {
		if strings.Contains(out, leaked) {
			t.Fatalf("leaked %s: %s", leaked, out)
		}
	}
	if !strings.Contains(out, "hunter2") || !strings.Contains(out, `"initial_password":"keep"`) {
		t.Fatalf("excluded key was redacted: %s", out)
	}
}

func TestPlainBypassesOnlyThatAttribute(t *testing.T) {
	var b bytes.Buffer
	l, _ := New(Config{Writer: &b, Redact: true})
	l.Info("bootstrap", Plain("password", "first-run-pass"), "other_token", "t0p")
	out := b.String()
	if !strings.Contains(out, "first-run-pass") || strings.Contains(out, "t0p") {
		t.Fatalf("%s", out)
	}
	// still redacted without Plain, and Plain is harmless on a plain logger
	b.Reset()
	l.Info("again", "password", "first-run-pass")
	if strings.Contains(b.String(), "first-run-pass") {
		t.Fatal("redaction must remain default")
	}
	b.Reset()
	plainLogger, _ := New(Config{Writer: &b})
	plainLogger.Info("x", Plain("password", "visible"))
	if !strings.Contains(b.String(), `"password":"visible"`) {
		t.Fatalf("%s", b.String())
	}
}

func TestRedactConfigAppliesToWithAndGroups(t *testing.T) {
	var b bytes.Buffer
	h := NewRedactingHandler(slog.NewJSONHandler(&b, nil), RedactConfig{ExtraKeys: []string{"otp"}, ExtraPatterns: []*regexp.Regexp{regexp.MustCompile(`sk-[a-z0-9]+`)}})
	l := slog.New(h).With("otp", "123456").WithGroup("g")
	l.Info("m", "msg", "key sk-abc9")
	out := b.String()
	if strings.Contains(out, "123456") || strings.Contains(out, "sk-abc9") {
		t.Fatal(out)
	}
}

func TestDefaultRedactValueUnchanged(t *testing.T) {
	if RedactValue("password", "x") != "[REDACTED]" || RedactValue("note", "Bearer abc") != "Bearer [REDACTED]" {
		t.Fatal("defaults changed")
	}
}
