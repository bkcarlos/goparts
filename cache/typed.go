package cache

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

type typedEntry[V any] struct {
	value            V
	expires, created time.Time
}

type typedFlight[V any] struct {
	done  chan struct{}
	value V
	err   error
}

// MemoryTyped is a process-local, zero-serialization TTL cache with capacity
// eviction and singleflight loading. Reads share an RWMutex.
//
// Values are stored and returned by reference, with no copy: treat them as
// immutable (replace, never mutate in place), or store pointers/clones yourself.
// Use Store (byte-level, Memory/File/Redis) when values must cross processes.
type MemoryTyped[K comparable, V any] struct {
	mu      sync.RWMutex
	entries map[K]typedEntry[V]
	max     int
	now     func() time.Time
	flights map[K]*typedFlight[V]
	fmu     sync.Mutex
}

// NewMemoryTyped creates a cache; maxEntries 0 means 1024.
func NewMemoryTyped[K comparable, V any](maxEntries int) (*MemoryTyped[K, V], error) {
	if maxEntries == 0 {
		maxEntries = 1024
	}
	if maxEntries < 1 {
		return nil, errors.New("cache: invalid capacity")
	}
	return &MemoryTyped[K, V]{entries: map[K]typedEntry[V]{}, max: maxEntries, now: time.Now, flights: map[K]*typedFlight[V]{}}, nil
}

func (e typedEntry[V]) expired(now time.Time) bool {
	return !e.expires.IsZero() && !now.Before(e.expires)
}

// Get returns the cached value without copying it.
func (m *MemoryTyped[K, V]) Get(key K) (V, bool) {
	var zero V
	m.mu.RLock()
	e, ok := m.entries[key]
	m.mu.RUnlock()
	if !ok {
		return zero, false
	}
	if e.expired(m.now()) {
		m.mu.Lock()
		if cur, ok := m.entries[key]; ok && cur.expired(m.now()) {
			delete(m.entries, key)
		}
		m.mu.Unlock()
		return zero, false
	}
	return e.value, true
}

// Set stores value; ttl 0 never expires, negative ttl is an error.
func (m *MemoryTyped[K, V]) Set(key K, value V, ttl time.Duration) error {
	if ttl < 0 {
		return errors.New("cache: negative TTL")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if _, ok := m.entries[key]; !ok && len(m.entries) >= m.max {
		var oldest K
		var when time.Time
		found := false
		for k, e := range m.entries {
			if e.expired(now) { // expired entries go first
				oldest, found = k, true
				break
			}
			if !found || e.created.Before(when) {
				oldest, when, found = k, e.created, true
			}
		}
		if found {
			delete(m.entries, oldest)
		}
	}
	e := typedEntry[V]{value: value, created: now}
	if ttl > 0 {
		e.expires = now.Add(ttl)
	}
	m.entries[key] = e
	return nil
}

// Delete removes key.
func (m *MemoryTyped[K, V]) Delete(key K) {
	m.mu.Lock()
	delete(m.entries, key)
	m.mu.Unlock()
}

// Len counts stored entries, including expired ones not yet reaped.
func (m *MemoryTyped[K, V]) Len() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.entries)
}

// GetOrLoad returns the cached value or runs fetch once per key at a time;
// concurrent callers share the result. The initiating caller's ctx governs fetch,
// waiters may cancel independently, errors are not cached, and a panic in fetch
// becomes an error. fetch must not request the same key recursively.
func (m *MemoryTyped[K, V]) GetOrLoad(ctx context.Context, key K, ttl time.Duration, fetch func(context.Context) (V, error)) (V, error) {
	var zero V
	if ctx == nil || fetch == nil {
		return zero, errors.New("cache: context/fetch required")
	}
	if v, ok := m.Get(key); ok {
		return v, nil
	}
	m.fmu.Lock()
	if f, ok := m.flights[key]; ok {
		m.fmu.Unlock()
		select {
		case <-ctx.Done():
			return zero, ctx.Err()
		case <-f.done:
			return f.value, f.err
		}
	}
	f := &typedFlight[V]{done: make(chan struct{})}
	m.flights[key] = f
	m.fmu.Unlock()
	defer func() {
		m.fmu.Lock()
		delete(m.flights, key)
		m.fmu.Unlock()
		close(f.done)
	}()
	func() {
		defer func() {
			if recover() != nil {
				f.value, f.err = zero, errors.New("cache: fetch panicked")
			}
		}()
		if v, ok := m.Get(key); ok { // filled between the miss and taking the flight
			f.value = v
			return
		}
		f.value, f.err = fetch(ctx)
		if f.err == nil {
			f.err = m.Set(key, f.value, ttl)
		}
	}()
	return f.value, f.err
}

// CodecLoader adds encoding and coalesced loading on top of any Store (Memory,
// File, Redis) so business code works with T instead of []byte. Corrupt or
// outdated stored bytes are deleted and refetched automatically. Each caller
// decodes its own copy, so results are never shared between goroutines.
type CodecLoader[T any] struct {
	loader    Loader
	marshal   func(T) ([]byte, error)
	unmarshal func([]byte) (T, error)
}

// CodecOption customizes a CodecLoader.
type CodecOption[T any] func(*CodecLoader[T])

// WithCodec replaces the default JSON encoding (e.g. with gob or protobuf).
func WithCodec[T any](marshal func(T) ([]byte, error), unmarshal func([]byte) (T, error)) CodecOption[T] {
	return func(c *CodecLoader[T]) {
		if marshal != nil && unmarshal != nil {
			c.marshal, c.unmarshal = marshal, unmarshal
		}
	}
}

// NewCodecLoader wraps store; the default codec is encoding/json.
func NewCodecLoader[T any](store Store, opts ...CodecOption[T]) (*CodecLoader[T], error) {
	if store == nil {
		return nil, errors.New("cache: store required")
	}
	c := &CodecLoader[T]{
		marshal: func(v T) ([]byte, error) { return json.Marshal(v) },
		unmarshal: func(b []byte) (T, error) {
			var v T
			err := json.Unmarshal(b, &v)
			return v, err
		},
	}
	c.loader.Store = store
	for _, o := range opts {
		if o != nil {
			o(c)
		}
	}
	return c, nil
}

// LoadOrFetch returns the cached value or fetches, encodes, stores and returns it.
// Concurrent misses for a key share one fetch (see Loader.LoadOrFetch).
func (c *CodecLoader[T]) LoadOrFetch(ctx context.Context, key string, ttl time.Duration, fetch func(context.Context) (T, error)) (T, error) {
	var zero T
	if fetch == nil {
		return zero, errors.New("cache: fetch required")
	}
	encoded := func(ctx context.Context) ([]byte, error) {
		v, err := fetch(ctx)
		if err != nil {
			return nil, err
		}
		return c.marshal(v)
	}
	for attempt := 0; ; attempt++ {
		b, err := c.loader.LoadOrFetch(ctx, key, ttl, encoded)
		if err != nil {
			return zero, err
		}
		v, err := c.unmarshal(b)
		if err == nil {
			return v, nil
		}
		if attempt > 0 {
			return zero, errors.New("cache: decode failed")
		}
		// Bad bytes (schema change, truncation): drop them and refetch once.
		if derr := c.loader.Store.Delete(ctx, key); derr != nil {
			return zero, derr
		}
	}
}

// Get decodes a stored value; a corrupt entry is deleted and reported as a miss.
func (c *CodecLoader[T]) Get(ctx context.Context, key string) (T, bool, error) {
	var zero T
	b, ok, err := c.loader.Store.Get(ctx, key)
	if err != nil || !ok {
		return zero, false, err
	}
	v, err := c.unmarshal(b)
	if err != nil {
		if derr := c.loader.Store.Delete(ctx, key); derr != nil {
			return zero, false, derr
		}
		return zero, false, nil
	}
	return v, true, nil
}

// Set encodes and stores v.
func (c *CodecLoader[T]) Set(ctx context.Context, key string, v T, ttl time.Duration) error {
	b, err := c.marshal(v)
	if err != nil {
		return err
	}
	return c.loader.Store.Set(ctx, key, b, ttl)
}

// Delete removes key from the underlying Store.
func (c *CodecLoader[T]) Delete(ctx context.Context, key string) error {
	return c.loader.Store.Delete(ctx, key)
}
