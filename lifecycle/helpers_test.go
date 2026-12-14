package lifecycle

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// pipeListener is an in-memory net.Listener so tests need no network access.
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
}
func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l *pipeListener) Close() error   { l.once.Do(func() { close(l.closed) }); return nil }
func (l *pipeListener) Addr() net.Addr { return &net.TCPAddr{} }
func (l *pipeListener) dial(context.Context, string, string) (net.Conn, error) {
	c, s := net.Pipe()
	select {
	case l.conns <- s:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func TestAddHTTPServerServesAndShutsDownGracefully(t *testing.T) {
	ln := newPipeListener()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })}
	m, _ := New(Config{ShutdownTimeout: 2 * time.Second})
	if err := AddHTTPListener(m, "http", srv, ln); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx) }()
	client := &http.Client{Transport: &http.Transport{DialContext: ln.dial}, Timeout: 2 * time.Second}
	resp, err := client.Get("http://pipe/")
	if err != nil || resp.StatusCode != 204 {
		t.Fatalf("%v %v", err, resp)
	}
	resp.Body.Close()
	client.CloseIdleConnections()
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("clean shutdown expected, got %v", err)
	}
	if _, err := client.Get("http://pipe/"); err == nil {
		t.Fatal("server still up")
	}
}

func TestAddHTTPServerRegistersAtomically(t *testing.T) {
	m, _ := New(Config{})
	_ = m.Add("web-shutdown", func(context.Context) error { return nil })
	if err := AddHTTPServer(m, "web", &http.Server{Addr: "127.0.0.1:0"}); err == nil {
		t.Fatal("duplicate hook name must fail")
	}
	if len(m.tasks) != 1 || len(m.quiesce) != 0 {
		t.Fatalf("partial registration: %d tasks, %d quiesce", len(m.tasks), len(m.quiesce))
	}
	if err := AddHTTPServer(m, "x", nil); err == nil {
		t.Fatal("nil server")
	}
}

type brokenListener struct{ net.Listener }

func (brokenListener) Accept() (net.Conn, error) { return nil, errors.New("accept exploded") }
func (brokenListener) Close() error              { return nil }
func (brokenListener) Addr() net.Addr            { return &net.TCPAddr{} }

func TestAddHTTPServerServeFailureSurfaces(t *testing.T) {
	m, _ := New(Config{ShutdownTimeout: time.Second})
	_ = AddHTTPListener(m, "web", &http.Server{}, brokenListener{})
	if err := m.Run(context.Background()); err == nil {
		t.Fatal("serve error must be reported")
	}
}

func TestEvery(t *testing.T) {
	var n atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	task := Every(10*time.Millisecond, func(context.Context) error {
		if n.Add(1) == 3 {
			cancel()
		}
		return nil
	}, RunImmediately())
	if err := task(ctx); err != nil || n.Load() != 3 {
		t.Fatalf("%v %d", err, n.Load())
	}
}

func TestEveryContinuesAfterErrorAndPanicUnlessStop(t *testing.T) {
	var calls atomic.Int32
	var errs atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	task := Every(5*time.Millisecond, func(context.Context) error {
		switch calls.Add(1) {
		case 1:
			return errors.New("transient")
		case 2:
			panic("oops")
		case 4:
			cancel()
		}
		return nil
	}, OnError(func(error) { errs.Add(1) }))
	if err := task(ctx); err != nil || calls.Load() < 4 || errs.Load() != 2 {
		t.Fatalf("%v calls=%d errs=%d", err, calls.Load(), errs.Load())
	}
	stop := Every(5*time.Millisecond, func(context.Context) error { return errors.New("fatal") }, StopOnError())
	if err := stop(context.Background()); err == nil {
		t.Fatal("StopOnError")
	}
	if err := Every(0, func(context.Context) error { return nil })(context.Background()); err == nil {
		t.Fatal("zero interval")
	}
}

func TestEveryNeverOverlaps(t *testing.T) {
	var running, maxRunning, runs atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	task := Every(2*time.Millisecond, func(context.Context) error {
		cur := running.Add(1)
		if cur > maxRunning.Load() {
			maxRunning.Store(cur)
		}
		time.Sleep(10 * time.Millisecond)
		running.Add(-1)
		if runs.Add(1) == 3 {
			cancel()
		}
		return nil
	})
	_ = task(ctx)
	if maxRunning.Load() != 1 {
		t.Fatalf("overlap: %d", maxRunning.Load())
	}
}
