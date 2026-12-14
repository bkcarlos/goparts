package scheduler

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

type events struct{ ch chan Event }

func newEvents() *events { return &events{ch: make(chan Event, 256)} }
func (e *events) observe(ev Event) {
	select {
	case e.ch <- ev:
	default:
	}
}
func (e *events) next(t *testing.T) Event {
	t.Helper()
	select {
	case ev := <-e.ch:
		return ev
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for event")
		return Event{}
	}
}

func start(t *testing.T, s *Scheduler) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	return func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Run: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("Run did not return")
		}
	}
}

func TestAddValidation(t *testing.T) {
	s := New(Config{})
	ok := func(context.Context) error { return nil }
	bad := []Job{{}, {Name: "a"}, {Name: "a", Run: ok}, {Name: "a", Run: ok, Interval: time.Second, Jitter: 1}, {Name: "a", Run: ok, Interval: time.Second, Jitter: -0.1}, {Name: "a", Run: ok, Interval: time.Second, Timeout: -1}}
	for i, j := range bad {
		if s.Add(j) == nil {
			t.Errorf("case %d accepted", i)
		}
	}
	if err := s.Add(Job{Name: "a", Run: ok, Interval: time.Second}); err != nil {
		t.Fatal(err)
	}
	if s.Add(Job{Name: "a", Run: ok, Interval: time.Second}) == nil {
		t.Fatal("duplicate accepted")
	}
	stop := start(t, s)
	defer stop()
	time.Sleep(10 * time.Millisecond)
	if err := s.Add(Job{Name: "late", Run: ok, Interval: time.Second}); !errors.Is(err, ErrStarted) {
		t.Fatalf("late add: %v", err)
	}
	if err := s.Run(context.Background()); !errors.Is(err, ErrStarted) {
		t.Fatalf("second run: %v", err)
	}
}

func TestRunOnStartAndInterval(t *testing.T) {
	ev := newEvents()
	s := New(Config{Observer: ev.observe})
	_ = s.Add(Job{Name: "now", Interval: time.Hour, RunOnStart: true, Run: func(context.Context) error { return nil }})
	_ = s.Add(Job{Name: "tick", Interval: 10 * time.Millisecond, Run: func(context.Context) error { return nil }})
	stop := start(t, s)
	defer stop()
	seen := map[string]int{}
	for seen["now"] < 1 || seen["tick"] < 3 {
		seen[ev.next(t).Job]++
	}
	if seen["now"] != 1 {
		t.Fatalf("hourly job ran %d times", seen["now"])
	}
}

func TestNoOverlapSkipsMissedTicks(t *testing.T) {
	var running, maxRunning atomic.Int32
	ev := newEvents()
	s := New(Config{Observer: ev.observe})
	_ = s.Add(Job{Name: "slow", Interval: 2 * time.Millisecond, Run: func(context.Context) error {
		if c := running.Add(1); c > maxRunning.Load() {
			maxRunning.Store(c)
		}
		time.Sleep(15 * time.Millisecond)
		running.Add(-1)
		return nil
	}})
	stop := start(t, s)
	for i := 0; i < 3; i++ {
		ev.next(t)
	}
	stop()
	if maxRunning.Load() != 1 {
		t.Fatalf("overlap: %d", maxRunning.Load())
	}
}

func TestTimeoutPanicAndErrorReporting(t *testing.T) {
	ev := newEvents()
	s := New(Config{Observer: ev.observe})
	var n atomic.Int32
	_ = s.Add(Job{Name: "j", Interval: 5 * time.Millisecond, RunOnStart: true, Timeout: 20 * time.Millisecond, Run: func(ctx context.Context) error {
		switch n.Add(1) {
		case 1:
			<-ctx.Done()
			return ctx.Err()
		case 2:
			panic("kaboom")
		case 3:
			return errors.New("plain failure")
		}
		return nil
	}})
	stop := start(t, s)
	defer stop()
	if e := ev.next(t); !errors.Is(e.Err, context.DeadlineExceeded) || e.Canceled {
		t.Fatalf("timeout: %+v", e)
	}
	e := ev.next(t)
	var pe *PanicError
	if !errors.As(e.Err, &pe) || pe.Value != "kaboom" || len(pe.Stack) == 0 {
		t.Fatalf("panic: %+v", e)
	}
	if e := ev.next(t); e.Err == nil || e.Err.Error() != "plain failure" {
		t.Fatalf("err: %+v", e)
	}
	if e := ev.next(t); e.Err != nil { // scheduler survived the panic and error
		t.Fatalf("recovered run: %+v", e)
	}
}

func TestShutdownCancelsAndWaitsForRuns(t *testing.T) {
	ev := newEvents()
	s := New(Config{Observer: ev.observe})
	started := make(chan struct{})
	_ = s.Add(Job{Name: "j", Interval: time.Hour, RunOnStart: true, Run: func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		time.Sleep(20 * time.Millisecond)
		return ctx.Err()
	}})
	stop := start(t, s)
	<-started
	stop() // returns only after the run finished
	select {
	case e := <-ev.ch:
		if e.Err != nil || !e.Canceled {
			t.Fatalf("shutdown event: %+v", e)
		}
	default:
		t.Fatal("run still in flight after Run returned")
	}
}

func TestTrigger(t *testing.T) {
	ev := newEvents()
	s := New(Config{Observer: ev.observe})
	if err := s.Trigger("x"); !errors.Is(err, ErrUnknownJob) {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	started := make(chan struct{}, 4)
	_ = s.Add(Job{Name: "j", Interval: time.Hour, Run: func(context.Context) error { started <- struct{}{}; <-gate; return nil }})
	if err := s.Trigger("j"); !errors.Is(err, ErrNotRunning) {
		t.Fatal(err)
	}
	stop := start(t, s)
	defer stop()
	for s.Trigger("j") != nil { // wait until Run flagged itself running
		time.Sleep(time.Millisecond)
	}
	<-started
	// job is running: one trigger may queue, further ones must report busy
	var busy bool
	for i := 0; i < 3; i++ {
		if errors.Is(s.Trigger("j"), ErrBusy) {
			busy = true
		}
	}
	if !busy {
		t.Fatal("expected ErrBusy while running")
	}
	close(gate)
	if e := ev.next(t); !e.Manual {
		t.Fatalf("%+v", e)
	}
}

func TestDelayJitterBounds(t *testing.T) {
	j := Job{Interval: 100 * time.Millisecond, Jitter: 0.2}
	if d := delay(j, 0); d != 80*time.Millisecond {
		t.Fatal(d)
	}
	if d := delay(j, 0.5); d != 100*time.Millisecond {
		t.Fatal(d)
	}
	if d := delay(j, 0.999999); d < 119*time.Millisecond || d > 120*time.Millisecond {
		t.Fatal(d)
	}
	if delay(Job{Interval: time.Second}, 0.3) != time.Second {
		t.Fatal("no jitter")
	}
}

func TestNoJobsWaitsForContext(t *testing.T) {
	s := New(Config{})
	stop := start(t, s)
	time.Sleep(20 * time.Millisecond)
	stop()
}
