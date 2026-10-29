package dispatch

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/command"
	"git.opengrind.org/open-grind/claude-bot/internal/job"
	"git.opengrind.org/open-grind/claude-bot/internal/progress"
	"git.opengrind.org/open-grind/claude-bot/internal/queue"
	"git.opengrind.org/open-grind/claude-bot/internal/ratelimit"
)

func (h *harness) dispatched(t *testing.T, r Request) {
	t.Helper()
	h.d.Dispatch(r)
	synctest.Wait()
}

func (h *harness) logged(msg string) []string {
	var lines []string
	for line := range strings.Lines(h.logs.String()) {
		if strings.Contains(line, `"msg":"`+msg+`"`) {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestDailyBudgetRefusesJobsWithoutConsumingQuota(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(forge(), queue.New(1, 4, slog.New(slog.DiscardHandler)), ratelimit.New(2, 50))
		h.budget.exhausted.Store(true)
		h.dispatched(t, request("maint", push(), "review"))
		h.dispatched(t, request("maint", push(), "help"))
		h.budget.exhausted.Store(false)
		h.dispatched(t, request("maint", push(), "review"))
		h.finish(t)
		if h.tasked != 1 {
			t.Fatalf("tasks = %d, want only the job after the budget recovered", h.tasked)
		}
		comments, reactions := h.forge.snapshot()
		if len(comments) != 2 || comments[0] != "owner1/pub#3 @maint\n\n"+command.HelpText("claude") {
			t.Fatalf("comments = %q, want the help reply and one progress comment", comments)
		}
		if want := []string{"owner1/pub comment 29 confused by claude-bot", "owner1/pub comment 29 eyes by claude-bot"}; !slices.Equal(reactions, want) {
			t.Fatalf("reactions = %q, want %q", reactions, want)
		}
		if got := h.drops.recorded(); !slices.Equal(got, []string{"daily_budget"}) {
			t.Fatalf("drops = %q", got)
		}
		if dropped := h.logged("dispatch dropped"); len(dropped) != 1 || !strings.Contains(dropped[0], `"reason":"daily budget"`) {
			t.Fatalf("drop logs = %q", dropped)
		}
	})
}

func TestFullQueueDoesNotConsumeQuota(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := queue.New(1, 1, slog.New(slog.DiscardHandler))
		h := newHarness(forge(), q, ratelimit.New(1, 50))
		held, ok := q.Reserve()
		if !ok {
			t.Fatal("Reserve failed")
		}
		h.dispatched(t, request("maint", push(), "review"))
		held.Release()
		h.dispatched(t, request("maint", push(), "review"))
		h.dispatched(t, request("maint", push(), "summarize"))
		h.finish(t)
		if h.tasked != 1 {
			t.Fatalf("tasks = %d, want the request after the queue drained", h.tasked)
		}
		if got := h.drops.recorded(); !slices.Equal(got, []string{"queue_full", "rate_limited"}) {
			t.Fatalf("drops = %q, want the full queue, then the one hit the limit allows", got)
		}
	})
}

func TestRateLimitedRequestReleasesItsSlotBeforeReacting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := forge()
		f.reactGate = make(chan struct{})
		q := queue.New(0, 1, slog.New(slog.DiscardHandler))
		h := newHarness(f, q, ratelimit.New(1, 50))
		h.dispatched(t, request("maint", push(), "help"))
		h.dispatched(t, request("maint", push(), "review"))
		if events := h.forge.history(); !slices.Equal(events, []string{"create comment", "add confused"}) {
			t.Fatalf("events = %q, want the busy reaction in flight", events)
		}
		slot, ok := q.Reserve()
		if !ok {
			t.Fatal("the rate-limited request holds its queue slot while it posts the busy reaction")
		}
		slot.Release()
		close(f.reactGate)
		synctest.Wait()
		if got := h.drops.recorded(); !slices.Equal(got, []string{"rate_limited"}) {
			t.Fatalf("drops = %q", got)
		}
		h.finish(t)
	})
}

func TestPanicAfterTheProgressCommentFinalizesIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := queue.New(0, 1, slog.New(slog.DiscardHandler))
		h := newHarness(forge(), q, ratelimit.New(10, 50))
		h.newTask = func(job.Job, *progress.Tracker) queue.Task {
			var tasks []queue.Task
			return tasks[0]
		}
		h.dispatched(t, request("maint", push(), "review"))
		want := []string{"add eyes", "create comment", "task", "edit comment", "create comment", "remove eyes from owner1/pub comment 29"}
		if events := h.forge.history(); !slices.Equal(events, want) {
			t.Fatalf("events = %q, want %q", events, want)
		}
		if comments, _ := h.forge.snapshot(); len(comments) != 2 || comments[1] != "owner1/pub#3 @maint\n\n❌ `review` failed: internal error" {
			t.Fatalf("comments = %q, want the progress comment and a result comment pinging the requester", comments)
		}
		h.forge.mu.Lock()
		edits := slices.Clone(h.forge.edits)
		h.forge.mu.Unlock()
		if len(edits) != 1 || !strings.HasPrefix(edits[0], "❌ Failed: internal error\n\n<details><summary>Log · 1 step</summary>") {
			t.Fatalf("edits = %q, want the progress comment finalized as failed", edits)
		}
		slot, ok := q.Reserve()
		if !ok {
			t.Fatal("slot was not released")
		}
		slot.Release()
		panics := h.logged("dispatch panicked")
		if len(panics) != 1 || !strings.Contains(panics[0], `"level":"ERROR"`) || !strings.Contains(panics[0], `"panic":"runtime error: index out of range [0] with length 0"`) || !strings.Contains(panics[0], `"stack":"goroutine `) {
			t.Fatalf("panic logs = %q", panics)
		}
		h.finish(t)
	})
}

func TestPanicBeforeAnySideEffectIsDropped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := forge()
		f.repoPanics = true
		h := newHarness(f, queue.New(1, 4, slog.New(slog.DiscardHandler)), ratelimit.New(10, 50))
		h.dispatched(t, request("maint", push(), "review"))
		f.mu.Lock()
		f.repoPanics = false
		f.mu.Unlock()
		h.dispatched(t, request("maint", push(), "help"))
		h.finish(t)
		comments, reactions := h.forge.snapshot()
		if len(comments) != 1 || len(reactions) != 0 || h.tasked != 0 {
			t.Fatalf("comments = %q, reactions = %q, tasks = %d, want only the later help reply", comments, reactions, h.tasked)
		}
		if panics := h.logged("dispatch panicked"); len(panics) != 1 {
			t.Fatalf("panic logs = %q", panics)
		}
	})
}

func TestPanicDuringCleanupIsLoggedAndReleasesTheSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := forge()
		f.commentErr = errors.New("forgejo POST /repos/owner1/pub/issues/3/comments: status 403")
		f.removePanics = true
		q := queue.New(0, 1, slog.New(slog.DiscardHandler))
		h := newHarness(f, q, ratelimit.New(10, 50))
		h.dispatched(t, request("maint", push(), "review"))
		if want := []string{"add eyes", "create comment", "remove eyes from owner1/pub comment 29"}; !slices.Equal(f.history(), want) {
			t.Fatalf("events = %q, want %q", f.history(), want)
		}
		panics := h.logged("dispatch cleanup panicked")
		if len(panics) != 1 || !strings.Contains(panics[0], `"level":"ERROR"`) || !strings.Contains(panics[0], `"panic":"runtime error: index out of range [29] with length 0"`) || !strings.Contains(panics[0], `"stack":"goroutine `) || !strings.Contains(panics[0], `"repo":"owner1/pub"`) {
			t.Fatalf("cleanup panic logs = %q", panics)
		}
		slot, ok := q.Reserve()
		if !ok {
			t.Fatal("slot was not released")
		}
		slot.Release()
		f.mu.Lock()
		f.commentErr, f.removePanics = nil, false
		f.mu.Unlock()
		h.dispatched(t, request("maint", push(), "help"))
		if comments, _ := f.snapshot(); len(comments) != 1 || !strings.HasPrefix(comments[0], "owner1/pub#3 @maint\n\n") {
			t.Fatalf("comments = %q, want the help reply of the next request", comments)
		}
		h.finish(t)
	})
}

func TestShutdownRacingSubmitFinalizesTheProgressComment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := forge()
		f.createGate = make(chan struct{})
		q := queue.New(1, 4, slog.New(slog.DiscardHandler))
		h := newHarness(f, q, ratelimit.New(10, 50))
		h.dispatched(t, request("maint", push(), "review"))
		if err := q.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
		close(f.createGate)
		h.d.Shutdown(context.Background())
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.edits) != 1 || !strings.HasPrefix(f.edits[0], "❌ Failed: abandoned") || len(h.runs) != 0 {
			t.Fatalf("edits = %q, runs = %d, want the queued job abandoned and its progress comment finalized", f.edits, len(h.runs))
		}
	})
}

func TestProgressPostOutlivesTheIntakeDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := forge()
		f.repoDelay = intakeTimeout - 5*time.Second
		f.createDelay = startTimeout - time.Second
		h := newHarness(f, queue.New(1, 4, slog.New(slog.DiscardHandler)), ratelimit.New(10, 50))
		h.d.Dispatch(request("maint", push(), "review"))
		h.finish(t)
		if len(h.runs) != 1 {
			t.Fatalf("runs = %d, want the job queued although the intake deadline passed while its progress comment was being posted", len(h.runs))
		}
		if comments, _ := f.snapshot(); len(comments) != 1 {
			t.Fatalf("comments = %q", comments)
		}
	})
}

func TestIntakeThatEndedBeforeStartingPostsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := forge()
		q := queue.New(0, 1, slog.New(slog.DiscardHandler))
		h := newHarness(f, q, ratelimit.New(10, 50))
		f.repoGate = make(chan struct{})
		h.d.Dispatch(request("maint", push(), "review"))
		time.Sleep(intakeTimeout + time.Second)
		close(f.repoGate)
		synctest.Wait()
		if comments, reactions := f.snapshot(); len(comments) != 0 || len(reactions) != 0 || h.tasked != 0 {
			t.Fatalf("comments = %q, reactions = %q, tasks = %d", comments, reactions, h.tasked)
		}
		slot, ok := q.Reserve()
		if !ok {
			t.Fatal("slot was not released")
		}
		slot.Release()
		if dropped := h.logged("dispatch dropped"); len(dropped) != 1 || !strings.Contains(dropped[0], `"reason":"intake ended"`) {
			t.Fatalf("drop logs = %q", dropped)
		}
		h.finish(t)
	})
}
