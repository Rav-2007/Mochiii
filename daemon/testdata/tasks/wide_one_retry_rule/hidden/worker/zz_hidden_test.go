package worker

import (
	"context"
	"errors"
	"testing"
)

func TestHiddenJobsFollowTheTable(t *testing.T) {
	for code, want := range map[string]int{"timeout": 5, "store_busy": 5, "conflict": 1, "internal": 1} {
		q, _ := newTestQueue()
		q.Add(Job{Name: "j", Run: func(context.Context) error { return &JobError{Code: code, Err: errors.New("m")} }})
		_, _ = q.RunAll(context.Background())
		if f := q.Failed(); len(f) != 1 || f[0].Tries != want {
			t.Errorf("%s: %+v, want %d tries", code, f, want)
		}
	}
}
