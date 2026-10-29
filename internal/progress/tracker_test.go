package progress

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
)

const interval = 3 * time.Second

type edit struct {
	at   time.Duration
	body string
}

type fakeForge struct {
	origin    time.Time
	latency   time.Duration
	hanging   int
	createErr error
	editErr   error

	mu          sync.Mutex
	created     []string
	edits       []edit
	inFlight    int
	maxInFlight int
	aborted     int
}

func newFake() *fakeForge {
	return &fakeForge{origin: time.Now()}
}

func (f *fakeForge) CreateIssueComment(_ context.Context, owner, repo string, index int64, body string) (forgejo.Comment, error) {
	if f.createErr != nil {
		return forgejo.Comment{}, f.createErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if owner != "owner1" || repo != "pub" || index != 3 {
		return forgejo.Comment{}, errors.New("unexpected target")
	}
	f.created = append(f.created, body)
	return forgejo.Comment{ID: 501}, nil
}

func (f *fakeForge) EditIssueComment(ctx context.Context, owner, repo string, commentID int64, body string) error {
	f.mu.Lock()
	if owner != "owner1" || repo != "pub" || commentID != 501 {
		f.mu.Unlock()
		return errors.New("unexpected comment")
	}
	f.edits = append(f.edits, edit{at: time.Since(f.origin), body: body})
	if f.editErr != nil {
		f.mu.Unlock()
		return f.editErr
	}
	hangs := len(f.edits) <= f.hanging
	f.inFlight++
	f.maxInFlight = max(f.maxInFlight, f.inFlight)
	f.mu.Unlock()
	err := f.respond(ctx, hangs)
	f.mu.Lock()
	f.inFlight--
	if err != nil {
		f.aborted++
	}
	f.mu.Unlock()
	return err
}

func (f *fakeForge) abortedEdits() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.aborted
}

func (f *fakeForge) respond(ctx context.Context, hangs bool) error {
	if hangs {
		<-ctx.Done()
		return ctx.Err()
	}
	select {
	case <-time.After(f.latency):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f *fakeForge) recorded() []edit {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.edits)
}

func start(t *testing.T, f *fakeForge) *Tracker {
	t.Helper()
	tr, err := Start(context.Background(), Options{
		Forge:     f,
		Owner:     "owner1",
		Repo:      "pub",
		Issue:     3,
		Command:   "review",
		Requester: "alice",
		Interval:  interval,
		Logger:    slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func editTimes(edits []edit) []time.Duration {
	times := make([]time.Duration, len(edits))
	for i, e := range edits {
		times[i] = e.at
	}
	return times
}

func wantTimes(t *testing.T, edits []edit, want ...time.Duration) {
	t.Helper()
	if got := editTimes(edits); !slices.Equal(got, want) {
		t.Fatalf("edit times = %v, want %v", got, want)
	}
}

func stepTotal(t *testing.T, body string) int {
	t.Helper()
	total := 0
	for line := range strings.Lines(body) {
		var hidden int
		switch {
		case strings.HasPrefix(line, "- ["):
			total++
		case strings.HasPrefix(line, "- … "):
			if _, err := fmt.Sscanf(line, "- … %d more steps", &hidden); err != nil {
				t.Fatalf("gap line %q: %v", line, err)
			}
			total += hidden
		}
	}
	return total
}

func current(body string) string {
	for line := range strings.Lines(body) {
		if strings.HasPrefix(line, "- [ ] **") {
			return strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(line), "- [ ] **"), "** ⏳")
		}
	}
	return ""
}

func TestStartPostsQueuedChecklist(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		tr := start(t, f)
		want := "⏳ Working on `review` for @alice\n\n- [ ] **Queued** ⏳"
		if len(f.created) != 1 || f.created[0] != want {
			t.Fatalf("created = %q, want [%q]", f.created, want)
		}
		if tr.CommentID() != 501 {
			t.Fatalf("CommentID = %d", tr.CommentID())
		}
		time.Sleep(time.Minute)
		if edits := f.recorded(); len(edits) != 0 {
			t.Fatalf("idle tracker edited: %v", edits)
		}
		if err := tr.Complete(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
	})
}

func TestStartFailureReturnsError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		f.createErr = errors.New("status 403: You cannot change a locked issue.")
		tr, err := Start(context.Background(), Options{Forge: f, Interval: interval})
		if tr != nil || !errors.Is(err, f.createErr) {
			t.Fatalf("tracker = %v, err = %v", tr, err)
		}
	})
}

func TestStepsAreCoalescedWithinInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		tr := start(t, f)
		tr.Step("Fetching archive")
		time.Sleep(time.Second)
		tr.Step("Uploading 3 files (12.4 MB)")
		time.Sleep(time.Second)
		tr.Step("Shard 1/4: cmd")
		synctest.Wait()
		if edits := f.recorded(); len(edits) != 0 {
			t.Fatalf("edited inside the throttle window: %v", edits)
		}
		time.Sleep(2 * time.Second)
		tr.Step("Shard 2/4: internal/api")
		time.Sleep(10 * time.Second)
		edits := f.recorded()
		wantTimes(t, edits, 3*time.Second, 6*time.Second)
		want := "⏳ Working on `review` for @alice\n\n- [x] Queued\n- [x] Fetching archive\n- [x] Uploading 3 files (12.4 MB)\n- [ ] **Shard 1/4: cmd** ⏳"
		if edits[0].body != want {
			t.Fatalf("first edit = %q, want %q", edits[0].body, want)
		}
		if got := current(edits[1].body); got != "Shard 2/4: internal/api" {
			t.Fatalf("trailing edit current step = %q", got)
		}
		_ = tr.Complete(context.Background(), "")
	})
}

func TestStepAfterQuietPeriodEditsAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		tr := start(t, f)
		time.Sleep(10 * time.Second)
		tr.Step("Fetching archive")
		synctest.Wait()
		wantTimes(t, f.recorded(), 10*time.Second)
		_ = tr.Complete(context.Background(), "")
	})
}

func TestPhaseFlushesImmediately(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		tr := start(t, f)
		tr.Step("Fetching archive")
		time.Sleep(time.Second)
		tr.Phase("Uploading")
		synctest.Wait()
		wantTimes(t, f.recorded(), time.Second)
		time.Sleep(time.Second)
		tr.Step("Shard 1/2")
		time.Sleep(10 * time.Second)
		edits := f.recorded()
		wantTimes(t, edits, time.Second, 4*time.Second)
		if current(edits[0].body) != "Uploading" || !strings.Contains(edits[0].body, "- [x] Fetching archive") {
			t.Fatalf("phase edit = %q", edits[0].body)
		}
		_ = tr.Complete(context.Background(), "")
	})
}

func TestEditsAreSerializedAndLatestWins(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		f.latency = 3 * time.Second
		tr := start(t, f)
		tr.Phase("one")
		time.Sleep(time.Second)
		tr.Phase("two")
		time.Sleep(time.Second)
		tr.Phase("three")
		tr.Step("four")
		time.Sleep(time.Minute)
		edits := f.recorded()
		wantTimes(t, edits, 0, 3*time.Second)
		if current(edits[0].body) != "one" || current(edits[1].body) != "four" {
			t.Fatalf("edits = %+v", edits)
		}
		if f.maxInFlight != 1 {
			t.Fatalf("max concurrent edits = %d, want 1", f.maxInFlight)
		}
		_ = tr.Complete(context.Background(), "")
	})
}

func TestEditsNeverGoBackwards(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		f.latency = 700 * time.Millisecond
		tr := start(t, f)
		var wg sync.WaitGroup
		for worker := range 4 {
			wg.Go(func() {
				for i := range 20 {
					if i%5 == 0 {
						tr.Phase("phase")
					} else {
						tr.Step("step")
					}
					time.Sleep(time.Duration(300+worker*170) * time.Millisecond)
				}
			})
		}
		wg.Wait()
		if err := tr.Complete(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
		edits := f.recorded()
		previous := 0
		for i, e := range edits {
			steps := stepTotal(t, e.body)
			if steps < previous {
				t.Fatalf("edit %d has %d steps after an edit with %d", i, steps, previous)
			}
			previous = steps
		}
		if last := edits[len(edits)-1].body; !strings.HasPrefix(last, "✅ Completed in ") || previous != 81 || !strings.Contains(last, "<summary>Log · 81 steps</summary>") {
			t.Fatalf("last edit has %d steps: %q", previous, last[:40])
		}
		if f.maxInFlight != 1 {
			t.Fatalf("max concurrent edits = %d, want 1", f.maxInFlight)
		}
	})
}

func TestFinalizeCancelsPendingEdit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		tr := start(t, f)
		tr.Step("Fetching archive")
		time.Sleep(time.Second)
		if err := tr.Complete(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
		tr.Step("late")
		tr.Phase("later")
		time.Sleep(time.Minute)
		edits := f.recorded()
		wantTimes(t, edits, time.Second)
		if !strings.HasPrefix(edits[0].body, "✅ Completed in 1s") || strings.Contains(edits[0].body, "late") {
			t.Fatalf("final edit = %q", edits[0].body)
		}
		if err := tr.Fail(context.Background(), "again", ""); err != nil || len(f.recorded()) != 1 {
			t.Fatalf("second finalize err = %v, edits = %d", err, len(f.recorded()))
		}
	})
}

func TestFinalizeWaitsForInFlightEdit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		f.latency = 3 * time.Second
		tr := start(t, f)
		tr.Phase("Preparing")
		time.Sleep(time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		started := time.Now()
		if err := tr.Fail(ctx, "boom", ""); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(started); took != 5*time.Second {
			t.Fatalf("Fail took %v, want the 2s left of the running edit and the final edit's %v", took, f.latency)
		}
		edits := f.recorded()
		wantTimes(t, edits, 0, 3*time.Second)
		if current(edits[0].body) != "Preparing" || !strings.HasPrefix(edits[1].body, "❌ Failed: boom") {
			t.Fatalf("edits = %+v", edits)
		}
		if n := f.abortedEdits(); n != 0 {
			t.Fatalf("aborted edits = %d: a cancelled edit the server already received can land after the final one", n)
		}
		if f.maxInFlight != 1 {
			t.Fatalf("max concurrent edits = %d, want 1", f.maxInFlight)
		}
	})
}

func TestFinalEditIsResentAfterAnEditThatTimesOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		f.hanging = 1
		tr := start(t, f)
		tr.Phase("Uploading")
		time.Sleep(time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), FinalizeTimeout)
		defer cancel()
		started := time.Now()
		if err := tr.Complete(ctx, ""); err != nil {
			t.Fatalf("Complete = %v, want the final edit sent and re-sent within the %v budget", err, FinalizeTimeout)
		}
		if took := time.Since(started); took != EditTimeout-time.Second+resendDelay {
			t.Fatalf("Complete took %v, want the %v left of the hung edit's own timeout and the %v re-send delay", took, EditTimeout-time.Second, resendDelay)
		}
		edits := f.recorded()
		wantTimes(t, edits, 0, EditTimeout, EditTimeout+resendDelay)
		if current(edits[0].body) != "Uploading" || !strings.HasPrefix(edits[1].body, "✅ Completed in ") || edits[2].body != edits[1].body {
			t.Fatalf("edits = %+v, want the hung edit, then the final edit twice", edits)
		}
		if n := f.abortedEdits(); n != 1 || f.maxInFlight != 1 {
			t.Fatalf("aborted edits = %d, max concurrent edits = %d, want only the hung edit aborted and never two at once", n, f.maxInFlight)
		}
	})
}

func TestFinalEditIsNotResentAfterAFailedEdit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		f.editErr = errors.New("forgejo PATCH: status 500")
		tr := start(t, f)
		tr.Phase("Uploading")
		synctest.Wait()
		f.mu.Lock()
		f.editErr = nil
		f.mu.Unlock()
		if err := tr.Complete(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
		if edits := f.recorded(); len(edits) != 2 {
			t.Fatalf("edits = %+v, want the rejected edit and one final edit: only a timed-out edit can land late", edits)
		}
	})
}

func TestResendGivesUpWhenTheBudgetRunsOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		f.hanging = 1
		tr := start(t, f)
		tr.Phase("Uploading")
		synctest.Wait()
		budget := EditTimeout + resendDelay/2
		ctx, cancel := context.WithTimeout(context.Background(), budget)
		defer cancel()
		started := time.Now()
		if err := tr.Complete(ctx, ""); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "re-send after an aborted edit") || time.Since(started) != budget {
			t.Fatalf("Complete = %v after %v", err, time.Since(started))
		}
		if edits := f.recorded(); len(edits) != 2 {
			t.Fatalf("edits = %+v, want the hung edit and the final edit", edits)
		}
	})
}

func TestFinalizeGivesUpWhenContextExpires(t *testing.T) {
	tests := []struct {
		name    string
		hanging int
		budget  time.Duration
		edits   int
	}{
		{"before the running edit times out", 1, EditTimeout / 2, 1},
		{"while the final edit hangs", 2, 30 * time.Second, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFake()
				f.hanging = tt.hanging
				tr := start(t, f)
				tr.Phase("Preparing")
				synctest.Wait()
				ctx, cancel := context.WithTimeout(context.Background(), tt.budget)
				defer cancel()
				started := time.Now()
				err := tr.Complete(ctx, "")
				if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) != tt.budget {
					t.Fatalf("err = %v after %v", err, time.Since(started))
				}
				synctest.Wait()
				if n := f.abortedEdits(); n != tt.edits {
					t.Fatalf("aborted edits = %d, want %d", n, tt.edits)
				}
				time.Sleep(time.Minute)
				if edits := f.recorded(); len(edits) != tt.edits {
					t.Fatalf("edits = %+v", edits)
				}
			})
		})
	}
}

func TestFinalBodies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		tr := start(t, f)
		time.Sleep(2 * time.Second)
		tr.Phase("Fetching archive")
		time.Sleep(5 * time.Second)
		tr.Step("Uploading 3 files\n(12.4 MB)")
		time.Sleep(56 * time.Second)
		if err := tr.Complete(context.Background(), "<sub>claude-opus-5-5 · 4 shards</sub>"); err != nil {
			t.Fatal(err)
		}
		edits := f.recorded()
		want := "✅ Completed in 1m 3s\n\n<details><summary>Log · 3 steps</summary>\n\n" +
			"- [x] Queued · 2s\n- [x] Fetching archive · 5s\n- [x] Uploading 3 files (12.4 MB) · 56s\n" +
			"</details>\n\n<sub>claude-opus-5-5 · 4 shards</sub>"
		if got := edits[len(edits)-1].body; got != want {
			t.Fatalf("final body =\n%s\nwant\n%s", got, want)
		}
	})
}

func TestRenderFinal(t *testing.T) {
	origin := time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC)
	at := func(seconds int) time.Time { return origin.Add(time.Duration(seconds) * time.Second) }
	tests := []struct {
		name    string
		failure string
		steps   []step
		footer  string
		want    string
	}{
		{
			name:    "abandoned while queued",
			failure: "bot is restarting, please retry",
			steps:   []step{{title: "Queued", start: at(0), end: at(12), unfinished: true}},
			want:    "❌ Failed: bot is restarting, please retry\n\n<details><summary>Log · 1 step</summary>\n\n- [ ] Queued · 12s\n</details>",
		},
		{
			name:    "failed step stays unchecked",
			failure: "timed out after 30m",
			steps:   []step{{title: "Queued", start: at(0), end: at(0)}, {title: "Preparing", start: at(0), end: at(1800), unfinished: true}},
			footer:  "<sub>usage</sub>",
			want:    "❌ Failed: timed out after 30m\n\n<details><summary>Log · 2 steps</summary>\n\n- [x] Queued · 0s\n- [ ] Preparing · 30m\n</details>\n\n<sub>usage</sub>",
		},
		{
			name:  "completed",
			steps: []step{{title: "Queued", start: at(0), end: at(1)}, {title: "Preparing", start: at(1), end: at(3726), unfinished: true}},
			want:  "✅ Completed in 1h 2m 6s\n\n<details><summary>Log · 2 steps</summary>\n\n- [x] Queued · 1s\n- [x] Preparing · 1h 2m 5s\n</details>",
		},
		{
			name: "completed with an interrupted task",
			steps: []step{
				{title: "Queued", start: at(0), end: at(1)},
				{title: "Shard 1/2: cmd", start: at(1), end: at(60), task: true},
				{title: "Shard 2/2: web", start: at(1), end: at(1800), task: true, unfinished: true},
				{title: "Writing", start: at(60), end: at(1800), unfinished: true},
			},
			want: "✅ Completed in 30m\n\n<details><summary>Log · 4 steps</summary>\n\n" +
				"- [x] Queued · 1s\n- [x] Shard 1/2: cmd · 59s\n- [ ] Shard 2/2: web · 29m 59s\n- [x] Writing · 29m\n</details>",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			elapsed := tt.steps[len(tt.steps)-1].end.Sub(tt.steps[0].start)
			if got := final(tt.failure, elapsed, tt.steps, tt.footer); got != tt.want {
				t.Fatalf("final =\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

func TestRenderRunning(t *testing.T) {
	steps := []step{{title: "Fetching archive"}, {title: "Uploading 3 files (12.4 MB)"}, {title: "Shard 2/4: internal/api"}}
	want := "⏳ Working on `review` for @alice\n\n- [x] Fetching archive\n- [x] Uploading 3 files (12.4 MB)\n- [ ] **Shard 2/4: internal/api** ⏳"
	if got := running("review", "alice", steps); got != want {
		t.Fatalf("running =\n%s\nwant\n%s", got, want)
	}
}

func numberedSteps(n int) []step {
	origin := time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC)
	steps := make([]step, n)
	for i := range steps {
		steps[i] = step{title: fmt.Sprintf("step %d", i+1), start: origin, end: origin.Add(time.Second)}
	}
	return steps
}

func TestRenderCapsLiveChecklistButNotFinalLog(t *testing.T) {
	steps := numberedSteps(40)
	steps[39].unfinished = true
	run := running("ask", "alice", steps)
	if strings.Count(run, "\n- [x] ") != liveHead+liveTail-1 || !strings.HasSuffix(run, "- [ ] **step 40** ⏳") {
		t.Fatalf("running =\n%s", run)
	}
	wantGap := "- [x] step 5\n- … 15 more steps\n- [x] step 21\n"
	if !strings.Contains(run, wantGap) {
		t.Fatalf("running lacks %q:\n%s", wantGap, run)
	}
	done := final("boom", time.Minute, steps, "")
	if !strings.Contains(done, "<summary>Log · 40 steps</summary>") || strings.Contains(done, "more step") || !strings.HasSuffix(done, "- [x] step 39 · 1s\n- [ ] step 40 · 1s\n</details>") {
		t.Fatalf("final =\n%s", done)
	}
	for i := range len(steps) - 1 {
		if want := fmt.Sprintf("\n- [x] step %d · 1s\n", i+1); !strings.Contains(done, want) {
			t.Fatalf("final log lacks %q", want)
		}
	}
}

func TestRenderFinalLogHasSafetyCap(t *testing.T) {
	steps := numberedSteps(logHead + logTail + 100)
	done := final("", time.Minute, steps, "")
	wantGap := fmt.Sprintf("- [x] step %d · 1s\n- … 100 more steps\n- [x] step %d · 1s\n", logHead, logHead+101)
	if !strings.Contains(done, "<summary>Log · 600 steps</summary>") || !strings.Contains(done, wantGap) {
		t.Fatalf("final lacks %q", wantGap)
	}
	if lines := strings.Count(done, "\n- "); lines != logHead+logTail+1 {
		t.Fatalf("final has %d log lines", lines)
	}
}

func TestRenderNeverHidesASingleStep(t *testing.T) {
	live := numberedSteps(liveHead + liveTail + 1)
	if run := running("ask", "alice", live); strings.Contains(run, "more step") || strings.Count(run, "\n- [") != len(live) {
		t.Fatalf("running =\n%s", run)
	}
	logged := numberedSteps(logHead + logTail + 1)
	if done := final("", time.Minute, logged, ""); strings.Contains(done, "more step") || strings.Count(done, "\n- [") != len(logged) {
		t.Fatal("final hid a single step")
	}
}

func TestStepTitlesAreSanitized(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		tr := start(t, f)
		tr.Phase("Checking @owner1's [claim](http://evil) <img src=x> </details>\nsecond line")
		synctest.Wait()
		edits := f.recorded()
		want := "Checking @\u200bowner1's \\[claim\\](http://evil) &lt;img src=x&gt; &lt;/details&gt; second line"
		if len(edits) != 1 || current(edits[0].body) != want {
			t.Fatalf("edits = %+v, want current step %q", edits, want)
		}
		_ = tr.Complete(context.Background(), "")
	})
}

func TestFailReasonIsInline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		tr := start(t, f)
		if err := tr.Fail(context.Background(), "forgejo said <b>no</b>\nto @owner1", ""); err != nil {
			t.Fatal(err)
		}
		want := "❌ Failed: forgejo said &lt;b&gt;no&lt;/b&gt; to @\u200bowner1\n"
		if edits := f.recorded(); len(edits) != 1 || !strings.HasPrefix(edits[0].body, want) {
			t.Fatalf("edits = %+v, want prefix %q", edits, want)
		}
	})
}

func TestFailWithoutReason(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		tr := start(t, f)
		if err := tr.Fail(context.Background(), " \n ", ""); err != nil {
			t.Fatal(err)
		}
		if edits := f.recorded(); len(edits) != 1 || !strings.HasPrefix(edits[0].body, "❌ Failed: internal error\n") {
			t.Fatalf("edits = %+v", edits)
		}
	})
}
