package retry

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestBackoffDoublesPerAttempt(t *testing.T) {
	for attempt, want := range map[int]time.Duration{1: time.Second, 2: 2 * time.Second, 3: 4 * time.Second} {
		synctest.Test(t, func(t *testing.T) {
			started := time.Now()
			if err := Backoff(context.Background(), time.Second, attempt); err != nil || time.Since(started) != want {
				t.Fatalf("attempt %d: backoff = %v after %v, want %v", attempt, err, time.Since(started), want)
			}
		})
	}
}

func TestBackoffEndsWithCancelCause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(context.Background())
		cause := errors.New("job timeout")
		go func() {
			time.Sleep(time.Minute)
			cancel(cause)
		}()
		started := time.Now()
		if err := Backoff(ctx, time.Hour, 1); !errors.Is(err, cause) || time.Since(started) != time.Minute {
			t.Fatalf("cancelled backoff = %v after %v", err, time.Since(started))
		}
	})
}
