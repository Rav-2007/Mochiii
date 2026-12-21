// Package worker runs the background jobs (docs/operations.md).
package worker

import (
	"context"
	"time"
)

// Job is one piece of work.
type Job struct {
	Name string
	Run  func(context.Context) error
}

// Failure is a job that failed for good.
type Failure struct {
	Name  string
	Tries int
	Err   error
}

// Queue runs jobs one after another, trying a failed one again.
type Queue struct {
	jobs   []Job
	failed []Failure
	// sleep waits between tries; a test puts its own here.
	sleep func(context.Context, time.Duration) error
}

// NewQueue returns an empty queue.
func NewQueue() *Queue {
	return &Queue{sleep: func(ctx context.Context, d time.Duration) error {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			return nil
		}
	}}
}

// Add puts a job at the end of the queue.
func (q *Queue) Add(j Job) { q.jobs = append(q.jobs, j) }

// Failed is the jobs that failed for good, oldest first.
func (q *Queue) Failed() []Failure { return append([]Failure(nil), q.failed...) }

// RunAll runs every job in the queue and returns how many succeeded. It stops
// early only when ctx is done.
func (q *Queue) RunAll(ctx context.Context) (succeeded int, err error) {
	for len(q.jobs) > 0 {
		j := q.jobs[0]
		q.jobs = q.jobs[1:]
		ok, err := q.runJob(ctx, j)
		if err != nil {
			return succeeded, err
		}
		if ok {
			succeeded++
		}
	}
	return succeeded, nil
}

// runJob runs one job until it succeeds or has failed for good.
func (q *Queue) runJob(ctx context.Context, j Job) (bool, error) {
	for try := 1; ; try++ {
		err := j.Run(ctx)
		if err == nil {
			return true, nil
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if try == maxJobTries || !jobWorthRetry(err) {
			q.failed = append(q.failed, Failure{Name: j.Name, Tries: try, Err: err})
			return false, nil
		}
		if err := q.sleep(ctx, backoff(try)); err != nil {
			return false, err
		}
	}
}
