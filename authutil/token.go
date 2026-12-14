package authutil

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
)

// RandomBytes returns n bytes from crypto/rand.
func RandomBytes(n int) ([]byte, error) {
	if n < 1 || n > 1<<16 {
		return nil, errors.New("authutil: invalid random length")
	}
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	return b, nil
}

// NewToken returns nBytes of randomness as unpadded base64url (URL, header and
// cookie safe). 32 bytes gives 256 bits; fewer than 16 is rejected.
func NewToken(nBytes int) (string, error) {
	if nBytes < 16 {
		return "", errors.New("authutil: token needs at least 16 bytes of entropy")
	}
	b, err := RandomBytes(nBytes)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// NewPrefixedToken returns prefix+token, e.g. "vmcp_..." or "sk-...", so leaked
// tokens are recognizable by secret scanners and redaction patterns. prefix must
// consist of letters, digits, '_' or '-'.
func NewPrefixedToken(prefix string, nBytes int) (string, error) {
	for _, c := range prefix {
		if !(c == '_' || c == '-' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return "", errors.New("authutil: invalid token prefix")
		}
	}
	t, err := NewToken(nBytes)
	if err != nil {
		return "", err
	}
	return prefix + t, nil
}

// HasPrefix reports whether token starts with prefix and has a non-empty body,
// a cheap pre-check before hashing and looking the token up.
func HasPrefix(token, prefix string) bool {
	return strings.HasPrefix(token, prefix) && len(token) > len(prefix)
}

// SHA256Hex is the lowercase hex SHA-256 digest of s. Store this instead of
// high-entropy API tokens or session IDs, so a database leak does not reveal
// usable credentials. (For low-entropy secrets such as passwords use
// PasswordHasher.)
func SHA256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// SecureEqual compares two strings in constant time with respect to their
// content and length (both are hashed first).
func SecureEqual(a, b string) bool {
	ha, hb := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}

// NewPKCEVerifier returns a 43-character code_verifier (RFC 7636) built from 32
// random bytes.
func NewPKCEVerifier() (string, error) { return NewToken(32) }

// PKCEChallengeS256 computes BASE64URL(SHA256(verifier)) per RFC 7636.
func PKCEChallengeS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// VerifyPKCES256 checks a code_verifier against the stored code_challenge. It
// enforces the RFC 7636 verifier grammar (43–128 unreserved characters) and
// compares in constant time.
func VerifyPKCES256(verifier, challenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	for i := 0; i < len(verifier); i++ {
		c := verifier[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~') {
			return false
		}
	}
	return subtle.ConstantTimeCompare([]byte(PKCEChallengeS256(verifier)), []byte(challenge)) == 1
}
