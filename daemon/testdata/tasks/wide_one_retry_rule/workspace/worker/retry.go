package worker

import (
	"errors"
	"time"
)

const (
	// maxJobTries is how often a job is run, counting the first time.
	maxJobTries = 5
	firstWait   = 2 * time.Second
	longestWait = 60 * time.Second
)

// JobError is a failure with a code from docs/errors.md.
type JobError struct {
	Code string
	Err  error
}

func (e *JobError) Error() string { return e.Code + ": " + e.Err.Error() }
func (e *JobError) Unwrap() error { return e.Err }

// runAgainFor is the codes a job is run again for.
var runAgainFor = map[string]bool{"rate_limited": true, "unavailable": true, "store_busy": true, "conflict": true}

// jobWorthRetry reports whether running the job again could help. A failure
// with no code is not one the table calls worth it.
func jobWorthRetry(err error) bool {
	var je *JobError
	return errors.As(err, &je) && runAgainFor[je.Code]
}

// backoff is how long to wait after the try-th failure: 2 s, 4 s, 8 s, up to
// the longest wait.
func backoff(try int) time.Duration {
	wait := firstWait
	for i := 1; i < try; i++ {
		wait *= 2
		if wait >= longestWait {
			return longestWait
		}
	}
	return wait
}
