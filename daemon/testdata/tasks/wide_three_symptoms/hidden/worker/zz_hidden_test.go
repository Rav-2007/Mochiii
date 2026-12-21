package worker

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestHiddenFiveTries(t *testing.T) {
	q, waits := newTestQueue()
	runs := 0
	q.Add(Job{Name: "j", Run: func(context.Context) error {
		runs++
		return &JobError{Code: "unavailable", Err: errors.New("down")}
	}})
	_, _ = q.RunAll(context.Background())
	if f := q.Failed(); runs != 5 || len(f) != 1 || f[0].Tries != 5 || len(*waits) != 4 || (*waits)[3] != 16*time.Second {
		t.Errorf("%d runs, failed %+v, waits %v", runs, f, *waits)
	}
}
