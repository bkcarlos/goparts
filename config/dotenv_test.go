package config

import (
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type dotCfg struct {
	Name    string         `env:"NAME" default:"def"`
	Debug   bool           `env:"DEBUG" default:"false"`
	Timeout time.Duration  `env:"TIMEOUT" default:"5s"`
	Proxies []netip.Prefix `env:"PROXIES"`
	Hosts   []string       `env:"HOSTS"`
	Port    int            `env:"PORT" default:"80"`
}

func write(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func noEnv(string) (string, bool) { return "", false }

func TestDotEnvParsing(t *testing.T) {
	dir := t.TempDir()
	p := write(t, dir, ".env", "\ufeff# comment\n\nexport NAME=\"quoted # not comment\\n2\"  # tail\nDEBUG=true # inline\nTIMEOUT='3s'\r\nPORT = 8080\nUNKNOWN=ignored\nHOSTS=a, b\n")
	c, err := Load[dotCfg](Options{File: p, LookupEnv: noEnv})
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != "quoted # not comment\n2" || !c.Debug || c.Timeout != 3*time.Second || c.Port != 8080 || len(c.Hosts) != 2 || c.Hosts[1] != "b" {
		t.Fatalf("%+v", c)
	}
}

func TestDotEnvErrorsDoNotLeakValues(t *testing.T) {
	dir := t.TempDir()
	for _, body := range []string{"JUSTWORD", "=x", "1BAD=x", `NAME="unterminated secret`, `NAME='x' junk`, "NAME=ok\nDEBUG=maybe-secret"} {
		p := write(t, dir, "t.env", body)
		_, err := Load[dotCfg](Options{File: p, LookupEnv: noEnv})
		if err == nil {
			t.Fatalf("accepted %q", body)
		}
		if strings.Contains(err.Error(), "secret") {
			t.Fatalf("value leaked: %v", err)
		}
	}
}

func TestEnvOverridesDotEnvAndPrefix(t *testing.T) {
	p := write(t, t.TempDir(), "app.env", "APP_NAME=file\nAPP_PORT=1\n")
	lookup := func(k string) (string, bool) {
		if k == "APP_PORT" {
			return "2", true
		}
		return "", false
	}
	c, err := Load[dotCfg](Options{File: p, EnvPrefix: "APP_", LookupEnv: lookup})
	if err != nil || c.Name != "file" || c.Port != 2 {
		t.Fatalf("%v %+v", err, c)
	}
}

func TestOptionalAndFallbackFiles(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "nope.env")
	first := write(t, dir, ".env", "NAME=first\n")
	second := write(t, dir, "second.env", "NAME=second\nPORT=9\n")
	c, err := Load[dotCfg](Options{FallbackFiles: []string{missing, first, second}, LookupEnv: noEnv})
	if err != nil || c.Name != "first" || c.Port != 80 {
		t.Fatalf("fallback: %v %+v", err, c)
	}
	c, err = Load[dotCfg](Options{FallbackFiles: []string{missing, second}, LookupEnv: noEnv})
	if err != nil || c.Name != "second" {
		t.Fatalf("fallback second: %v %+v", err, c)
	}
	c, err = Load[dotCfg](Options{OptionalFiles: []string{missing, first, second}, LookupEnv: noEnv})
	if err != nil || c.Name != "second" || c.Port != 9 {
		t.Fatalf("optional overlay: %v %+v", err, c)
	}
	if c, err = Load[dotCfg](Options{FallbackFiles: []string{missing}, OptionalFiles: []string{missing}, LookupEnv: noEnv}); err != nil || c.Name != "def" {
		t.Fatalf("all missing: %v %+v", err, c)
	}
	if _, err = Load[dotCfg](Options{File: missing, LookupEnv: noEnv}); err == nil {
		t.Fatal("required File must still fail when missing")
	}
	// existing but broken optional file is an error, not silently skipped
	bad := write(t, dir, "bad.env", "garbage line")
	if _, err = Load[dotCfg](Options{OptionalFiles: []string{bad}, LookupEnv: noEnv}); err == nil {
		t.Fatal("broken optional file ignored")
	}
}

func TestIgnoreBlankEnv(t *testing.T) {
	lookup := func(k string) (string, bool) {
		switch k {
		case "DEBUG", "TIMEOUT", "NAME":
			return "  ", true
		case "PORT":
			return "7", true
		}
		return "", false
	}
	if _, err := Load[dotCfg](Options{LookupEnv: lookup}); err == nil {
		t.Fatal("blank bool/duration should fail without IgnoreBlankEnv")
	}
	c, err := Load[dotCfg](Options{LookupEnv: lookup, IgnoreBlankEnv: true})
	if err != nil || c.Name != "def" || c.Debug || c.Timeout != 5*time.Second || c.Port != 7 {
		t.Fatalf("%v %+v", err, c)
	}
	p := write(t, t.TempDir(), ".env", "NAME=\nDEBUG=\n")
	c, err = Load[dotCfg](Options{File: p, LookupEnv: noEnv, IgnoreBlankEnv: true})
	if err != nil || c.Name != "def" {
		t.Fatalf("blank .env: %v %+v", err, c)
	}
}

func TestTextUnmarshalerSlices(t *testing.T) {
	lookup := func(k string) (string, bool) {
		if k == "PROXIES" {
			return "10.0.0.0/8, 192.168.1.0/24", true
		}
		return "", false
	}
	c, err := Load[dotCfg](Options{LookupEnv: lookup})
	if err != nil || len(c.Proxies) != 2 || c.Proxies[1] != netip.MustParsePrefix("192.168.1.0/24") {
		t.Fatalf("%v %+v", err, c.Proxies)
	}
	jsonLookup := func(string) (string, bool) { return `["172.16.0.0/12"]`, true }
	type j struct {
		P []netip.Prefix `env:"P"`
	}
	if r, err := Load[j](Options{LookupEnv: jsonLookup}); err != nil || len(r.P) != 1 {
		t.Fatalf("json form: %v %+v", err, r)
	}
	bad := func(string) (string, bool) { return "10.0.0.0/8,not-a-cidr-secret", true }
	_, err = Load[j](Options{LookupEnv: bad})
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("bad element: %v", err)
	}
	empty := func(string) (string, bool) { return "", true }
	if r, err := Load[j](Options{LookupEnv: empty}); err != nil || len(r.P) != 0 {
		t.Fatalf("empty: %v %+v", err, r)
	}
}

func TestDetectFormat(t *testing.T) {
	cases := map[string]Format{".env": FormatDotEnv, "/etc/vouch/vouch.env": FormatDotEnv, ".env.local": FormatDotEnv, "a.yaml": FormatYAML, "a.json": FormatJSON, "config": FormatJSON}
	for p, want := range cases {
		if got := detectFormat(p, FormatAuto); got != want {
			t.Errorf("%s: %s", p, got)
		}
	}
	if detectFormat("x.json", FormatYAML) != FormatYAML {
		t.Fatal("explicit wins")
	}
}
