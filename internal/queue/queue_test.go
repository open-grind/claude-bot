package queue

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

type task struct {
	name        string
	mu          *sync.Mutex
	log         *[]string
	hold        chan struct{}
	ignoreCtx   bool
	abandonTime time.Duration
}

func (t task) record(event string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	*t.log = append(*t.log, event+" "+t.name)
}

func (t task) Run(ctx context.Context) {
	t.record("start")
	if t.hold != nil {
		if t.ignoreCtx {
			<-t.hold
		} else {
			select {
			case <-t.hold:
			case <-ctx.Done():
				if errors.Is(context.Cause(ctx), ErrShutdown) {
					t.record("cancelled")
				} else {
					t.record("cancelled without shutdown cause")
				}
			}
		}
	}
	t.record("done")
}

func (t task) Abandon() {
	time.Sleep(t.abandonTime)
	t.record("abandon")
}

type recorder struct {
	mu  sync.Mutex
	log []string
}

func (r *recorder) task(name string, hold chan struct{}) task {
	return task{name: name, mu: &r.mu, log: &r.log, hold: hold}
}

func (r *recorder) events() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.log...)
}

func submit(t *testing.T, q *Queue, tk Task) {
	t.Helper()
	slot, ok := q.Reserve()
	if !ok {
		t.Fatal("Reserve failed")
	}
	slot.Submit(tk)
}

func equal(t *testing.T, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("events = %q, want %q", got, want)
	}
}

func TestRunsTasksInOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &recorder{}
		q := New(1, 4, slog.New(slog.DiscardHandler))
		for _, name := range []string{"a", "b", "c"} {
			submit(t, q, r.task(name, nil))
		}
		synctest.Wait()
		equal(t, r.events(), []string{"start a", "done a", "start b", "done b", "start c", "done c"})
		if err := q.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestReserveCountsQueuedAndReservedNotRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &recorder{}
		hold := make(chan struct{})
		q := New(1, 2, slog.New(slog.DiscardHandler))
		submit(t, q, r.task("running", hold))
		synctest.Wait()
		submit(t, q, r.task("queued", nil))
		reserved, ok := q.Reserve()
		if !ok {
			t.Fatal("second queue slot unavailable")
		}
		if _, ok := q.Reserve(); ok {
			t.Fatal("Reserve succeeded on a full queue")
		}
		reserved.Release()
		reserved.Release()
		again, ok := q.Reserve()
		if !ok {
			t.Fatal("released slot not reusable")
		}
		if _, ok := q.Reserve(); ok {
			t.Fatal("double Release freed two slots")
		}
		again.Release()
		close(hold)
		synctest.Wait()
		equal(t, r.events(), []string{"start running", "done running", "start queued", "done queued"})
		if err := q.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestSubmitOnUsedSlotAbandons(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &recorder{}
		q := New(1, 2, slog.New(slog.DiscardHandler))
		slot, _ := q.Reserve()
		slot.Release()
		slot.Submit(r.task("late", nil))
		synctest.Wait()
		equal(t, r.events(), []string{"abandon late"})
		if err := q.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestShutdownAbandonsQueuedAndWaitsForRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &recorder{}
		hold := make(chan struct{})
		q := New(1, 4, slog.New(slog.DiscardHandler))
		submit(t, q, r.task("running", hold))
		synctest.Wait()
		submit(t, q, r.task("queued1", nil))
		submit(t, q, r.task("queued2", nil))
		pending, _ := q.Reserve()

		shutdownDone := make(chan struct{})
		go func() {
			if err := q.Shutdown(context.Background()); err != nil {
				t.Errorf("Shutdown: %v", err)
			}
			close(shutdownDone)
		}()
		synctest.Wait()
		select {
		case <-shutdownDone:
			t.Fatal("Shutdown returned while a task was running")
		default:
		}
		if _, ok := q.Reserve(); ok {
			t.Fatal("Reserve succeeded after Shutdown")
		}
		pending.Submit(r.task("after", nil))
		close(hold)
		<-shutdownDone
		events := r.events()
		want := map[string]bool{"start running": true, "abandon queued1": true, "abandon queued2": true, "abandon after": true, "done running": true}
		if len(events) != len(want) {
			t.Fatalf("events = %q", events)
		}
		for _, e := range events {
			if !want[e] {
				t.Fatalf("unexpected event %q in %q", e, events)
			}
		}
	})
}

func TestShutdownCancelsRunningAfterDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &recorder{}
		q := New(2, 4, slog.New(slog.DiscardHandler))
		submit(t, q, r.task("a", make(chan struct{})))
		submit(t, q, r.task("b", make(chan struct{})))
		synctest.Wait()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		started := time.Now()
		if err := q.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(started); elapsed != time.Minute {
			t.Fatalf("Shutdown took %v, want exactly the 1m deadline", elapsed)
		}
		events := r.events()
		cancelled := 0
		for _, e := range events {
			if e == "cancelled a" || e == "cancelled b" {
				cancelled++
			}
		}
		if cancelled != 2 || len(events) != 6 {
			t.Fatalf("events = %q", events)
		}
	})
}

func TestShutdownGivesTasksAGraceAfterCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &recorder{}
		hold := make(chan struct{})
		stubborn := r.task("stubborn", hold)
		stubborn.ignoreCtx = true
		q := New(1, 1, slog.New(slog.DiscardHandler))
		submit(t, q, stubborn)
		synctest.Wait()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		go func() {
			time.Sleep(30 * time.Second)
			close(hold)
		}()
		started := time.Now()
		if err := q.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(started); elapsed != 30*time.Second {
			t.Fatalf("Shutdown returned after %v, want when the task returned", elapsed)
		}
		equal(t, r.events(), []string{"start stubborn", "done stubborn"})
	})
}

func TestShutdownStopsWaitingAfterGrace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &recorder{}
		hold := make(chan struct{})
		stubborn := r.task("stubborn", hold)
		stubborn.ignoreCtx = true
		q := New(2, 2, slog.New(slog.DiscardHandler))
		submit(t, q, stubborn)
		submit(t, q, r.task("cooperative", make(chan struct{})))
		synctest.Wait()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		started := time.Now()
		err := q.Shutdown(ctx)
		if elapsed := time.Since(started); elapsed != time.Second+CancelGrace {
			t.Fatalf("Shutdown returned after %v, want deadline plus %v", elapsed, CancelGrace)
		}
		if err == nil || !strings.Contains(err.Error(), "1 running task(s) did not stop within 1m30s") {
			t.Fatalf("err = %v", err)
		}
		close(hold)
		synctest.Wait()
	})
}

func TestShutdownWaitsForAbandonedTasks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &recorder{}
		q := New(0, 2, slog.New(slog.DiscardHandler))
		slow := r.task("slow", nil)
		slow.abandonTime = 20 * time.Second
		submit(t, q, slow)
		started := time.Now()
		if err := q.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(started); elapsed != 20*time.Second {
			t.Fatalf("Shutdown returned after %v, before the abandon finished", elapsed)
		}
		equal(t, r.events(), []string{"abandon slow"})
	})
}

func TestShutdownIsIdempotent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := New(2, 2, slog.New(slog.DiscardHandler))
		for range 2 {
			if err := q.Shutdown(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
	})
}

type explosive struct{}

func (explosive) Run(context.Context) {
	var finalizers []func()
	finalizers[0]()
}

func (explosive) Abandon() {
	var finalizers []func()
	finalizers[1]()
}

func checkPanicLogged(t *testing.T, logs *bytes.Buffer, msg, value string) {
	t.Helper()
	for _, want := range []string{`"level":"ERROR"`, `"msg":"` + msg + `"`, `"panic":"` + value + `"`, `"stack":"goroutine `, "queue_test.go"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("logs = %s, want %s", logs, want)
		}
	}
}

func TestWorkerSurvivesAPanickingTask(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &recorder{}
		var logs bytes.Buffer
		q := New(1, 4, slog.New(slog.NewJSONHandler(&logs, nil)))
		submit(t, q, explosive{})
		submit(t, q, r.task("next", nil))
		synctest.Wait()
		equal(t, r.events(), []string{"start next", "done next"})
		if active := q.Active(); active != 0 {
			t.Fatalf("Active = %d after both tasks returned", active)
		}
		checkPanicLogged(t, &logs, "task panicked", "runtime error: index out of range [0] with length 0")
		if err := q.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestShutdownSurvivesAPanickingAbandon(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &recorder{}
		var logs bytes.Buffer
		q := New(0, 2, slog.New(slog.NewJSONHandler(&logs, nil)))
		submit(t, q, explosive{})
		submit(t, q, r.task("queued", nil))
		if err := q.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
		equal(t, r.events(), []string{"abandon queued"})
		if active := q.Active(); active != 0 {
			t.Fatalf("Active = %d after Shutdown", active)
		}
		checkPanicLogged(t, &logs, "abandoned task panicked", "runtime error: index out of range [1] with length 0")
	})
}
