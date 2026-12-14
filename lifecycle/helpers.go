package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"
)

// AddHTTPServer registers srv as a task named name plus a quiesce hook named
// name+"-shutdown" that drains it with srv.Shutdown (falling back to srv.Close
// when the shutdown budget expires). http.ErrServerClosed is not an error. The
// two registrations succeed or fail together. srv.Addr and TLS are the
// caller's business; srv.ListenAndServe is used.
func AddHTTPServer(m *Manager, name string, srv *http.Server, options ...Option) error {
	if srv == nil {
		return errors.New("lifecycle: http server is required")
	}
	return addHTTP(m, name, srv, srv.ListenAndServe, options)
}

// AddHTTPListener is AddHTTPServer for an already bound listener (":0" ports,
// systemd socket activation). The server closes the listener on shutdown.
func AddHTTPListener(m *Manager, name string, srv *http.Server, ln net.Listener, options ...Option) error {
	if srv == nil || ln == nil {
		return errors.New("lifecycle: http server and listener are required")
	}
	return addHTTP(m, name, srv, func() error { return srv.Serve(ln) }, options)
}

func addHTTP(m *Manager, name string, srv *http.Server, serve func() error, options []Option) error {
	if m == nil {
		return errors.New("lifecycle: manager is required")
	}
	return m.registerAll(
		registration{name, func(context.Context) error {
			if err := serve(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				return err
			}
			return nil
		}, "task", nil},
		registration{name + "-shutdown", func(ctx context.Context) error {
			err := srv.Shutdown(ctx)
			if err != nil {
				_ = srv.Close()
			}
			return err
		}, "quiesce", options},
	)
}

// EveryOption tunes Every.
type EveryOption func(*every)

type every struct {
	immediately bool
	stopOnError bool
	onError     func(error)
}

// RunImmediately runs fn once at start instead of waiting one interval.
func RunImmediately() EveryOption { return func(e *every) { e.immediately = true } }

// StopOnError makes the first fn error (or panic) end the task, which in turn
// shuts the whole Manager down. The default keeps running.
func StopOnError() EveryOption { return func(e *every) { e.stopOnError = true } }

// OnError observes fn errors and recovered panics (e.g. to log them).
func OnError(f func(error)) EveryOption { return func(e *every) { e.onError = f } }

// Every returns a task for Manager.Add that calls fn every interval until the
// context ends. Runs never overlap: a slow fn simply delays the next run and
// missed ticks are dropped. fn receives the manager's work context and should
// honor cancellation. Panics are recovered and reported like errors.
//
//	m.Add("cleanup", lifecycle.Every(time.Minute, store.Cleanup, lifecycle.RunImmediately()))
func Every(interval time.Duration, fn func(context.Context) error, options ...EveryOption) func(context.Context) error {
	var cfg every
	for _, o := range options {
		if o != nil {
			o(&cfg)
		}
	}
	return func(ctx context.Context) error {
		if interval <= 0 || fn == nil {
			return errors.New("lifecycle: Every needs a positive interval and a function")
		}
		run := func() (err error) {
			defer func() {
				if p := recover(); p != nil {
					err = fmt.Errorf("lifecycle: periodic task panicked: %v", p)
				}
			}()
			return fn(ctx)
		}
		step := func() error {
			err := run()
			if err == nil || ctx.Err() != nil && errors.Is(err, ctx.Err()) {
				return nil
			}
			if cfg.onError != nil {
				cfg.onError(err)
			}
			if cfg.stopOnError {
				return err
			}
			return nil
		}
		if cfg.immediately && ctx.Err() == nil {
			if err := step(); err != nil {
				return err
			}
		}
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-t.C:
				if ctx.Err() != nil {
					return nil
				}
				if err := step(); err != nil {
					return err
				}
			}
		}
	}
}
