package authutil

import (
	"errors"
	"strings"
	"testing"
	"time"
)

var fast = Params{Memory: 64, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}

func hasher(t *testing.T, p Params) *PasswordHasher {
	t.Helper()
	h, err := NewPasswordHasher(p)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestPasswordRoundTripAndFormat(t *testing.T) {
	h := hasher(t, fast)
	enc, err := h.Hash("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(enc, "$argon2id$v=19$m=64,t=1,p=1$") || strings.Count(enc, "$") != 5 {
		t.Fatalf("not PHC: %s", enc)
	}
	if ok, err := h.Verify("correct horse", enc); !ok || err != nil {
		t.Fatalf("verify: %v %v", ok, err)
	}
	if ok, err := h.Verify("wrong", enc); ok || err != nil {
		t.Fatalf("wrong password: %v %v", ok, err)
	}
	enc2, _ := h.Hash("correct horse")
	if enc == enc2 {
		t.Fatal("salts must differ")
	}
	if ok, _ := h.Verify("", enc); ok {
		t.Fatal("empty password")
	}
}

func TestKnownVectorCompatibility(t *testing.T) {
	// Reference-implementation vector (also used by golang.org/x/crypto/argon2):
	// argon2id, password "password", salt "somesalt", t=1, m=64 KiB, p=1, 24-byte tag.
	const ref = "$argon2id$v=19$m=64,t=1,p=1$c29tZXNhbHQ$ZVrRXqxlLcWfcXCnMyv0m4Rpvh/bnCi7"
	ok, err := hasher(t, fast).Verify("password", ref)
	if err != nil || !ok {
		t.Fatalf("reference vector rejected: %v %v", ok, err)
	}
	if ok, _ := hasher(t, fast).Verify("Password", ref); ok {
		t.Fatal("wrong password matched reference vector")
	}
}

func TestMalformedHashes(t *testing.T) {
	h := hasher(t, fast)
	valid, _ := h.Hash("x")
	for _, bad := range []string{
		"", "plaintext", "$argon2i$v=19$m=64,t=1,p=1$c2FsdHNhbHRzYWx0$a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5",
		"$argon2id$v=18$m=64,t=1,p=1$c2FsdHNhbHRzYWx0$a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5",
		"$argon2id$v=19$m=64,t=1$c2FsdHNhbHRzYWx0$a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5",
		"$argon2id$v=19$m=64,t=1,p=1,x=2$c2FsdHNhbHRzYWx0$a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5",
		"$argon2id$v=19$m=notnum,t=1,p=1$c2FsdHNhbHRzYWx0$a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5",
		"$argon2id$v=19$m=64,t=1,p=1$!!!$a2V5",
		// resource-exhaustion attempts must be refused before hashing
		"$argon2id$v=19$m=4294967295,t=1,p=1$c2FsdHNhbHRzYWx0$a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5",
		"$argon2id$v=19$m=64,t=4294967295,p=1$c2FsdHNhbHRzYWx0$a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5",
		"$argon2id$v=19$m=64,t=1,p=0$c2FsdHNhbHRzYWx0$a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5",
		valid + "$extra",
	} {
		start := time.Now()
		ok, err := h.Verify("x", bad)
		if ok || !errors.Is(err, ErrInvalidHash) {
			t.Errorf("%q: ok=%v err=%v", bad, ok, err)
		}
		if time.Since(start) > time.Second {
			t.Errorf("%q: took too long, parameters not bounded", bad)
		}
	}
}

func TestNeedsRehashAndParamValidation(t *testing.T) {
	weak := hasher(t, fast)
	strong := hasher(t, Params{Memory: 128, Time: 2, Threads: 1, SaltLen: 16, KeyLen: 32})
	old, _ := weak.Hash("pw")
	if !strong.NeedsRehash(old) || weak.NeedsRehash(old) {
		t.Fatal("rehash detection")
	}
	if ok, _ := strong.Verify("pw", old); !ok {
		t.Fatal("old hashes must verify with stored parameters")
	}
	cur, _ := strong.Hash("pw")
	if strong.NeedsRehash(cur) || !strong.NeedsRehash("garbage") {
		t.Fatal("current/garbage")
	}
	for _, p := range []Params{{}, {Memory: 1, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}, {Memory: 64, Time: 0, Threads: 1, SaltLen: 16, KeyLen: 32}, {Memory: 64, Time: 1, Threads: 1, SaltLen: 4, KeyLen: 32}, {Memory: 64, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 8}, {Memory: 1 << 30, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}} {
		if _, err := NewPasswordHasher(p); err == nil {
			t.Errorf("accepted %+v", p)
		}
	}
}

func TestDummyVerifyCostsLikeVerify(t *testing.T) {
	h := hasher(t, Params{Memory: 8 * 1024, Time: 2, Threads: 1, SaltLen: 16, KeyLen: 32})
	enc, _ := h.Hash("pw")
	h.DummyVerify("warm") // builds the dummy hash once
	measure := func(f func()) time.Duration {
		best := time.Hour
		for i := 0; i < 3; i++ {
			s := time.Now()
			f()
			if d := time.Since(s); d < best {
				best = d
			}
		}
		return best
	}
	real := measure(func() { _, _ = h.Verify("nope", enc) })
	dummy := measure(func() {
		if h.DummyVerify("nope") {
			t.Error("dummy must be false")
		}
	})
	ratio := float64(dummy) / float64(real)
	if ratio < 0.4 || ratio > 2.5 {
		t.Fatalf("dummy %v vs real %v", dummy, real)
	}
}

func TestPackageLevelDefaults(t *testing.T) {
	enc, err := HashPassword("pw")
	if err != nil || !strings.Contains(enc, "m=65536,t=3,p=2") {
		t.Fatalf("%s %v", enc, err)
	}
	if ok, err := VerifyPassword("pw", enc); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if DummyVerify("pw") {
		t.Fatal("dummy")
	}
}

func TestTokens(t *testing.T) {
	a, err := NewToken(32)
	if err != nil || len(a) != 43 || strings.ContainsAny(a, "+/=") {
		t.Fatalf("%q %v", a, err)
	}
	b, _ := NewToken(32)
	if a == b {
		t.Fatal("tokens repeat")
	}
	if _, err := NewToken(8); err == nil {
		t.Fatal("weak token accepted")
	}
	p, err := NewPrefixedToken("vmcp_", 24)
	if err != nil || !strings.HasPrefix(p, "vmcp_") || !HasPrefix(p, "vmcp_") || HasPrefix("vmcp_", "vmcp_") || HasPrefix("x", "vmcp_") {
		t.Fatalf("%q %v", p, err)
	}
	if _, err := NewPrefixedToken("bad prefix!", 24); err == nil {
		t.Fatal("prefix")
	}
	if _, err := RandomBytes(0); err == nil {
		t.Fatal("zero length")
	}
	if SHA256Hex("abc") != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatal("sha256 vector")
	}
	if !SecureEqual("same", "same") || SecureEqual("same", "other") || SecureEqual("a", "") || !SecureEqual("", "") {
		t.Fatal("SecureEqual")
	}
}

func TestPKCE(t *testing.T) {
	// RFC 7636 appendix B
	const verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	const challenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	if PKCEChallengeS256(verifier) != challenge || !VerifyPKCES256(verifier, challenge) {
		t.Fatal("RFC 7636 vector")
	}
	if VerifyPKCES256(verifier, "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cX") || VerifyPKCES256(verifier+"x", challenge) {
		t.Fatal("tampering accepted")
	}
	for _, v := range []string{"short", strings.Repeat("a", 129), strings.Repeat("a", 42) + "!", strings.Repeat("a", 42) + " "} {
		if VerifyPKCES256(v, PKCEChallengeS256(v)) {
			t.Errorf("invalid verifier %q accepted", v)
		}
	}
	nv, err := NewPKCEVerifier()
	if err != nil || len(nv) != 43 || !VerifyPKCES256(nv, PKCEChallengeS256(nv)) {
		t.Fatal(nv, err)
	}
}

func TestValidateRedirect(t *testing.T) {
	allowed := []string{"app.example.com", "*.corp.example.com", "localhost:3000"}
	good := []string{
		"/", "/dashboard", "/a/b?x=1#frag", "/path//with//double",
		"https://app.example.com/home", "HTTPS://APP.EXAMPLE.COM/x", "http://a.corp.example.com:8080/x", "https://x.y.corp.example.com",
		"http://localhost:3000/cb",
	}
	for _, g := range good {
		if got, err := ValidateRedirect(g, allowed...); err != nil || got != g {
			t.Errorf("rejected good %q: %v", g, err)
		}
	}
	bad := []string{
		"", " /x", "/x ", "//evil.com", "//evil.com/path", "///evil.com", "/\\evil.com", "\\\\evil.com", "/\\/evil.com",
		"/%5Cevil.com", "/%5cevil.com", "/%2f%2fevil.com", "/%2Fevil.com", "/\t/evil.com", "/\n/evil.com", "/\r\n//evil.com", "\t//evil.com",
		"javascript:alert(1)", "JaVaScRiPt:alert(1)", "data:text/html,x", "vbscript:x", "file:///etc/passwd", "ftp://app.example.com/",
		"https://evil.com", "https://app.example.com.evil.com", "https://evilapp.example.com", "https://app.example.com@evil.com",
		"https://evil.com@app.example.com", "https://user:pw@app.example.com", "https://corp.example.com", "https://evilcorp.example.com",
		"https://corp.example.com.evil.com", "https://app.example.com:8443", "http://localhost:3001", "http://localhost",
		"https:app.example.com", "https:/app.example.com", "mailto:a@b.c", "http://[::1]/", "relative/path", "?x=1", "#frag",
		"https://app.example.com\\@evil.com", "https://app.example.com%00.evil.com", "/\x00", "/" + strings.Repeat("a", 3000),
	}
	for _, b := range bad {
		if got, err := ValidateRedirect(b, allowed...); err == nil {
			t.Errorf("accepted unsafe %q -> %q", b, got)
		}
	}
	if _, err := ValidateRedirect("https://anything.com"); err == nil {
		t.Fatal("no allow list means no absolute URLs")
	}
	if _, err := ValidateRedirect("https://a.example.com", "*."); err == nil {
		t.Fatal("degenerate wildcard")
	}
	if SafeRedirect("//evil.com", "/home") != "/home" || SafeRedirect("/ok", "/home") != "/ok" || SafeRedirect("https://app.example.com/x", "/", "app.example.com") != "https://app.example.com/x" {
		t.Fatal("SafeRedirect")
	}
}

func FuzzValidateRedirect(f *testing.F) {
	for _, s := range []string{"/", "//evil.com", "https://app.example.com/x", "/\\evil", "javascript:1", "/%5c"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got, err := ValidateRedirect(s, "app.example.com", "*.corp.example.com")
		if err != nil {
			return
		}
		// Every accepted value is either a plain absolute path or an allow-listed http(s) URL.
		if got != s {
			t.Fatalf("value changed: %q -> %q", s, got)
		}
		if strings.HasPrefix(s, "/") {
			if strings.HasPrefix(s, "//") || strings.ContainsAny(s, "\\\t\r\n") {
				t.Fatalf("unsafe path accepted: %q", s)
			}
			return
		}
		ls := strings.ToLower(s)
		if !strings.HasPrefix(ls, "https://") && !strings.HasPrefix(ls, "http://") {
			t.Fatalf("unsafe scheme accepted: %q", s)
		}
	})
}
