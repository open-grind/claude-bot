package job

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"git.opengrind.org/open-grind/claude-bot/internal/agent"
	"git.opengrind.org/open-grind/claude-bot/internal/claudetest"
	"git.opengrind.org/open-grind/claude-bot/internal/command"
	"git.opengrind.org/open-grind/claude-bot/internal/crash"
	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
	"git.opengrind.org/open-grind/claude-bot/internal/progress"
	"git.opengrind.org/open-grind/claude-bot/internal/queue"
	"git.opengrind.org/open-grind/claude-bot/internal/usage"
)

type outcomes struct {
	mu      sync.Mutex
	records []string
}

func (o *outcomes) RecordJob(command, outcome string, _ usage.Report) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.records = append(o.records, command+" "+outcome)
}

func (o *outcomes) recorded() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.records)
}

type comment struct {
	id    int64
	issue int64
	body  string
	edits int
}

type fakeForge struct {
	blockResults    bool
	editDelay       time.Duration
	hangingEdits    int
	panicFinalizing int64
	reviewFailures  []error
	hangingReviews  int
	committedHangs  int
	hangingLists    bool
	listFailure     error

	mu        sync.Mutex
	requests  []string
	comments  []*comment
	reviews   []forgejo.NewReview
	reviewers []forgejo.User
	listed    []forgejo.Review
	reactions map[int64]bool
}

func newFake(triggers ...int64) *fakeForge {
	f := &fakeForge{reactions: map[int64]bool{}}
	for _, id := range triggers {
		f.reactions[id] = true
	}
	return f
}

func (f *fakeForge) record(ctx context.Context, request string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, request)
	return ctx.Err()
}

func (f *fakeForge) CreateIssueComment(ctx context.Context, owner, repo string, index int64, body string) (forgejo.Comment, error) {
	if err := f.record(ctx, fmt.Sprintf("POST /repos/%s/%s/issues/%d/comments", owner, repo, index)); err != nil {
		return forgejo.Comment{}, err
	}
	f.mu.Lock()
	isResult := slices.ContainsFunc(f.comments, func(c *comment) bool { return c.issue == index })
	f.mu.Unlock()
	if isResult && f.blockResults {
		<-ctx.Done()
		return forgejo.Comment{}, ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	c := &comment{id: int64(1001 + len(f.comments)), issue: index, body: body}
	f.comments = append(f.comments, c)
	return forgejo.Comment{ID: c.id}, nil
}

func (f *fakeForge) CreateCommentReview(ctx context.Context, owner, repo string, index int64, reviewer forgejo.User, r forgejo.NewReview) (forgejo.Review, int64, error) {
	if err := f.record(ctx, fmt.Sprintf("POST /repos/%s/%s/pulls/%d/reviews", owner, repo, index)); err != nil {
		return forgejo.Review{}, 0, err
	}
	f.mu.Lock()
	var newestBefore int64
	for _, earlier := range f.listed {
		newestBefore = max(newestBefore, earlier.ID)
	}
	commit, hang := true, false
	var failure error
	switch {
	case f.hangingReviews > 0:
		f.hangingReviews--
		commit, hang = false, true
	case len(f.reviewFailures) > 0:
		failure, f.reviewFailures = f.reviewFailures[0], f.reviewFailures[1:]
		commit = false
	case f.committedHangs > 0:
		f.committedHangs--
		hang = true
	}
	var stored forgejo.Review
	if commit {
		f.reviews = append(f.reviews, r)
		f.reviewers = append(f.reviewers, reviewer)
		stored = forgejo.Review{ID: int64(90 + len(f.reviews)), User: reviewer, State: "COMMENT", CommitID: r.CommitID, Body: r.Body}
		f.listed = append(f.listed, stored)
	}
	f.mu.Unlock()
	switch {
	case hang:
		<-ctx.Done()
		return forgejo.Review{}, newestBefore, ctx.Err()
	case failure != nil:
		return forgejo.Review{}, newestBefore, failure
	}
	return stored, newestBefore, nil
}

func (f *fakeForge) PullReviews(ctx context.Context, owner, repo string, index int64) ([]forgejo.Review, error) {
	if err := f.record(ctx, fmt.Sprintf("GET /repos/%s/%s/pulls/%d/reviews", owner, repo, index)); err != nil {
		return nil, err
	}
	f.mu.Lock()
	hang, failure, listed := f.hangingLists, f.listFailure, slices.Clone(f.listed)
	f.mu.Unlock()
	switch {
	case hang:
		<-ctx.Done()
		return nil, ctx.Err()
	case failure != nil:
		return nil, failure
	}
	return listed, nil
}

func (f *fakeForge) posted() []forgejo.NewReview {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reviews)
}

func (f *fakeForge) reviewedBy() []forgejo.User {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reviewers)
}

func (f *fakeForge) EditIssueComment(ctx context.Context, owner, repo string, commentID int64, body string) error {
	if err := f.record(ctx, fmt.Sprintf("PATCH /repos/%s/%s/issues/comments/%d", owner, repo, commentID)); err != nil {
		return err
	}
	if commentID == f.panicFinalizing && strings.HasPrefix(body, "✅") {
		var comments map[int64]*comment
		return errors.New(comments[commentID].body)
	}
	if f.hangs() {
		<-ctx.Done()
		return ctx.Err()
	}
	select {
	case <-time.After(f.editDelay):
	case <-ctx.Done():
		return ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.comments {
		if c.id == commentID {
			c.body = body
			c.edits++
			return nil
		}
	}
	return &forgejo.Error{StatusCode: 404}
}

func (f *fakeForge) hangs() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.hangingEdits == 0 {
		return false
	}
	f.hangingEdits--
	return true
}

func (f *fakeForge) RemoveCommentReaction(ctx context.Context, owner, repo string, commentID int64, content string) error {
	if err := f.record(ctx, fmt.Sprintf("DELETE /repos/%s/%s/issues/comments/%d/reactions %s", owner, repo, commentID, content)); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if content == WorkingReaction {
		delete(f.reactions, commentID)
	}
	return nil
}

func (f *fakeForge) Release(ctx context.Context, job string) error {
	return f.record(ctx, "RELEASE uploads of "+job)
}

func (f *fakeForge) thread(issue int64) []comment {
	f.mu.Lock()
	defer f.mu.Unlock()
	var thread []comment
	for _, c := range f.comments {
		if c.issue == issue {
			thread = append(thread, *c)
		}
	}
	return thread
}

func (f *fakeForge) log() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

func testJob(issue, trigger int64, name command.Name) Job {
	return Job{
		ID:        "job1",
		Delivery:  "d-1",
		Repo:      forgejo.Repository{ID: 1, Name: "pub", FullName: "owner1/pub", Owner: forgejo.User{Login: "owner1"}},
		Issue:     issue,
		IsPull:    true,
		CommentID: trigger,
		Requester: "maint",
		Command:   command.Command{Name: name, Text: string(name)},
	}
}

func newRunner(t *testing.T, f *fakeForge, handlers Handlers, j Job, overrides ...func(*Options)) *Runner {
	t.Helper()
	tracker, err := progress.Start(context.Background(), progress.Options{
		Forge:     f,
		Owner:     j.Repo.Owner.Login,
		Repo:      j.Repo.Name,
		Issue:     j.Issue,
		Command:   string(j.Command.Name),
		Requester: j.Requester,
		Interval:  3 * time.Second,
		Logger:    slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{Forge: f, Uploads: f, Handlers: handlers, Budget: usage.NewBudget(15, 150, time.Now), Metrics: &outcomes{}, Timeout: 30 * time.Minute, Logger: slog.New(slog.DiscardHandler)}
	for _, override := range overrides {
		override(&opts)
	}
	return NewRunner(opts, j, tracker)
}

func stubHandlers() Handlers {
	stub := func(_ context.Context, j Job, p *progress.Tracker, _ *usage.Meter) (Result, error) {
		p.Phase("Preparing")
		return Result{Body: "`" + string(j.Command.Name) + "` is not implemented yet."}, nil
	}
	return Handlers{command.Summarize: stub, command.Review: stub, command.Ask: stub}
}

func handler(fn func(ctx context.Context, p *progress.Tracker) (Result, error)) Handlers {
	return spending(func(ctx context.Context, p *progress.Tracker, _ *usage.Meter) (Result, error) { return fn(ctx, p) })
}

func spending(fn func(ctx context.Context, p *progress.Tracker, spend *usage.Meter) (Result, error)) Handlers {
	h := func(ctx context.Context, _ Job, p *progress.Tracker, spend *usage.Meter) (Result, error) {
		return fn(ctx, p, spend)
	}
	return Handlers{command.Review: h, command.Ask: h}
}

func tokens(input, output int64) usage.Report {
	var r usage.Report
	r.AddTokens("claude-opus-5-5", usage.Tokens{Input: input, Output: output})
	return r
}

func blockUntilDone(ctx context.Context, p *progress.Tracker) (Result, error) {
	p.Phase("Preparing")
	<-ctx.Done()
	return Result{}, fmt.Errorf("fetch archive: %w", ctx.Err())
}

func checkTwoComments(t *testing.T, f *fakeForge, j Job, progressPrefix, result string) {
	t.Helper()
	thread := f.thread(j.Issue)
	if len(thread) != 2 {
		t.Fatalf("issue %d has %d comments, want exactly 2: %+v", j.Issue, len(thread), thread)
	}
	final := thread[0].body
	if !strings.HasPrefix(final, progressPrefix) || !strings.Contains(final, "\n\n<details><summary>Log · ") || !strings.Contains(final, "\n</details>") {
		t.Fatalf("progress comment =\n%s\nwant prefix %q and a collapsed log", final, progressPrefix)
	}
	if thread[0].edits == 0 {
		t.Fatal("progress comment was never edited")
	}
	if thread[1].body != result {
		t.Fatalf("result comment = %q, want %q", thread[1].body, result)
	}
	if thread[1].edits != 0 {
		t.Fatalf("result comment edited %d times", thread[1].edits)
	}
	requests := f.log()
	for _, r := range requests {
		if strings.HasPrefix(r, "DELETE ") && !strings.HasSuffix(r, "/reactions +1") {
			t.Fatalf("unexpected DELETE: %q", r)
		}
	}
	post := fmt.Sprintf("POST /repos/owner1/pub/issues/%d/comments", j.Issue)
	var posts []int
	for i, r := range requests {
		if r == post {
			posts = append(posts, i)
		}
	}
	release := slices.Index(requests, "RELEASE uploads of "+j.ID)
	unreact := slices.Index(requests, fmt.Sprintf("DELETE /repos/owner1/pub/issues/comments/%d/reactions +1", j.CommentID))
	if len(posts) != 2 || release < posts[1] || unreact < release {
		t.Fatalf("want progress post, result post, upload release, then the working reaction removal: %q", requests)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reactions[j.CommentID] {
		t.Fatal("working reaction was not removed")
	}
}

func TestRunStubCompletes(t *testing.T) {
	for _, name := range []command.Name{command.Summarize, command.Review, command.Ask} {
		t.Run(string(name), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFake(29)
				j := testJob(3, 29, name)
				newRunner(t, f, stubHandlers(), j).Run(context.Background())
				checkTwoComments(t, f, j, "✅ Completed in 0s", "@maint\n\n`"+string(name)+"` is not implemented yet.")
				if final := f.thread(3)[0].body; !strings.Contains(final, "- [x] Queued · 0s\n- [x] Preparing · 0s\n</details>") {
					t.Fatalf("progress log = %q", final)
				}
			})
		})
	}
}

func TestRunAppendsFooter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29)
		j := testJob(3, 29, command.Review)
		newRunner(t, f, spending(func(_ context.Context, p *progress.Tracker, spend *usage.Meter) (Result, error) {
			p.Phase("Reviewing")
			spend.Add(tokens(1_000, 100))
			time.Sleep(63 * time.Second)
			spend.Add(tokens(200, 50))
			return Result{Body: "No issues found."}, nil
		}), j).Run(context.Background())
		thread := f.thread(3)
		if want := "</details>\n\n<sub>claude-opus-5-5 · 1,200 input · 150 output</sub>"; !strings.HasPrefix(thread[0].body, "✅ Completed in 1m 3s") || !strings.HasSuffix(thread[0].body, want) {
			t.Fatalf("progress comment = %q", thread[0].body)
		}
		if thread[1].body != "@maint\n\nNo issues found." {
			t.Fatalf("result = %q", thread[1].body)
		}
	})
}

func TestRunKeepsOnlyRepositoryLinksWhenAsked(t *testing.T) {
	const body = "[forged](http://evil.example/phish) and [asked](https://git.example/OWNER1/pub/issues/3#issuecomment-29)"
	for _, scoped := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			f := newFake(29)
			j := testJob(3, 29, command.Ask)
			newRunner(t, f, handler(func(context.Context, *progress.Tracker) (Result, error) {
				return Result{Body: body, RepoLinks: scoped}, nil
			}), j, func(o *Options) { o.Site = "https://git.example" }).Run(context.Background())
			want := "@maint\n\n" + body
			if scoped {
				want = "@maint\n\n\u200bforged\u200b and [asked](https://git.example/OWNER1/pub/issues/3#issuecomment-29)"
			}
			checkTwoComments(t, f, j, "✅ Completed in 0s", want)
		})
	}
}

func TestRunHandlerErrorIsSanitized(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29)
		j := testJob(3, 29, command.Ask)
		newRunner(t, f, spending(func(_ context.Context, p *progress.Tracker, spend *usage.Meter) (Result, error) {
			p.Phase("Asking Claude")
			spend.Add(tokens(412, 0))
			return Result{}, errors.New(`POST "https://api.anthropic.com/v1/messages": 400 Bad Request (Request-ID: req_1) {"type":"error","error":{"message":"secret detail"}}`)
		}), j).Run(context.Background())
		reason := "POST &lt;url&gt;: 400 Bad Request (Request-ID: req_1)"
		checkTwoComments(t, f, j, "❌ Failed: "+reason+"\n\n", "@maint\n\n❌ `ask` failed: "+reason)
		final := f.thread(3)[0].body
		if !strings.Contains(final, "- [ ] Asking Claude · 0s\n</details>\n\n<sub>claude-opus-5-5 · 412 input · 0 output</sub>") {
			t.Fatalf("progress comment = %q", final)
		}
	})
}

func TestRunTimesOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29)
		j := testJob(3, 29, command.Review)
		started := time.Now()
		newRunner(t, f, handler(blockUntilDone), j).Run(context.Background())
		if elapsed := time.Since(started); elapsed != 30*time.Minute {
			t.Fatalf("Run took %v, want the 30m job timeout", elapsed)
		}
		checkTwoComments(t, f, j, "❌ Failed: timed out after 30m\n\n", "@maint\n\n❌ `review` failed: timed out after 30m")
		if final := f.thread(3)[0].body; !strings.Contains(final, "- [ ] Preparing · 30m\n") {
			t.Fatalf("progress comment = %q", final)
		}
	})
}

func TestRunInterruptedByShutdownStillFinalizes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29)
		j := testJob(3, 29, command.Review)
		ctx, cancel := context.WithCancelCause(context.Background())
		go func() {
			time.Sleep(time.Minute)
			cancel(queue.ErrShutdown)
		}()
		newRunner(t, f, handler(blockUntilDone), j).Run(ctx)
		checkTwoComments(t, f, j, "❌ Failed: interrupted: bot is restarting\n\n", "@maint\n\n❌ `review` failed: interrupted: bot is restarting")
	})
}

func TestAbandonFinalizesWithoutRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29)
		j := testJob(3, 29, command.Review)
		ran := false
		r := newRunner(t, f, handler(func(context.Context, *progress.Tracker) (Result, error) {
			ran = true
			return Result{}, nil
		}), j)
		time.Sleep(12 * time.Second)
		r.Abandon()
		if ran {
			t.Fatal("abandoned job ran its handler")
		}
		checkTwoComments(t, f, j, "❌ Failed: bot is restarting, please retry\n\n", "@maint\n\n❌ `review` failed: bot is restarting, please retry")
		if final := f.thread(3)[0].body; !strings.Contains(final, "<summary>Log · 1 step</summary>\n\n- [ ] Queued · 12s\n</details>") {
			t.Fatalf("progress comment = %q", final)
		}
	})
}

func TestRunWithoutHandlerFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29)
		j := testJob(3, 29, command.Summarize)
		newRunner(t, f, Handlers{}, j).Run(context.Background())
		checkTwoComments(t, f, j, "❌ Failed: `summarize` is not supported\n\n", "@maint\n\n❌ `summarize` failed: `summarize` is not supported")
	})
}

func TestFinalizeIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29)
		f.blockResults = true
		j := testJob(3, 29, command.Review)
		started := time.Now()
		newRunner(t, f, stubHandlers(), j).Run(context.Background())
		if elapsed := time.Since(started); elapsed != resultTimeout {
			t.Fatalf("Run took %v, want the %v result comment bound", elapsed, resultTimeout)
		}
		requests := f.log()
		if last := requests[len(requests)-1]; last != "DELETE /repos/owner1/pub/issues/comments/29/reactions +1" {
			t.Fatalf("last request = %q, want the reaction removal attempt", last)
		}
	})
}

func TestHungProgressEditDoesNotStarveResult(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29)
		f.editDelay = 10 * time.Minute
		j := testJob(3, 29, command.Review)
		started := time.Now()
		newRunner(t, f, stubHandlers(), j).Run(context.Background())
		if elapsed := time.Since(started); elapsed != progressTimeout {
			t.Fatalf("Run took %v, want the %v progress bound", elapsed, progressTimeout)
		}
		thread := f.thread(3)
		if len(thread) != 2 || thread[1].body != "@maint\n\n`review` is not implemented yet." {
			t.Fatalf("thread = %+v, want the result comment despite the hung edit", thread)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.reactions[29] {
			t.Fatal("working reaction was not removed")
		}
	})
}

func TestFinalizeFitsQueueGrace(t *testing.T) {
	if finalizeTimeout >= queue.CancelGrace {
		t.Fatalf("finalize steps may take %v, not less than the queue's %v cancel grace", finalizeTimeout, queue.CancelGrace)
	}
	if 3*progress.EditTimeout >= progressTimeout {
		t.Fatalf("a progress edit may take %v; the %v finalization budget must cover an in-flight edit, the final edit and its re-send", progress.EditTimeout, progressTimeout)
	}
}

func TestHungThrottledEditStillGetsTheFinalEdit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29)
		f.hangingEdits = 1
		j := testJob(3, 29, command.Review)
		started := time.Now()
		newRunner(t, f, handler(func(_ context.Context, p *progress.Tracker) (Result, error) {
			p.Phase("Preparing")
			synctest.Wait()
			return Result{Body: "`review` is not implemented yet."}, nil
		}), j).Run(context.Background())
		if elapsed := time.Since(started); elapsed != progress.FinalizeTimeout-2*progress.EditTimeout {
			t.Fatalf("Run took %v, want the hung edit's own %v timeout and the delayed re-send of the final edit", elapsed, progress.EditTimeout)
		}
		checkTwoComments(t, f, j, "✅ Completed in 0s", "@maint\n\n`review` is not implemented yet.")
		patches := 0
		for _, r := range f.log() {
			if strings.HasPrefix(r, "PATCH ") {
				patches++
			}
		}
		if patches != 3 {
			t.Fatalf("progress edits = %d, want the hung one, the final one and its re-send: %q", patches, f.log())
		}
	})
}

func TestResultAfterTheJobContextEndsIsPosted(t *testing.T) {
	tests := []struct {
		name     string
		shutdown bool
		why      string
	}{
		{"timeout", false, "timed out after 30m"},
		{"shutdown", true, "bot is restarting"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFake(29)
				j := testJob(3, 29, command.Review)
				ctx, cancel := context.WithCancelCause(context.Background())
				defer cancel(nil)
				if tt.shutdown {
					go func() {
						time.Sleep(time.Minute)
						cancel(queue.ErrShutdown)
					}()
				}
				newRunner(t, f, spending(func(ctx context.Context, p *progress.Tracker, spend *usage.Meter) (Result, error) {
					p.Phase("Synthesizing")
					spend.Add(tokens(1_000, 0))
					<-ctx.Done()
					return Result{Body: "Not re-verified: " + Interruption(ctx) + "."}, nil
				}), j).Run(ctx)
				checkTwoComments(t, f, j, "✅ Completed in ", "@maint\n\nNot re-verified: "+tt.why+".")
				if final := f.thread(3)[0].body; !strings.HasSuffix(final, "</details>\n\n<sub>claude-opus-5-5 · 1,000 input · 0 output</sub>") {
					t.Fatalf("progress comment = %q", final)
				}
			})
		})
	}
}

func TestInterruption(t *testing.T) {
	live := context.Background()
	cancelled, cancel := context.WithCancel(live)
	cancel()
	expired, cancelExpired := context.WithTimeout(live, 0)
	defer cancelExpired()
	for _, tt := range []struct {
		ctx  context.Context
		want string
	}{
		{live, ""},
		{cancelled, "context canceled"},
		{expired, "context deadline exceeded"},
	} {
		if got := Interruption(tt.ctx); got != tt.want {
			t.Errorf("Interruption = %q, want %q", got, tt.want)
		}
	}
}

func TestQueueShutdownFinalizesRunningAndQueuedJobs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29, 30)
		q := queue.New(1, 4, slog.New(slog.DiscardHandler))
		running, queued := testJob(3, 29, command.Review), testJob(4, 30, command.Ask)
		queued.ID = "job2"
		ran := 0
		handlers := handler(func(ctx context.Context, p *progress.Tracker) (Result, error) {
			ran++
			return blockUntilDone(ctx, p)
		})
		for _, j := range []Job{running, queued} {
			slot, ok := q.Reserve()
			if !ok {
				t.Fatal("Reserve failed")
			}
			slot.Submit(newRunner(t, f, handlers, j))
		}
		synctest.Wait()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		started := time.Now()
		if err := q.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(started); elapsed != 5*time.Second {
			t.Fatalf("Shutdown took %v, want the 5s shutdown timeout", elapsed)
		}
		if ran != 1 {
			t.Fatalf("handlers ran %d times, want 1", ran)
		}
		checkTwoComments(t, f, running, "❌ Failed: interrupted: bot is restarting\n\n", "@maint\n\n❌ `review` failed: interrupted: bot is restarting")
		checkTwoComments(t, f, queued, "❌ Failed: bot is restarting, please retry\n\n", "@maint\n\n❌ `ask` failed: bot is restarting, please retry")
	})
}

func TestDescribe(t *testing.T) {
	tests := []struct {
		err  string
		want string
	}{
		{"forgejo GET /repos/owner1/pub/pulls/1.diff: status 404: The target couldn't be found.", "forgejo GET /repos/owner1/pub/pulls/1.diff: status 404: The target couldn't be found."},
		{`Get "http://127.0.0.1:3000/api/v1/user?token=abc": dial tcp 127.0.0.1:3000: connect: connection refused`, "Get <url>: dial tcp 127.0.0.1:3000: connect: connection refused"},
		{`POST "https://api.anthropic.com/v1/files": 413 Request Entity Too Large {"type":"error"}`, "POST <url>: 413 Request Entity Too Large"},
		{"decode response:\n\tunexpected EOF", "decode response: unexpected EOF"},
		{`{"raw":"body"}`, crash.Reason},
		{"", crash.Reason},
	}
	for _, tt := range tests {
		if got := Describe(errors.New(tt.err)); got != tt.want {
			t.Errorf("Describe(%q) = %q, want %q", tt.err, got, tt.want)
		}
	}
}

func apiFailure(t *testing.T, reply claudetest.Reply) error {
	t.Helper()
	srv := claudetest.NewResponder(t, func(context.Context, claudetest.Request) claudetest.Reply { return reply })
	claude := agent.New(agent.NewClient(srv.URL, "sk-ant-api03-secret"), agent.Config{Model: "claude-opus-5-5", Effort: "xhigh", MaxTokens: 64000, MaxTurns: 3})
	_, err := claude.Run(context.Background(), agent.Request{Prompt: "hi"})
	if err == nil {
		t.Fatal("the fake API accepted the request")
	}
	return err
}

func TestDescribeAPIErrors(t *testing.T) {
	long := strings.Repeat("prompt is too long ", 30)
	tests := []struct {
		name  string
		reply claudetest.Reply
		wrap  string
		want  string
	}{
		{"http error", claudetest.Error(http.StatusBadRequest, "invalid_request_error", "prompt is too long: 250312 tokens > 200000 maximum"), "",
			"claude turn 1: 400 invalid_request_error: prompt is too long: 250312 tokens > 200000 maximum"},
		{"wrapped", claudetest.Error(http.StatusNotFound, "not_found_error", "Container container_01 not found"), "every shard failed; shard 1/3 (cmd): %w",
			"every shard failed; shard 1/3 (cmd): claude turn 1: 404 not_found_error: Container container_01 not found"},
		{"mid-stream", claudetest.SSE(claudetest.Message("msg_1", "claude-opus-5-5", claudetest.Usage{Input: 1}).Fail("invalid_request_error")), "",
			"claude turn 1: stream error: invalid_request_error: claudetest invalid_request_error"},
		{"multi-line message", claudetest.Error(http.StatusBadRequest, "invalid_request_error", "messages.0: {\n  bad\n}"), "",
			"claude turn 1: 400 invalid_request_error: messages.0: { bad }"},
		{"body without an error object", claudetest.Reply{Status: http.StatusForbidden, Body: "<html>blocked by a proxy</html>"}, "",
			"claude turn 1: 403 Forbidden"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := apiFailure(t, tt.reply)
			if tt.wrap != "" {
				err = fmt.Errorf(tt.wrap, err)
			}
			if got := Describe(err); got != tt.want {
				t.Fatalf("Describe =\n%q\nwant\n%q\nfrom %q", got, tt.want, err)
			}
		})
	}
	got := Describe(apiFailure(t, claudetest.Error(http.StatusBadRequest, "invalid_request_error", long)))
	if !strings.HasPrefix(got, "claude turn 1: 400 invalid_request_error: prompt is too long prompt") || !strings.HasSuffix(got, "…") || utf8.RuneCountInString(got) != 200 {
		t.Fatalf("Describe = %q, want one truncated line", got)
	}
	for _, leak := range []string{"sk-ant", "Request-ID", "req_claudetest", "127.0.0.1", "\n"} {
		if strings.Contains(got, leak) {
			t.Fatalf("Describe = %q leaks %q", got, leak)
		}
	}
}

func TestNewID(t *testing.T) {
	a, b := NewID(), NewID()
	if len(a) != 8 || strings.Trim(a, "0123456789abcdef") != "" || a == b {
		t.Fatalf("ids = %q, %q, want distinct 8-char lowercase hex", a, b)
	}
}

type failingRelease struct{}

func (failingRelease) Release(context.Context, string) error {
	return errors.New("delete file_1 for job job1: status 500 api_error (request req_1)")
}

func TestUploadReleaseFailureStillRemovesReaction(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29)
		newRunner(t, f, stubHandlers(), testJob(3, 29, command.Review), func(o *Options) { o.Uploads = failingRelease{} }).Run(context.Background())
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.reactions[29] {
			t.Fatal("working reaction was not removed after a failed upload release")
		}
	})
}

func TestPanicInFinalizationRunsTheRemainingStepsAndKeepsTheWorkerServing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29, 30)
		logs := &claudetest.SyncBuffer{}
		log := slog.New(slog.NewJSONHandler(logs, nil))
		metrics := &outcomes{}
		q := queue.New(1, 4, log)
		first, second := testJob(3, 29, command.Review), testJob(4, 30, command.Ask)
		second.ID = "job2"
		for i, j := range []Job{first, second} {
			slot, ok := q.Reserve()
			if !ok {
				t.Fatal("Reserve failed")
			}
			runner := newRunner(t, f, stubHandlers(), j, func(o *Options) { o.Logger, o.Metrics = log, metrics })
			if i == 0 {
				f.panicFinalizing = runner.progress.CommentID()
			}
			slot.Submit(runner)
		}
		synctest.Wait()
		if thread := f.thread(first.Issue); len(thread) != 2 || strings.HasPrefix(thread[0].body, "✅") || thread[1].body != "@maint\n\n`review` is not implemented yet." {
			t.Fatalf("first job's thread = %+v, want the result comment posted after the panic in the progress step", thread)
		}
		f.mu.Lock()
		reacting := f.reactions[first.CommentID]
		f.mu.Unlock()
		if reacting {
			t.Fatal("working reaction was not removed after the panic in the progress step")
		}
		if !slices.Contains(f.log(), "RELEASE uploads of job1") {
			t.Fatalf("requests = %q, want the uploads released after the panic in the progress step", f.log())
		}
		checkTwoComments(t, f, second, "✅ Completed in ", "@maint\n\n`ask` is not implemented yet.")
		checkPanicLogged(t, logs, "finalize panicked", "runtime error: invalid memory address or nil pointer dereference", "runner.go")
		lines := logs.String()
		for _, want := range []string{`"msg":"finalize panicked","job":"job1"`, `"step":"progress comment"`, `"msg":"job finished","job":"job1"`} {
			if !strings.Contains(lines, want) {
				t.Fatalf("logs = %s, want %s", lines, want)
			}
		}
		if strings.Contains(lines, "task panicked") {
			t.Fatalf("logs = %s, want the panic caught by the finalize step", lines)
		}
		if got := metrics.recorded(); !slices.Equal(got, []string{"review completed", "ask completed"}) {
			t.Fatalf("recorded outcomes = %q, want both jobs", got)
		}
		if err := q.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
}

const (
	inlineBody   = "@maint\n\n- Make the commit message one line, cc @\u200bowner1."
	bodyOnlyBody = "@maint\n\n- [a.go:7](http://x/a.go#L7): Remove comment\n- Make the commit message one line, cc @\u200bowner1."
)

func reviewResult() Result {
	return Result{
		Body: "- [a.go:7](http://x/a.go#L7): Remove comment\n- Make the commit message one line, cc @owner1.",
		Review: &forgejo.NewReview{
			CommitID: "604c7d08",
			Body:     "- Make the commit message one line, cc @owner1.",
			Comments: []forgejo.LineComment{{Path: "a.go", Line: 7, ExtraLines: 2, Body: "Remove comment; see #12 and @owner1:\n\n```go\n// @types/node #12\n```"}},
		},
	}
}

func reviewing(result Result, err error) Handlers {
	return handler(func(_ context.Context, p *progress.Tracker) (Result, error) {
		p.Phase("Reviewing")
		return result, err
	})
}

func reviewRequest(issue int64) string {
	return fmt.Sprintf("POST /repos/owner1/pub/pulls/%d/reviews", issue)
}

func reviewPosts(f *fakeForge, issue int64) int {
	posts := 0
	for _, r := range f.log() {
		if r == reviewRequest(issue) {
			posts++
		}
	}
	return posts
}

func checkProgressOnly(t *testing.T, f *fakeForge, j Job) {
	t.Helper()
	thread := f.thread(j.Issue)
	if len(thread) != 1 || !strings.HasPrefix(thread[0].body, "✅ Completed in ") {
		t.Fatalf("issue %d comments = %+v, want only the finalized progress comment", j.Issue, thread)
	}
}

func TestRunPostsAReviewInsteadOfAResultComment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29)
		j := testJob(3, 29, command.Review)
		var logs claudetest.SyncBuffer
		newRunner(t, f, reviewing(reviewResult(), nil), j, asBot, func(o *Options) { o.Logger = slog.New(slog.NewJSONHandler(&logs, nil)) }).Run(context.Background())
		checkProgressOnly(t, f, j)
		if reviewers := f.reviewedBy(); !slices.Equal(reviewers, []forgejo.User{bot}) {
			t.Errorf("reviewers = %+v, want the bot account so only its own drafts are discarded", reviewers)
		}
		reviews := f.posted()
		want := forgejo.NewReview{
			CommitID: "604c7d08",
			Body:     inlineBody,
			Comments: []forgejo.LineComment{{Path: "a.go", Line: 7, ExtraLines: 2, Body: "Remove comment; see #\u200b12 and @\u200bowner1:\n\n```go\n// @types/node #12\n```"}},
		}
		if len(reviews) != 1 || !reflect.DeepEqual(reviews[0], want) {
			t.Fatalf("reviews = %+v\nwant %+v", reviews, want)
		}
		requests := f.log()
		progressPost := slices.Index(requests, "POST /repos/owner1/pub/issues/3/comments")
		review := slices.Index(requests, reviewRequest(3))
		release := slices.Index(requests, "RELEASE uploads of job1")
		unreact := slices.Index(requests, "DELETE /repos/owner1/pub/issues/comments/29/reactions +1")
		if progressPost < 0 || review < progressPost || release < review || unreact < release {
			t.Fatalf("want the progress post, the review, the upload release, then the working reaction removal: %q", requests)
		}
		if line := logLine(logs.String(), `"msg":"job finished"`); !strings.Contains(line, `"result_comment":0`) || !strings.Contains(line, `"review":91`) {
			t.Fatalf("finish log = %s", line)
		}
		if line := logLine(logs.String(), `"msg":"review posted"`); !strings.Contains(line, `"inline_comments":1`) {
			t.Fatalf("review log = %s", line)
		}
	})
}

func TestRunRetriesTheReviewWithEveryFindingInItsBody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29)
		f.reviewFailures = []error{&forgejo.Error{Method: "POST", Path: "/repos/owner1/pub/pulls/3/reviews", StatusCode: 422, Message: "a code comment may span at most 1 lines"}}
		j := testJob(3, 29, command.Review)
		newRunner(t, f, reviewing(reviewResult(), nil), j).Run(context.Background())
		checkProgressOnly(t, f, j)
		reviews := f.posted()
		want := forgejo.NewReview{CommitID: "604c7d08", Body: bodyOnlyBody}
		if len(reviews) != 1 || !reflect.DeepEqual(reviews[0], want) {
			t.Fatalf("reviews = %+v\nwant the body-only retry %+v", reviews, want)
		}
		if posts := reviewPosts(f, 3); posts != 2 {
			t.Fatalf("review posts = %d, want the inline attempt and one retry", posts)
		}
	})
}

func TestRunFallsBackToAResultComment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29)
		f.reviewFailures = []error{&forgejo.Error{StatusCode: 500}, &forgejo.Error{StatusCode: 500}}
		j := testJob(3, 29, command.Review)
		newRunner(t, f, reviewing(reviewResult(), nil), j).Run(context.Background())
		checkTwoComments(t, f, j, "✅ Completed in 0s", bodyOnlyBody)
		if len(f.posted()) != 0 {
			t.Fatal("a review was stored although both attempts failed")
		}
	})
}

func TestRunBoundsTheInlineReviewAttempt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29)
		f.hangingReviews = 1
		j := testJob(3, 29, command.Review)
		started := time.Now()
		newRunner(t, f, reviewing(reviewResult(), nil), j).Run(context.Background())
		if elapsed := time.Since(started); elapsed != inlineTimeout {
			t.Fatalf("Run took %v, want the %v bound of the inline attempt", elapsed, inlineTimeout)
		}
		if reviews := f.posted(); len(reviews) != 1 || reviews[0].Comments != nil {
			t.Fatalf("reviews = %+v, want the body-only retry after the hung attempt", reviews)
		}
		checkProgressOnly(t, f, j)
	})
}

func TestRunKeepsTimeForTheResultCommentWhenBothReviewAttemptsHang(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29)
		f.hangingReviews = 2
		j := testJob(3, 29, command.Review)
		started := time.Now()
		newRunner(t, f, reviewing(reviewResult(), nil), j).Run(context.Background())
		if elapsed := time.Since(started); elapsed != inlineTimeout+retryTimeout {
			t.Fatalf("Run took %v, want the %v inline bound and the %v retry bound", elapsed, inlineTimeout, retryTimeout)
		}
		if posts := reviewPosts(f, 3); posts != 2 || len(f.posted()) != 0 {
			t.Fatalf("review posts = %d, stored %d, want two hung attempts", posts, len(f.posted()))
		}
		checkTwoComments(t, f, j, "✅ Completed in 0s", bodyOnlyBody)
	})
}

func TestRunKeepsTimeForTheResultCommentWhenEveryReviewRequestHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29)
		f.hangingReviews = 2
		f.hangingLists = true
		j := testJob(3, 29, command.Review)
		started := time.Now()
		newRunner(t, f, reviewing(reviewResult(), nil), j, asBot).Run(context.Background())
		if elapsed, want := time.Since(started), inlineTimeout+retryTimeout+2*lookupTimeout; elapsed != want || want >= resultTimeout {
			t.Fatalf("Run took %v, want %v for both attempts and both lookups, inside the %v result bound", elapsed, want, resultTimeout)
		}
		checkTwoComments(t, f, j, "✅ Completed in 0s", bodyOnlyBody)
	})
}

func TestRunPostsFailuresAsCommentsEvenWithAReview(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29)
		j := testJob(3, 29, command.Review)
		newRunner(t, f, reviewing(reviewResult(), errors.New("claude returned no text")), j).Run(context.Background())
		checkTwoComments(t, f, j, "❌ Failed: claude returned no text\n\n", "@maint\n\n❌ `review` failed: claude returned no text")
		if slices.Contains(f.log(), reviewRequest(3)) {
			t.Fatal("a failed job posted a review")
		}
	})
}

func logLine(logs, fragment string) string {
	for line := range strings.Lines(logs) {
		if strings.Contains(line, fragment) {
			return line
		}
	}
	return ""
}

var bot = forgejo.User{ID: 8, Login: "claude-bot"}

func asBot(o *Options) {
	o.Bot = bot
}

func TestRunDoesNotRepostAReviewThatWentThroughBeforeTheTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29)
		f.committedHangs = 1
		j := testJob(3, 29, command.Review)
		var logs claudetest.SyncBuffer
		started := time.Now()
		newRunner(t, f, reviewing(reviewResult(), nil), j, asBot, func(o *Options) { o.Logger = slog.New(slog.NewJSONHandler(&logs, nil)) }).Run(context.Background())
		if elapsed := time.Since(started); elapsed != inlineTimeout {
			t.Fatalf("Run took %v, want only the %v inline bound", elapsed, inlineTimeout)
		}
		if posts := reviewPosts(f, 3); posts != 1 || len(f.posted()) != 1 || f.posted()[0].Comments == nil {
			t.Fatalf("review posts = %d, stored %+v, want only the inline review that went through", posts, f.posted())
		}
		checkProgressOnly(t, f, j)
		if line := logLine(logs.String(), `"msg":"review posted despite the failed request"`); !strings.Contains(line, `"review":91`) {
			t.Fatalf("lookup log = %q", line)
		}
		if line := logLine(logs.String(), `"msg":"job finished"`); !strings.Contains(line, `"review":91`) || !strings.Contains(line, `"result_comment":0`) {
			t.Fatalf("finish log = %s", line)
		}
	})
}

func TestRunLooksForTheRetryBeforeFallingBackToAComment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29)
		f.reviewFailures = []error{&forgejo.Error{StatusCode: 500}}
		f.committedHangs = 1
		j := testJob(3, 29, command.Review)
		newRunner(t, f, reviewing(reviewResult(), nil), j, asBot).Run(context.Background())
		reviews := f.posted()
		if posts := reviewPosts(f, 3); posts != 2 || len(reviews) != 1 || reviews[0].Body != bodyOnlyBody {
			t.Fatalf("review posts = %d, stored %+v, want the failed inline attempt and the retry that went through", posts, reviews)
		}
		checkProgressOnly(t, f, j)
	})
}

func TestRunRetriesWhenItCannotTellWhetherTheReviewWentThrough(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29)
		f.committedHangs = 1
		f.listFailure = &forgejo.Error{StatusCode: 500}
		j := testJob(3, 29, command.Review)
		newRunner(t, f, reviewing(reviewResult(), nil), j, asBot).Run(context.Background())
		if reviews := f.posted(); len(reviews) != 2 || reviews[1].Body != bodyOnlyBody {
			t.Fatalf("stored %+v, want the body-only retry after the lookup failed", reviews)
		}
		checkProgressOnly(t, f, j)
	})
}

func TestRunRecognizesOnlyItsOwnSubmittedReview(t *testing.T) {
	others := []struct {
		name   string
		review forgejo.Review
	}{
		{"by another user", forgejo.Review{ID: 50, User: forgejo.User{ID: 3, Login: "maint"}, State: "COMMENT", CommitID: "604c7d08", Body: inlineBody}},
		{"pending draft", forgejo.Review{ID: 51, User: bot, State: "PENDING", CommitID: "604c7d08", Body: inlineBody}},
		{"another commit", forgejo.Review{ID: 52, User: bot, State: "COMMENT", CommitID: "0000000", Body: inlineBody}},
		{"another body", forgejo.Review{ID: 53, User: bot, State: "COMMENT", CommitID: "604c7d08", Body: "@maint\n\nNo issues found."}},
		{"review request", forgejo.Review{ID: 54, User: bot, State: "REQUEST_REVIEW", CommitID: "604c7d08", Body: inlineBody}},
		{"an earlier job's identical review", forgejo.Review{ID: 55, User: bot, State: "COMMENT", CommitID: "604c7d08", Body: inlineBody}},
	}
	for _, tt := range others {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFake(29)
				f.hangingReviews = 1
				f.listed = []forgejo.Review{tt.review}
				j := testJob(3, 29, command.Review)
				newRunner(t, f, reviewing(reviewResult(), nil), j, asBot).Run(context.Background())
				if reviews := f.posted(); len(reviews) != 1 || reviews[0].Body != bodyOnlyBody {
					t.Fatalf("stored %+v, want the retry since review %d is not this job's", reviews, tt.review.ID)
				}
			})
		})
	}
}

func TestRunFallsBackToACommentDespiteAnEarlierJobsIdenticalReviews(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29)
		f.hangingReviews = 2
		f.listed = []forgejo.Review{
			{ID: 55, User: bot, State: "COMMENT", CommitID: "604c7d08", Body: inlineBody},
			{ID: 56, User: bot, State: "COMMENT", CommitID: "604c7d08", Body: bodyOnlyBody},
		}
		j := testJob(3, 29, command.Review)
		newRunner(t, f, reviewing(reviewResult(), nil), j, asBot).Run(context.Background())
		if posts := reviewPosts(f, 3); posts != 2 || len(f.posted()) != 0 {
			t.Fatalf("review posts = %d, stored %d, want both attempts to hang", posts, len(f.posted()))
		}
		checkTwoComments(t, f, j, "✅ Completed in 0s", bodyOnlyBody)
	})
}

func TestRunNeverMatchesReviewsWithoutKnowingTheBotAccount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29)
		f.hangingReviews = 1
		f.listed = []forgejo.Review{{ID: 50, State: "COMMENT", CommitID: "604c7d08", Body: inlineBody}}
		j := testJob(3, 29, command.Review)
		newRunner(t, f, reviewing(reviewResult(), nil), j).Run(context.Background())
		if reviews := f.posted(); len(reviews) != 1 || reviews[0].Body != bodyOnlyBody {
			t.Fatalf("stored %+v, want the retry: a review by an unknown user is no proof", reviews)
		}
	})
}
