package workerpool

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

type ctxKey struct{}

func TestTrySubmitDropsWhenFullWithoutBlocking(t *testing.T) {
	p, _ := New(1, 1)
	release := make(chan struct{})
	started := make(chan struct{})
	block := func(context.Context) error { close(started); <-release; return nil }
	if err := p.TrySubmit(context.Background(), block); err != nil {
		t.Fatal(err)
	}
	<-started // worker busy
	var ran atomic.Int32
	task := func(context.Context) error { ran.Add(1); return nil }
	if err := p.TrySubmit(context.Background(), task); err != nil { // fills the queue
		t.Fatal(err)
	}
	begin := time.Now()
	if err := p.TrySubmit(context.Background(), task); !errors.Is(err, ErrFull) {
		t.Fatalf("want ErrFull, got %v", err)
	}
	if time.Since(begin) > 100*time.Millisecond {
		t.Fatal("TrySubmit blocked")
	}
	close(release)
	p.Close()
	if err := p.Wait(context.Background()); err != nil || ran.Load() != 1 {
		t.Fatalf("%v %d", err, ran.Load())
	}
	if err := p.TrySubmit(context.Background(), task); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed: %v", err)
	}
}

func TestTrySubmitTaskSurvivesRequestCancelAndKeepsValues(t *testing.T) {
	p, _ := New(1, 4)
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), ctxKey{}, "trace-1"))
	got := make(chan string, 1)
	if err := p.TrySubmit(ctx, func(c context.Context) error {
		if c.Err() != nil {
			got <- "canceled"
			return c.Err()
		}
		v, _ := c.Value(ctxKey{}).(string)
		got <- v
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cancel() // request ends right after enqueue
	p.Close()
	_ = p.Wait(context.Background())
	if v := <-got; v != "trace-1" {
		t.Fatalf("task saw %q", v)
	}
}

func TestSubmitWithSeparatesEnqueueAndTaskContext(t *testing.T) {
	p, _ := New(1, 0)
	release := make(chan struct{})
	started := make(chan struct{})
	_ = p.Submit(context.Background(), func(context.Context) error { close(started); <-release; return nil })
	<-started
	enq, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := p.SubmitWith(enq, context.Background(), func(context.Context) error { return nil }); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want enqueue timeout, got %v", err)
	}
	close(release)
	// enqueue ctx expires after the task is accepted; the task context is unaffected
	enq2, cancel2 := context.WithCancel(context.Background())
	done := make(chan error, 1)
	if err := p.SubmitWith(enq2, context.Background(), func(c context.Context) error { done <- c.Err(); return nil }); err != nil {
		t.Fatal(err)
	}
	cancel2()
	if err := <-done; err != nil {
		t.Fatalf("task ctx affected: %v", err)
	}
	p.Close()
	_ = p.Wait(context.Background())
}

func TestStreamTrySubmit(t *testing.T) {
	s, _ := NewStream[string](1, 1)
	release := make(chan struct{})
	started := make(chan struct{})
	if err := s.TrySubmit(context.Background(), "k", func(context.Context) error { close(started); <-release; return nil }); err != nil {
		t.Fatal(err)
	}
	<-started
	var order []int
	push := func(n int) Task { return func(context.Context) error { order = append(order, n); return nil } }
	if err := s.TrySubmit(context.Background(), "k", push(1)); err != nil {
		t.Fatal(err)
	}
	if err := s.TrySubmit(context.Background(), "k", push(2)); !errors.Is(err, ErrFull) {
		t.Fatalf("want ErrFull, got %v", err)
	}
	close(release)
	s.Close()
	if err := s.Wait(context.Background()); err != nil || len(order) != 1 {
		t.Fatalf("%v %v", err, order)
	}
	if err := s.TrySubmit(context.Background(), "k", push(3)); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
}
