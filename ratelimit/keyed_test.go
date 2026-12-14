package ratelimit

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newKeyed(t *testing.T, mode Mode, limit int, window time.Duration) (*Keyed, *clock) {
	t.Helper()
	c := &clock{t: time.Unix(1_000_000, 0)}
	k, err := NewKeyed(KeyedConfig{Limit: limit, Window: window, Mode: mode, Now: c.now})
	if err != nil {
		t.Fatal(err)
	}
	return k, c
}

func TestKeyedValidation(t *testing.T) {
	for _, cfg := range []KeyedConfig{{}, {Limit: 1}, {Limit: 0, Window: time.Second}, {Limit: 1, Window: time.Second, Mode: 9}} {
		if _, err := NewKeyed(cfg); err == nil {
			t.Fatalf("%+v accepted", cfg)
		}
	}
}

func TestKeyedCheckDoesNotConsumeAndResetClears(t *testing.T) {
	for _, mode := range []Mode{SlidingWindow, FixedWindow} {
		k, _ := newKeyed(t, mode, 3, time.Minute)
		for i := 0; i < 100; i++ {
			if !k.Allow("ip") {
				t.Fatal("check consumed budget")
			}
		}
		k.Record("ip")
		k.Record("ip")
		if !k.Allow("ip") || k.Count("ip") != 2 {
			t.Fatal("below limit must allow")
		}
		k.Record("ip")
		ok, retry := k.Check("ip")
		if ok || retry <= 0 || retry > time.Minute {
			t.Fatalf("mode %d: %v %v", mode, ok, retry)
		}
		if !k.Allow("other") {
			t.Fatal("keys must be independent")
		}
		k.Reset("ip")
		if !k.Allow("ip") || k.Count("ip") != 0 {
			t.Fatal("reset failed")
		}
	}
}

func TestKeyedSlidingExpiresGradually(t *testing.T) {
	k, c := newKeyed(t, SlidingWindow, 2, 10*time.Second)
	k.Record("a") // t0
	c.add(6 * time.Second)
	k.Record("a") // t6
	if k.Allow("a") {
		t.Fatal("limit reached")
	}
	c.add(5 * time.Second) // t11: first expired
	if !k.Allow("a") || k.Count("a") != 1 {
		t.Fatalf("sliding: %d", k.Count("a"))
	}
	k.Record("a")
	_, retry := k.Check("a")
	if retry != 5*time.Second { // oldest is t6 -> frees at t16, now t11
		t.Fatalf("retry %v", retry)
	}
}

func TestKeyedSlidingBoundedMemoryWhenHammered(t *testing.T) {
	k, c := newKeyed(t, SlidingWindow, 3, time.Minute)
	for i := 0; i < 10000; i++ {
		k.Record("a")
		c.add(time.Millisecond)
	}
	k.mu.Lock()
	n := len(k.state["a"].hits)
	k.mu.Unlock()
	if n != 3 || k.Allow("a") {
		t.Fatalf("hits %d", n)
	}
}

func TestKeyedFixedWindowResets(t *testing.T) {
	k, c := newKeyed(t, FixedWindow, 2, time.Minute)
	k.Record("a")
	c.add(30 * time.Second)
	k.Record("a")
	if k.Allow("a") {
		t.Fatal("blocked expected")
	}
	_, retry := k.Check("a")
	if retry != 30*time.Second {
		t.Fatalf("retry %v", retry)
	}
	c.add(30 * time.Second)
	if !k.Allow("a") || k.Count("a") != 0 {
		t.Fatal("window should reset")
	}
}

func TestKeyedTake(t *testing.T) {
	k, _ := newKeyed(t, SlidingWindow, 2, time.Minute)
	for i := 0; i < 2; i++ {
		if ok, _ := k.Take("a"); !ok {
			t.Fatal("take denied early")
		}
	}
	ok, retry := k.Take("a")
	if ok || retry <= 0 || k.Count("a") != 2 {
		t.Fatalf("%v %v %d", ok, retry, k.Count("a"))
	}
}

func TestKeyedLazyAndExplicitCleanup(t *testing.T) {
	k, c := newKeyed(t, SlidingWindow, 2, time.Minute)
	for i := 0; i < 50; i++ {
		k.Record(fmt.Sprintf("ip-%d", i))
	}
	if k.Len() != 50 {
		t.Fatal(k.Len())
	}
	c.add(2 * time.Minute)
	k.Record("fresh") // lazy sweep on write
	if k.Len() != 1 {
		t.Fatalf("lazy sweep left %d", k.Len())
	}
	c.add(2 * time.Minute)
	if k.Cleanup() != 1 || k.Len() != 0 {
		t.Fatal("explicit cleanup")
	}
}

func TestKeyedConcurrent(t *testing.T) {
	k, _ := newKeyed(t, SlidingWindow, 1000, time.Hour)
	var wg sync.WaitGroup
	allowed := make(chan bool, 4000)
	for g := 0; g < 40; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				ok, _ := k.Take("shared")
				allowed <- ok
			}
		}()
	}
	wg.Wait()
	close(allowed)
	n := 0
	for ok := range allowed {
		if ok {
			n++
		}
	}
	if n != 1000 {
		t.Fatalf("took %d, want exactly 1000", n)
	}
}
