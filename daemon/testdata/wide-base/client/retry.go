package client

import (
	"context"
	"errors"
	"time"
)

// maxTries is how often a request is sent, counting the first time.
const maxTries = 4

// tryAgainOn is the error codes a request is sent again for (docs/errors.md).
var tryAgainOn = map[string]bool{"rate_limited": true, "unavailable": true, "timeout": true, "store_busy": true}

// worthRetry reports whether sending the same request again could help.
func worthRetry(err error) bool {
	var network *networkError
	if errors.As(err, &network) {
		return !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
	}
	var api *Error
	return errors.As(err, &api) && tryAgainOn[api.Code]
}

// waitBefore is how long to wait after the try-th try: 250 ms, 500 ms, 1 s.
func waitBefore(try int) time.Duration {
	return 250 * time.Millisecond << (try - 1)
}

// sleepFor waits, or stops early when ctx is done.
func sleepFor(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
