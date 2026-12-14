package cache

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type app struct {
	ID   int
	Name string
}

func TestMemoryTypedBasics(t *testing.T) {
	m, err := NewMemoryTyped[string, []app](2)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1000, 0)
	m.now = func() time.Time { return now }
	list := []app{{1, "a"}}
	_ = m.Set("k", list, time.Minute)
	got, ok := m.Get("k")
	if !ok || &got[0] != &list[0] {
		t.Fatal("must return the same backing array (zero copy)")
	}
	now = now.Add(2 * time.Minute)
	if _, ok := m.Get("k"); ok || m.Len() != 0 {
		t.Fatal("expired entry must miss and be reaped")
	}
	if m.Set("x", nil, -1) == nil {
		t.Fatal("negative ttl")
	}
	if _, err := NewMemoryTyped[string, int](-1); err == nil {
		t.Fatal("capacity")
	}
}

func TestMemoryTypedEviction(t *testing.T) {
	m, _ := NewMemoryTyped[int, int](2)
	now := time.Unix(1, 0)
	m.now = func() time.Time { now = now.Add(time.Second); return now }
	_ = m.Set(1, 1, 0)
	_ = m.Set(2, 2, 0)
	_ = m.Set(3, 3, 0) // evicts oldest (1)
	if _, ok := m.Get(1); ok {
		t.Fatal("oldest should be evicted")
	}
	if _, ok := m.Get(2); !ok {
		t.Fatal("2 kept")
	}
	_ = m.Set(2, 22, 0) // overwrite never evicts
	if v, _ := m.Get(3); v != 3 || m.Len() != 2 {
		t.Fatal("overwrite evicted")
	}
}

func TestMemoryTypedGetOrLoadSingleflight(t *testing.T) {
	m, _ := NewMemoryTyped[string, int](0)
	var calls atomic.Int32
	release := make(chan struct{})
	var wg sync.WaitGroup
	results := make(chan int, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, err := m.GetOrLoad(context.Background(), "k", time.Minute, func(context.Context) (int, error) {
				calls.Add(1)
				<-release
				return 42, nil
			})
			if err != nil {
				t.Error(err)
			}
			results <- v
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if calls.Load() != 1 || len(results) != 20 {
		t.Fatalf("calls %d", calls.Load())
	}
	if v, _ := m.GetOrLoad(context.Background(), "k", 0, func(context.Context) (int, error) { t.Fatal("cached"); return 0, nil }); v != 42 {
		t.Fatal(v)
	}
}

func TestMemoryTypedLoadErrorsAndPanicNotCached(t *testing.T) {
	m, _ := NewMemoryTyped[string, int](0)
	if _, err := m.GetOrLoad(context.Background(), "e", 0, func(context.Context) (int, error) { return 0, errors.New("x") }); err == nil {
		t.Fatal("error lost")
	}
	if _, err := m.GetOrLoad(context.Background(), "p", 0, func(context.Context) (int, error) { panic("boom") }); err == nil {
		t.Fatal("panic lost")
	}
	if v, err := m.GetOrLoad(context.Background(), "p", 0, func(context.Context) (int, error) { return 7, nil }); err != nil || v != 7 {
		t.Fatalf("retry after failure: %v %v", v, err)
	}
	// waiter cancels independently
	release := make(chan struct{})
	started := make(chan struct{})
	go m.GetOrLoad(context.Background(), "slow", 0, func(context.Context) (int, error) { close(started); <-release; return 1, nil })
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := m.GetOrLoad(ctx, "slow", 0, func(context.Context) (int, error) { return 2, nil }); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiter: %v", err)
	}
	close(release)
}

func TestMemoryTypedRace(t *testing.T) {
	m, _ := NewMemoryTyped[int, int](16)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				_ = m.Set(i%32, i, time.Millisecond)
				m.Get(i % 32)
				m.Delete((i + g) % 32)
			}
		}(g)
	}
	wg.Wait()
}

func TestCodecLoaderRoundTripAndSharedFetch(t *testing.T) {
	store, _ := NewMemory(0)
	c, err := NewCodecLoader[[]app](store)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	fetch := func(context.Context) ([]app, error) { calls.Add(1); return []app{{1, "a"}, {2, "b"}}, nil }
	a, err := c.LoadOrFetch(context.Background(), "apps", time.Minute, fetch)
	if err != nil || len(a) != 2 {
		t.Fatalf("%v %v", a, err)
	}
	b, _ := c.LoadOrFetch(context.Background(), "apps", time.Minute, fetch)
	b[0].Name = "mutated"
	again, _, _ := c.Get(context.Background(), "apps")
	if calls.Load() != 1 || again[0].Name != "a" {
		t.Fatal("each caller must get an independent copy and cache must hit")
	}
	if _, err := c.LoadOrFetch(context.Background(), "e", 0, func(context.Context) ([]app, error) { return nil, errors.New("down") }); err == nil {
		t.Fatal("fetch error")
	}
}

func TestCodecLoaderDropsCorruptData(t *testing.T) {
	store, _ := NewMemory(0)
	ctx := context.Background()
	_ = store.Set(ctx, "k", []byte("{not json"), time.Minute)
	c, _ := NewCodecLoader[app](store)
	v, err := c.LoadOrFetch(ctx, "k", time.Minute, func(context.Context) (app, error) { return app{9, "fresh"}, nil })
	if err != nil || v.ID != 9 {
		t.Fatalf("%v %v", v, err)
	}
	raw, _, _ := store.Get(ctx, "k")
	if string(raw) != `{"ID":9,"Name":"fresh"}` {
		t.Fatalf("store not repaired: %s", raw)
	}
	_ = store.Set(ctx, "k2", []byte("garbage"), time.Minute)
	if _, ok, err := c.Get(ctx, "k2"); ok || err != nil {
		t.Fatalf("corrupt Get: %v %v", ok, err)
	}
	if _, ok, _ := store.Get(ctx, "k2"); ok {
		t.Fatal("corrupt entry kept")
	}
}

func TestCodecLoaderCustomCodecAndSetDelete(t *testing.T) {
	store, _ := NewMemory(0)
	c, _ := NewCodecLoader[string](store, WithCodec(
		func(s string) ([]byte, error) { return []byte("v1:" + s), nil },
		func(b []byte) (string, error) {
			if len(b) < 3 || string(b[:3]) != "v1:" {
				return "", errors.New("bad")
			}
			return string(b[3:]), nil
		}))
	ctx := context.Background()
	_ = c.Set(ctx, "a", "hello", 0)
	if v, ok, _ := c.Get(ctx, "a"); !ok || v != "hello" {
		t.Fatal(v)
	}
	_ = c.Delete(ctx, "a")
	if _, ok, _ := c.Get(ctx, "a"); ok {
		t.Fatal("delete")
	}
	if _, err := NewCodecLoader[int](nil); err == nil {
		t.Fatal("nil store")
	}
}
