package ratelimit

import (
	"errors"
	"sync"
	"time"
)

// Mode selects how a Keyed limiter counts events.
type Mode int

const (
	// SlidingWindow counts events in the last Window; it is exact and has no
	// boundary bursts. Memory is at most Limit timestamps per active key.
	SlidingWindow Mode = iota
	// FixedWindow counts events since the first event of the current window and
	// resets all at once; it needs O(1) memory per key but allows 2x bursts at
	// window boundaries.
	FixedWindow
)

// KeyedConfig configures NewKeyed.
type KeyedConfig struct {
	// Limit is the number of recorded events per key and Window that are
	// tolerated; the (Limit+1)th is blocked. Must be >= 1.
	Limit  int
	Window time.Duration
	Mode   Mode
	// Now is injectable for tests; nil means time.Now.
	Now func() time.Time
}

type keyState struct {
	hits  []time.Time // sliding: oldest first, at most Limit entries
	start time.Time   // fixed: window start
	count int         // fixed
}

// Keyed limits events per key (IP, IP+username, tenant). Unlike Bucket, checking
// and accounting are separate, which fits brute-force protection:
//
//	if ok, retry := k.Check(key); !ok { reject with Retry-After }
//	if loginFailed { k.Record(key) } else { k.Reset(key) }
//
// Allow/Check never consume budget; Record does; Take does both atomically for
// plain API rate limiting. Expired keys are removed lazily (every Window on
// writes) and by Cleanup/Sweep, so memory is bounded by the keys active within
// one Window. It is safe for concurrent use.
type Keyed struct {
	mu        sync.Mutex
	cfg       KeyedConfig
	state     map[string]*keyState
	lastSweep time.Time
}

// NewKeyed validates cfg and returns a Keyed limiter.
func NewKeyed(cfg KeyedConfig) (*Keyed, error) {
	if cfg.Limit < 1 || cfg.Window <= 0 || (cfg.Mode != SlidingWindow && cfg.Mode != FixedWindow) {
		return nil, errors.New("ratelimit: invalid keyed limit/window/mode")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Keyed{cfg: cfg, state: map[string]*keyState{}, lastSweep: cfg.Now()}, nil
}

// prune drops expired data of s and reports whether s is now empty.
func (k *Keyed) prune(s *keyState, now time.Time) bool {
	if k.cfg.Mode == FixedWindow {
		if !now.Before(s.start.Add(k.cfg.Window)) {
			s.count = 0
		}
		return s.count == 0
	}
	cut := now.Add(-k.cfg.Window)
	i := 0
	for i < len(s.hits) && !s.hits[i].After(cut) {
		i++
	}
	if i > 0 {
		s.hits = append(s.hits[:0], s.hits[i:]...)
	}
	return len(s.hits) == 0
}

func (k *Keyed) count(s *keyState) int {
	if k.cfg.Mode == FixedWindow {
		return s.count
	}
	return len(s.hits)
}

// retryAfter is how long until one more event fits. s must be pruned.
func (k *Keyed) retryAfter(s *keyState, now time.Time) time.Duration {
	var until time.Time
	if k.cfg.Mode == FixedWindow {
		until = s.start.Add(k.cfg.Window)
	} else {
		until = s.hits[0].Add(k.cfg.Window)
	}
	if d := until.Sub(now); d > 0 {
		return d
	}
	return time.Nanosecond
}

func (k *Keyed) maybeSweep(now time.Time) {
	if now.Sub(k.lastSweep) >= k.cfg.Window {
		k.sweep(now)
	}
}

func (k *Keyed) sweep(now time.Time) int {
	removed := 0
	for key, s := range k.state {
		if k.prune(s, now) {
			delete(k.state, key)
			removed++
		}
	}
	k.lastSweep = now
	return removed
}

// Check reports whether key may proceed, without consuming budget. When it
// returns false, retryAfter says when the key becomes allowed again.
func (k *Keyed) Check(key string) (allowed bool, retryAfter time.Duration) {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := k.cfg.Now()
	s, ok := k.state[key]
	if !ok {
		return true, 0
	}
	if k.prune(s, now) {
		delete(k.state, key)
		return true, 0
	}
	if k.count(s) < k.cfg.Limit {
		return true, 0
	}
	return false, k.retryAfter(s, now)
}

// Allow is Check without the duration.
func (k *Keyed) Allow(key string) bool { ok, _ := k.Check(key); return ok }

// Count returns the events currently inside the window for key.
func (k *Keyed) Count(key string) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	s, ok := k.state[key]
	if !ok || k.prune(s, k.cfg.Now()) {
		delete(k.state, key)
		return 0
	}
	return k.count(s)
}

func (k *Keyed) record(key string, now time.Time) *keyState {
	k.maybeSweep(now)
	s, ok := k.state[key]
	if !ok {
		s = &keyState{}
		k.state[key] = s
	} else {
		k.prune(s, now)
	}
	if k.cfg.Mode == FixedWindow {
		if s.count == 0 {
			s.start = now
		}
		if s.count < k.cfg.Limit+1 { // saturate, no need to grow further
			s.count++
		}
		return s
	}
	if len(s.hits) >= k.cfg.Limit {
		// Keep only the newest Limit entries; the key stays blocked until the
		// oldest of them expires, and memory stays bounded.
		s.hits = append(s.hits[:0], s.hits[1:]...)
	}
	s.hits = append(s.hits, now)
	return s
}

// Record counts one event (typically a failed login) for key.
func (k *Keyed) Record(key string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.record(key, k.cfg.Now())
}

// Take atomically checks and records: it consumes budget and returns true when
// key is below Limit, otherwise it records nothing and returns false with the
// wait time. Use it for ordinary per-key API rate limiting.
func (k *Keyed) Take(key string) (allowed bool, retryAfter time.Duration) {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := k.cfg.Now()
	if s, ok := k.state[key]; ok && !k.prune(s, now) && k.count(s) >= k.cfg.Limit {
		return false, k.retryAfter(s, now)
	}
	k.record(key, now)
	return true, 0
}

// Reset forgets key, e.g. after a successful login.
func (k *Keyed) Reset(key string) {
	k.mu.Lock()
	delete(k.state, key)
	k.mu.Unlock()
}

// Len returns the number of tracked keys, including not yet swept expired ones.
func (k *Keyed) Len() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.state)
}

// Cleanup removes expired keys now and returns how many were dropped. Call it
// from a ticker (e.g. a lifecycle task) if writes may stop for long periods.
func (k *Keyed) Cleanup() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.sweep(k.cfg.Now())
}
