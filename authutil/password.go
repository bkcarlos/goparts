// Package authutil collects security primitives that authentication code
// repeatedly hand-writes and gets subtly wrong: Argon2id password hashing in PHC
// format with a timing-equalizing dummy verification, secure token generation
// and comparison, PKCE S256, and open-redirect-safe URL validation.
//
// It is not an authentication framework: it stores nothing and makes no policy
// decisions (lockout, session lifetime, password rules).
package authutil

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/crypto/argon2"
)

// ErrInvalidHash is returned by Verify for a stored hash that is not a valid
// supported Argon2id PHC string. It means corrupted data, not a wrong password.
var ErrInvalidHash = errors.New("authutil: invalid password hash")

// Params are the Argon2id cost parameters. Memory is in KiB.
type Params struct {
	Memory  uint32 // KiB
	Time    uint32 // passes
	Threads uint8
	SaltLen uint32 // bytes
	KeyLen  uint32 // bytes
}

// DefaultParams is 64 MiB, 3 passes, 2 lanes: a conservative choice following
// RFC 9106 guidance for interactive logins. Tune Memory/Time against your
// hardware so one hash takes roughly 50–250 ms.
var DefaultParams = Params{Memory: 64 * 1024, Time: 3, Threads: 2, SaltLen: 16, KeyLen: 32}

// Bounds accepted when parsing stored hashes, so a tampered record cannot make
// Verify allocate unbounded memory.
const (
	maxMemoryKiB = 1 << 20 // 1 GiB
	maxTime      = 64
	maxKeyLen    = 1024
)

func (p Params) validate() error {
	if p.Memory < 8*uint32(max8(p.Threads)) || p.Memory > maxMemoryKiB || p.Time < 1 || p.Time > maxTime ||
		p.Threads < 1 || p.SaltLen < 8 || p.SaltLen > 1024 || p.KeyLen < 16 || p.KeyLen > maxKeyLen {
		return errors.New("authutil: invalid argon2 parameters")
	}
	return nil
}

func max8(t uint8) uint8 {
	if t == 0 {
		return 1
	}
	return t
}

// PasswordHasher hashes and verifies passwords with fixed parameters. It is safe
// for concurrent use. Each hash allocates Params.Memory, so bound concurrent
// logins (e.g. with a semaphore) on small machines.
type PasswordHasher struct {
	params Params
	once   sync.Once
	dummy  string
}

// NewPasswordHasher validates p; use DefaultParams for the defaults.
func NewPasswordHasher(p Params) (*PasswordHasher, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	return &PasswordHasher{params: p}, nil
}

// Params returns the configured cost.
func (h *PasswordHasher) Params() Params { return h.params }

// Hash returns a PHC string: $argon2id$v=19$m=65536,t=3,p=2$<salt>$<key>.
func (h *PasswordHasher) Hash(password string) (string, error) {
	salt := make([]byte, h.params.SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("authutil: random salt: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, h.params.Time, h.params.Memory, h.params.Threads, h.params.KeyLen)
	enc := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, h.params.Memory, h.params.Time, h.params.Threads, enc.EncodeToString(salt), enc.EncodeToString(key)), nil
}

type parsedHash struct {
	params Params
	salt   []byte
	key    []byte
}

func parseHash(encoded string) (parsedHash, error) {
	parts := strings.Split(encoded, "$")
	// ["", "argon2id", "v=19", "m=..,t=..,p=..", salt, key]
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return parsedHash{}, ErrInvalidHash
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return parsedHash{}, ErrInvalidHash
	}
	var p Params
	for _, kv := range strings.Split(parts[3], ",") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return parsedHash{}, ErrInvalidHash
		}
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			return parsedHash{}, ErrInvalidHash
		}
		switch k {
		case "m":
			p.Memory = uint32(n)
		case "t":
			p.Time = uint32(n)
		case "p":
			if n > 255 {
				return parsedHash{}, ErrInvalidHash
			}
			p.Threads = uint8(n)
		default:
			return parsedHash{}, ErrInvalidHash
		}
	}
	enc := base64.RawStdEncoding
	salt, err1 := enc.DecodeString(parts[4])
	key, err2 := enc.DecodeString(parts[5])
	if err1 != nil || err2 != nil {
		return parsedHash{}, ErrInvalidHash
	}
	p.SaltLen, p.KeyLen = uint32(len(salt)), uint32(len(key))
	if p.validate() != nil {
		return parsedHash{}, ErrInvalidHash
	}
	return parsedHash{p, salt, key}, nil
}

// Verify checks password against a PHC hash using the parameters stored in the
// hash (so older hashes keep working after you raise the cost) and a constant-time
// comparison. The error is non-nil only for a malformed hash.
func (h *PasswordHasher) Verify(password, encoded string) (bool, error) {
	ph, err := parseHash(encoded)
	if err != nil {
		return false, err
	}
	got := argon2.IDKey([]byte(password), ph.salt, ph.params.Time, ph.params.Memory, ph.params.Threads, ph.params.KeyLen)
	return subtle.ConstantTimeCompare(got, ph.key) == 1, nil
}

// NeedsRehash reports whether encoded was made with weaker parameters than the
// hasher's (or cannot be parsed). After a successful Verify, re-hash and store
// the password when it returns true to migrate users transparently.
func (h *PasswordHasher) NeedsRehash(encoded string) bool {
	ph, err := parseHash(encoded)
	if err != nil {
		return true
	}
	p := ph.params
	return p.Memory < h.params.Memory || p.Time < h.params.Time || p.Threads != h.params.Threads || p.KeyLen < h.params.KeyLen
}

// DummyVerify spends the same CPU and memory as a real Verify and always
// returns false. Call it when the user does not exist (or is disabled) so that
// response time does not reveal which usernames are registered.
func (h *PasswordHasher) DummyVerify(password string) bool {
	h.once.Do(func() {
		salt := make([]byte, h.params.SaltLen)
		_, _ = rand.Read(salt)
		key := argon2.IDKey([]byte("authutil-dummy"), salt, h.params.Time, h.params.Memory, h.params.Threads, h.params.KeyLen)
		enc := base64.RawStdEncoding
		h.dummy = fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, h.params.Memory, h.params.Time, h.params.Threads, enc.EncodeToString(salt), enc.EncodeToString(key))
	})
	_, _ = h.Verify(password, h.dummy)
	return false
}

var (
	defaultOnce   sync.Once
	defaultHasher *PasswordHasher
)

func def() *PasswordHasher {
	defaultOnce.Do(func() { defaultHasher, _ = NewPasswordHasher(DefaultParams) })
	return defaultHasher
}

// HashPassword hashes with DefaultParams.
func HashPassword(password string) (string, error) { return def().Hash(password) }

// VerifyPassword verifies against any valid Argon2id PHC hash.
func VerifyPassword(password, encoded string) (bool, error) { return def().Verify(password, encoded) }

// DummyVerify is PasswordHasher.DummyVerify with DefaultParams.
func DummyVerify(password string) bool { return def().DummyVerify(password) }
