package retry

import (
	"context"
	"time"
)

func Backoff(ctx context.Context, initial time.Duration, attempt int) error {
	timer := time.NewTimer(initial << (attempt - 1))
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}
