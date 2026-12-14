// Package scheduler runs named periodic jobs with start-up runs, jitter,
// per-run timeouts, non-overlapping execution and panic recovery. Run has the
// shape of a lifecycle task, so mgr.Add("jobs", s.Run) wires it in.
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"runtime/debug"
	"sync"
	"time"
)

var (
	// ErrStarted is returned when Add or Run is used after Run has begun.
	ErrStarted = errors.New("scheduler: already started")
	// ErrUnknownJob is returned by Trigger for a name that was never added.
	ErrUnknownJob = errors.New("scheduler: unknown job")
	// ErrBusy is returned by Trigger when the job is running or a trigger is already pending.
	ErrBusy = errors.New("scheduler: job busy")
	// ErrNotRunning is returned by Trigger before Run starts or after it returns.
	ErrNotRunning = errors.New("scheduler: not running")
)

// PanicError is the Event.Err of a run that panicked.
type PanicError struct {
	Value any
	Stack []byte
}

func (e *PanicError) Error() string { return fmt.Sprintf("scheduler: job panicked: %v", e.Value) }

// Job describes one periodic task. A job never overlaps itself: runs are
// sequential, so ticks that fall due during a long run are skipped and the next
// run starts one (jittered) Interval after the previous run started, or right
// after it finishes if that moment has already passed.
type Job struct {
	// Name identifies the job in events and Trigger. Required and unique.
	Name string
	// Interval between run starts. Must be positive.
	Interval time.Duration
	// Run does the work. It must honor ctx cancellation; ctx ends on shutdown
	// and, when Timeout is set, after Timeout.
	Run func(ctx context.Context) error
	// RunOnStart runs the job immediately when the scheduler starts instead of
	// waiting one interval.
	RunOnStart bool
	// Timeout bounds a single run via its context; 0 means no timeout.
	Timeout time.Duration
	// Jitter in [0,1) randomizes each wait to Interval*(1±Jitter) so replicas do
	// not fire together.
	Jitter float64
}

// Event is reported after every run.
type Event struct {
	Job      string
	Started  time.Time
	Duration time.Duration
	// Err is the run's error, a *PanicError, or nil. A run cut short only by
	// shutdown (context canceled) is reported with Err == nil and Canceled true.
	Err      error
	Canceled bool
	// Manual is true for runs started by Trigger.
	Manual bool
}

// Config configures a Scheduler.
type Config struct {
	// Observer receives one Event per run. It runs on the job's goroutine, so it
	// must return quickly and be safe for concurrent use across jobs.
	Observer func(Event)
	// Rand supplies jitter in [0,1); nil uses math/rand. Inject for tests.
	Rand func() float64
}

type jobState struct {
	Job
	trigger chan struct{}
}

// Scheduler owns a set of jobs. Add jobs, then call Run once.
type Scheduler struct {
	mu      sync.Mutex
	cfg     Config
	jobs    []*jobState
	byName  map[string]*jobState
	started bool
	running bool
	randMu  sync.Mutex
}

// New creates a Scheduler.
func New(cfg Config) *Scheduler {
	return &Scheduler{cfg: cfg, byName: map[string]*jobState{}}
}

// Add registers a job before Run.
func (s *Scheduler) Add(job Job) error {
	if job.Name == "" || job.Run == nil {
		return errors.New("scheduler: job name and Run are required")
	}
	if job.Interval <= 0 {
		return errors.New("scheduler: job interval must be positive")
	}
	if job.Timeout < 0 {
		return errors.New("scheduler: job timeout must not be negative")
	}
	if job.Jitter < 0 || job.Jitter >= 1 {
		return errors.New("scheduler: jitter must be in [0,1)")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return ErrStarted
	}
	if _, dup := s.byName[job.Name]; dup {
		return fmt.Errorf("scheduler: duplicate job %q", job.Name)
	}
	j := &jobState{Job: job, trigger: make(chan struct{}, 1)}
	s.jobs = append(s.jobs, j)
	s.byName[job.Name] = j
	return nil
}

// Run starts every job and blocks until ctx ends, then waits for in-flight runs
// (whose context is canceled) and returns nil. With no jobs it simply waits for
// ctx. Run may be called once.
func (s *Scheduler) Run(ctx context.Context) error {
	if ctx == nil {
		return errors.New("scheduler: context is required")
	}
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return ErrStarted
	}
	s.started, s.running = true, true
	jobs := append([]*jobState(nil), s.jobs...)
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.running = false; s.mu.Unlock() }()

	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		go func(j *jobState) { defer wg.Done(); s.loop(ctx, j) }(j)
	}
	<-ctx.Done()
	wg.Wait()
	return nil
}

// Trigger asks a job to run as soon as possible, in addition to its schedule.
// It never overlaps: if the job is running or a trigger is already queued it
// returns ErrBusy without queueing another.
func (s *Scheduler) Trigger(name string) error {
	s.mu.Lock()
	j, ok := s.byName[name]
	running := s.running
	s.mu.Unlock()
	if !ok {
		return ErrUnknownJob
	}
	if !running {
		return ErrNotRunning
	}
	select {
	case j.trigger <- struct{}{}:
		return nil
	default:
		return ErrBusy
	}
}

func (s *Scheduler) jitter() float64 {
	if s.cfg.Rand != nil {
		s.randMu.Lock()
		defer s.randMu.Unlock()
		return s.cfg.Rand()
	}
	return rand.Float64()
}

// delay returns Interval*(1±Jitter) for a random value r in [0,1).
func delay(j Job, r float64) time.Duration {
	if j.Jitter == 0 {
		return j.Interval
	}
	factor := 1 + j.Jitter*(2*r-1)
	d := time.Duration(float64(j.Interval) * factor)
	if d < time.Nanosecond {
		d = time.Nanosecond
	}
	return d
}

func (s *Scheduler) loop(ctx context.Context, j *jobState) {
	next := time.Now().Add(delay(j.Job, s.jitter()))
	if j.RunOnStart {
		next = time.Now()
	}
	timer := time.NewTimer(time.Until(next))
	defer timer.Stop()
	for {
		manual := false
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-j.trigger:
			manual = true
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		}
		if ctx.Err() != nil {
			return
		}
		start := time.Now()
		s.runOnce(ctx, j, manual)
		next = start.Add(delay(j.Job, s.jitter()))
		wait := time.Until(next)
		if wait < 0 {
			wait = 0
		}
		timer.Reset(wait)
	}
}

func (s *Scheduler) runOnce(ctx context.Context, j *jobState, manual bool) {
	runCtx := ctx
	if j.Timeout > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, j.Timeout)
		defer cancel()
	}
	start := time.Now()
	err := func() (err error) {
		defer func() {
			if p := recover(); p != nil {
				err = &PanicError{Value: p, Stack: debug.Stack()}
			}
		}()
		return j.Run(runCtx)
	}()
	ev := Event{Job: j.Name, Started: start, Duration: time.Since(start), Err: err, Manual: manual}
	if err != nil && ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		ev.Err, ev.Canceled = nil, true
	}
	if s.cfg.Observer != nil {
		s.cfg.Observer(ev)
	}
}
