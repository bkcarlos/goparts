package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/bkcarlos/goparts/scheduler"
)

func main() {
	s := scheduler.New(scheduler.Config{Observer: func(e scheduler.Event) {
		fmt.Printf("job=%s err=%v canceled=%v\n", e.Job, e.Err, e.Canceled)
	}})
	if err := s.Add(scheduler.Job{
		Name:       "cleanup",
		Interval:   20 * time.Millisecond,
		RunOnStart: true,
		Timeout:    time.Second,
		Jitter:     0.1,
		Run:        func(ctx context.Context) error { return nil },
	}); err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 70*time.Millisecond)
	defer cancel()
	// With lifecycle: mgr.Add("jobs", s.Run)
	if err := s.Run(ctx); err != nil {
		log.Fatal(err)
	}
}
