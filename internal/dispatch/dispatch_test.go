package dispatch

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/command"
	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
	"git.opengrind.org/open-grind/claude-bot/internal/job"
	"git.opengrind.org/open-grind/claude-bot/internal/progress"
	"git.opengrind.org/open-grind/claude-bot/internal/queue"
	"git.opengrind.org/open-grind/claude-bot/internal/ratelimit"
)

type fakeForge struct {
	mu           sync.Mutex
	repos        map[int64]forgejo.Repository
	repoErr      error
	repoPanics   bool
	removePanics bool
	repoDelay    time.Duration
	createDelay  time.Duration
	block        bool
	repoGate     chan struct{}
	createGate   chan struct{}
	reactGate    chan struct{}
	edits        []string
	commentErr   error
	reactErr     error
	comments     []string
	reactions    []string
	events       []string
}

func (f *fakeForge) RepositoryByID(ctx context.Context, repoID int64) (forgejo.Repository, error) {
	if f.repoPanics {
		var repos []forgejo.Repository
		return repos[repoID], nil
	}
	if f.block {
		<-ctx.Done()
		return forgejo.Repository{}, ctx.Err()
	}
	if err := pause(ctx, f.repoDelay); err != nil {
		return forgejo.Repository{}, err
	}
	if f.repoGate != nil {
		<-f.repoGate
	}
	if f.repoErr != nil {
		return forgejo.Repository{}, f.repoErr
	}
	r, ok := f.repos[repoID]
	if !ok {
		return forgejo.Repository{}, &forgejo.Error{StatusCode: 404}
	}
	return r, nil
}

func (f *fakeForge) event(e string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, e)
}

func pause(ctx context.Context, d time.Duration) error {
	if d == 0 {
		return nil
	}
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f *fakeForge) CreateIssueComment(ctx context.Context, owner, repo string, index int64, body string) (forgejo.Comment, error) {
	f.event("create comment")
	if f.createGate != nil {
		<-f.createGate
	}
	if err := pause(ctx, f.createDelay); err != nil {
		return forgejo.Comment{}, err
	}
	if f.commentErr != nil {
		return forgejo.Comment{}, f.commentErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.comments = append(f.comments, fmt.Sprintf("%s/%s#%d %s", owner, repo, index, body))
	return forgejo.Comment{ID: int64(1000 + len(f.comments))}, nil
}

func (f *fakeForge) EditIssueComment(_ context.Context, _, _ string, _ int64, body string) error {
	f.event("edit comment")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.edits = append(f.edits, body)
	return nil
}

func (f *fakeForge) AddCommentReaction(_ context.Context, owner, repo string, commentID int64, login, content string) error {
	f.event("add " + content)
	if f.reactGate != nil {
		<-f.reactGate
	}
	if f.reactErr != nil {
		return f.reactErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reactions = append(f.reactions, fmt.Sprintf("%s/%s comment %d %s by %s", owner, repo, commentID, content, login))
	return nil
}

func (f *fakeForge) RemoveCommentReaction(_ context.Context, owner, repo string, commentID int64, content string) error {
	f.event(fmt.Sprintf("remove %s from %s/%s comment %d", content, owner, repo, commentID))
	if f.removePanics {
		var reactions []string
		return errors.New(reactions[commentID])
	}
	return nil
}

func (f *fakeForge) snapshot() ([]string, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.comments...), append([]string(nil), f.reactions...)
}

func (f *fakeForge) history() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.events...)
}

type recordedTask struct {
	job      job.Job
	progress *progress.Tracker
	runs     *[]job.Job
	mu       *sync.Mutex
}

func (t recordedTask) Run(ctx context.Context) {
	t.mu.Lock()
	*t.runs = append(*t.runs, t.job)
	t.mu.Unlock()
	_ = t.progress.Complete(ctx, "")
}

func (t recordedTask) Abandon() {
	_ = t.progress.Fail(context.Background(), "abandoned", "")
}

type fakeBudget struct {
	exhausted atomic.Bool
}

func (b *fakeBudget) Exhausted() bool {
	return b.exhausted.Load()
}

type drops struct {
	mu      sync.Mutex
	reasons []string
}

func (d *drops) RecordDrop(reason string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reasons = append(d.reasons, reason)
}

func (d *drops) recorded() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.reasons)
}

type harness struct {
	forge   *fakeForge
	queue   *queue.Queue
	budget  *fakeBudget
	drops   *drops
	d       *Dispatcher
	logs    bytes.Buffer
	mu      sync.Mutex
	runs    []job.Job
	tasked  int
	newTask func(job.Job, *progress.Tracker) queue.Task
}

func newHarness(forge *fakeForge, q *queue.Queue, limiter *ratelimit.Limiter) *harness {
	h := &harness{forge: forge, queue: q, budget: &fakeBudget{}, drops: &drops{}}
	h.newTask = func(j job.Job, p *progress.Tracker) queue.Task {
		return recordedTask{job: j, progress: p, runs: &h.runs, mu: &h.mu}
	}
	h.d = New(Options{
		Forge:   forge,
		Limiter: limiter,
		Budget:  h.budget,
		Metrics: h.drops,
		Queue:   q,
		NewTask: func(j job.Job, p *progress.Tracker) queue.Task {
			h.mu.Lock()
			h.tasked++
			h.mu.Unlock()
			forge.event("task")
			return h.newTask(j, p)
		},
		BotLogin:         "claude-bot",
		BusyReaction:     "confused",
		Mention:          "claude",
		ProgressInterval: 3 * time.Second,
		Logger:           slog.New(slog.NewJSONHandler(&h.logs, nil)),
	})
	return h
}

func (h *harness) finish(t *testing.T) {
	t.Helper()
	h.d.Shutdown(context.Background())
	synctest.Wait()
	if err := h.queue.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func (h *harness) failedSteps(t *testing.T) []string {
	t.Helper()
	var steps []string
	lines := bufio.NewScanner(&h.logs)
	for lines.Scan() {
		var record struct {
			Step string `json:"step"`
		}
		if err := json.Unmarshal(lines.Bytes(), &record); err != nil {
			t.Fatal(err)
		}
		if record.Step != "" {
			steps = append(steps, record.Step)
		}
	}
	return steps
}

func publicRepo() forgejo.Repository {
	return forgejo.Repository{ID: 1, Name: "pub", FullName: "owner1/pub", Owner: forgejo.User{ID: 2, Login: "owner1", Visibility: "public"}}
}

func forge() *fakeForge {
	return &fakeForge{repos: map[int64]forgejo.Repository{1: publicRepo()}}
}

func request(login string, perms *forgejo.Permissions, text string) Request {
	return Request{
		Delivery: "d-" + login,
		Text:     text,
		Event: forgejo.IssueCommentPayload{
			Action:     "created",
			Issue:      forgejo.Issue{Number: 3},
			Comment:    forgejo.Comment{ID: 29, User: forgejo.User{ID: 5, Login: login}},
			Repository: forgejo.Repository{ID: 1, FullName: "spoofed/name", Permissions: perms},
			Sender:     forgejo.User{ID: 5, Login: login},
			IsPull:     true,
		},
	}
}

func push() *forgejo.Permissions {
	return &forgejo.Permissions{Push: true, Pull: true}
}

func pull() *forgejo.Permissions {
	return &forgejo.Permissions{Pull: true}
}

func TestHelpPostsOneReplyToResolvedRepo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(forge(), queue.New(1, 4, slog.New(slog.DiscardHandler)), ratelimit.New(10, 50))
		h.d.Dispatch(request("maint", push(), "help"))
		h.finish(t)
		comments, reactions := h.forge.snapshot()
		want := "owner1/pub#3 @maint\n\n" + command.HelpText("claude")
		if len(comments) != 1 || comments[0] != want {
			t.Fatalf("comments = %q, want [%q]", comments, want)
		}
		if len(reactions) != 0 || h.tasked != 0 {
			t.Fatalf("reactions = %q, tasks = %d", reactions, h.tasked)
		}
	})
}

func TestEmptyCommandIsHelp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(forge(), queue.New(1, 4, slog.New(slog.DiscardHandler)), ratelimit.New(10, 50))
		h.d.Dispatch(request("owner1", &forgejo.Permissions{Admin: true}, ""))
		h.finish(t)
		if comments, _ := h.forge.snapshot(); len(comments) != 1 || !strings.HasPrefix(comments[0], "owner1/pub#3 @owner1\n\n") {
			t.Fatalf("comments = %q", comments)
		}
	})
}

func TestCommandsPostProgressThenQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(forge(), queue.New(1, 4, slog.New(slog.DiscardHandler)), ratelimit.New(10, 50))
		h.d.Dispatch(request("maint", push(), "review please"))
		h.finish(t)
		if len(h.runs) != 1 {
			t.Fatalf("runs = %+v", h.runs)
		}
		got := h.runs[0]
		if len(got.ID) != 8 || got.Delivery != "d-maint" || got.Repo.FullName != "owner1/pub" || got.Issue != 3 || !got.IsPull || got.CommentID != 29 ||
			got.Requester != "maint" || got.Command != (command.Command{Name: command.Review, Text: "review please"}) {
			t.Fatalf("job = %+v", got)
		}
		comments, reactions := h.forge.snapshot()
		if want := "owner1/pub#3 ⏳ Working on `review` for @maint\n\n- [ ] **Queued** ⏳"; len(comments) != 1 || comments[0] != want {
			t.Fatalf("comments = %q, want [%q]", comments, want)
		}
		if want := "owner1/pub comment 29 +1 by claude-bot"; len(reactions) != 1 || reactions[0] != want {
			t.Fatalf("reactions = %q, want [%q]", reactions, want)
		}
		if events := h.forge.history(); len(events) < 3 || !slices.Equal(events[:3], []string{"add +1", "create comment", "task"}) {
			t.Fatalf("events = %q, want the working reaction, progress comment, then the task", events)
		}
	})
}

func TestProgressFailureReleasesSlot(t *testing.T) {
	tests := []struct {
		name     string
		reactErr error
		events   []string
	}{
		{"removes the added reaction", nil, []string{"add +1", "create comment", "remove +1 from owner1/pub comment 29"}},
		{"skips removing a failed reaction", errors.New("status 403: user is blocked"), []string{"add +1", "create comment"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := forge()
				f.reactErr = tt.reactErr
				f.commentErr = errors.New("status 403: You cannot change a locked issue.")
				h := newHarness(f, queue.New(0, 1, slog.New(slog.DiscardHandler)), ratelimit.New(10, 50))
				h.d.Dispatch(request("maint", push(), "review"))
				synctest.Wait()
				if h.tasked != 0 {
					t.Fatalf("tasks = %d, want 0", h.tasked)
				}
				if events := h.forge.history(); !slices.Equal(events, tt.events) {
					t.Fatalf("events = %q, want %q", events, tt.events)
				}
				slot, ok := h.queue.Reserve()
				if !ok {
					t.Fatal("slot was not released")
				}
				slot.Release()
				h.finish(t)
			})
		})
	}
}

func TestReactionFailureStillQueues(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := forge()
		f.reactErr = errors.New("status 403: user is blocked")
		h := newHarness(f, queue.New(1, 4, slog.New(slog.DiscardHandler)), ratelimit.New(10, 50))
		h.d.Dispatch(request("maint", push(), "summarize"))
		h.finish(t)
		if len(h.runs) != 1 {
			t.Fatalf("runs = %d, want 1", len(h.runs))
		}
		if events := h.forge.history(); len(events) < 3 || !slices.Equal(events[:3], []string{"add +1", "create comment", "task"}) {
			t.Fatalf("events = %q, want the working reaction, progress comment, then the task", events)
		}
	})
}

func TestReactionFailuresLogRoleSteps(t *testing.T) {
	tests := []struct {
		name  string
		queue func() *queue.Queue
		step  string
	}{
		{"working", func() *queue.Queue { return queue.New(0, 1, slog.New(slog.DiscardHandler)) }, "working reaction"},
		{"busy", func() *queue.Queue { return queue.New(0, 0, slog.New(slog.DiscardHandler)) }, "busy reaction"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := forge()
				f.reactErr = errors.New("status 403: user is blocked")
				h := newHarness(f, tt.queue(), ratelimit.New(10, 50))
				h.d.Dispatch(request("maint", push(), "review"))
				h.finish(t)
				if steps := h.failedSteps(t); !slices.Equal(steps, []string{tt.step}) {
					t.Fatalf("failed steps = %q, want [%q]", steps, tt.step)
				}
			})
		})
	}
}

func TestIgnoredRequestsHaveNoSideEffects(t *testing.T) {
	limited := publicRepo()
	limited.Owner.Visibility = "limited"
	private := publicRepo()
	private.Private = true
	internal := publicRepo()
	internal.Internal = true
	tests := []struct {
		name  string
		forge func() *fakeForge
		req   Request
	}{
		{"private repo", func() *fakeForge { f := forge(); f.repos[1] = private; return f }, request("maint", push(), "help")},
		{"internal repo", func() *fakeForge { f := forge(); f.repos[1] = internal; return f }, request("maint", push(), "help")},
		{"limited owner", func() *fakeForge { f := forge(); f.repos[1] = limited; return f }, request("maint", push(), "help")},
		{"repo not found", func() *fakeForge { f := forge(); delete(f.repos, 1); return f }, request("maint", push(), "help")},
		{"repo lookup error", func() *fakeForge { f := forge(); f.repoErr = errors.New("boom"); return f }, request("maint", push(), "help")},
		{"outsider denied", forge, request("outsider", pull(), "help")},
		{"outsider without permissions denied", forge, request("outsider", nil, "review")},
		{"read collaborator denied", forge, request("reader", pull(), "review")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(tt.forge(), queue.New(1, 4, slog.New(slog.DiscardHandler)), ratelimit.New(10, 50))
				h.d.Dispatch(tt.req)
				h.finish(t)
				comments, reactions := h.forge.snapshot()
				if len(comments) != 0 || len(reactions) != 0 || h.tasked != 0 {
					t.Fatalf("comments = %q, reactions = %q, tasks = %d", comments, reactions, h.tasked)
				}
			})
		})
	}
}

func TestUnauthorizedCallersSeeNoBusyReaction(t *testing.T) {
	tests := []struct {
		name    string
		queue   func() *queue.Queue
		limiter func() *ratelimit.Limiter
		spent   bool
	}{
		{"queue full", func() *queue.Queue { return queue.New(0, 0, slog.New(slog.DiscardHandler)) }, func() *ratelimit.Limiter { return ratelimit.New(10, 50) }, false},
		{"rate limited", func() *queue.Queue { return queue.New(1, 4, slog.New(slog.DiscardHandler)) }, func() *ratelimit.Limiter { return ratelimit.New(0, 0) }, false},
		{"daily budget spent", func() *queue.Queue { return queue.New(1, 4, slog.New(slog.DiscardHandler)) }, func() *ratelimit.Limiter { return ratelimit.New(10, 50) }, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(forge(), tt.queue(), tt.limiter())
				h.budget.exhausted.Store(tt.spent)
				for _, cmd := range []string{"help", "review", "summarize"} {
					h.d.Dispatch(request("outsider", pull(), cmd))
					h.d.Dispatch(request("orgpub", nil, cmd))
				}
				synctest.Wait()
				if comments, reactions := h.forge.snapshot(); len(comments) != 0 || len(reactions) != 0 || h.tasked != 0 {
					t.Fatalf("comments = %q, reactions = %q, tasks = %d, want an unauthorized caller to see nothing", comments, reactions, h.tasked)
				}
				if drops := h.drops.recorded(); len(drops) != 0 {
					t.Fatalf("drops = %q, want denials kept out of the busy counters", drops)
				}
				h.d.Dispatch(request("maint", push(), "review"))
				h.finish(t)
				if _, reactions := h.forge.snapshot(); len(reactions) != 1 || reactions[0] != "owner1/pub comment 29 confused by claude-bot" {
					t.Fatalf("reactions = %q, want the busy reaction for an authorized caller", reactions)
				}
			})
		})
	}
}

func TestRateLimitReactsBusy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(forge(), queue.New(1, 4, slog.New(slog.DiscardHandler)), ratelimit.New(1, 50))
		h.d.Dispatch(request("maint", push(), "help"))
		synctest.Wait()
		h.d.Dispatch(request("maint", push(), "review"))
		h.finish(t)
		comments, reactions := h.forge.snapshot()
		if len(comments) != 1 || h.tasked != 0 {
			t.Fatalf("comments = %q, tasks = %d", comments, h.tasked)
		}
		if want := "owner1/pub comment 29 confused by claude-bot"; len(reactions) != 1 || reactions[0] != want {
			t.Fatalf("reactions = %q, want [%q]", reactions, want)
		}
	})
}

func TestDeniedRequestsDoNotConsumeRateLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(forge(), queue.New(1, 4, slog.New(slog.DiscardHandler)), ratelimit.New(10, 1))
		h.d.Dispatch(request("outsider", pull(), "help"))
		synctest.Wait()
		h.d.Dispatch(request("maint", push(), "help"))
		h.finish(t)
		if comments, reactions := h.forge.snapshot(); len(comments) != 1 || len(reactions) != 0 {
			t.Fatalf("comments = %q, reactions = %q", comments, reactions)
		}
	})
}

func TestFullQueueReactsBusy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(forge(), queue.New(0, 1, slog.New(slog.DiscardHandler)), ratelimit.New(10, 50))
		h.d.Dispatch(request("maint", push(), "review"))
		synctest.Wait()
		h.d.Dispatch(request("maint", push(), "summarize"))
		h.finish(t)
		_, reactions := h.forge.snapshot()
		if h.tasked != 1 {
			t.Fatalf("tasks = %d, want 1", h.tasked)
		}
		want := []string{"owner1/pub comment 29 +1 by claude-bot", "owner1/pub comment 29 confused by claude-bot"}
		if !slices.Equal(reactions, want) {
			t.Fatalf("reactions = %q, want %q", reactions, want)
		}
	})
}

func TestDispatchAfterShutdownIsDropped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(forge(), queue.New(1, 4, slog.New(slog.DiscardHandler)), ratelimit.New(10, 50))
		h.d.Shutdown(context.Background())
		h.d.Dispatch(request("maint", push(), "help"))
		synctest.Wait()
		if comments, _ := h.forge.snapshot(); len(comments) != 0 {
			t.Fatalf("comments = %q", comments)
		}
		if err := h.queue.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestShutdownWaitsThenCancelsInFlightIntake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := forge()
		f.block = true
		h := newHarness(f, queue.New(1, 4, slog.New(slog.DiscardHandler)), ratelimit.New(10, 50))
		h.d.Dispatch(request("maint", push(), "help"))
		synctest.Wait()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		started := time.Now()
		h.d.Shutdown(ctx)
		if elapsed := time.Since(started); elapsed != 5*time.Second {
			t.Fatalf("Shutdown took %v, want the 5s deadline", elapsed)
		}
		if err := h.queue.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestIntakeTimesOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := forge()
		f.block = true
		h := newHarness(f, queue.New(1, 4, slog.New(slog.DiscardHandler)), ratelimit.New(10, 50))
		started := time.Now()
		h.d.Dispatch(request("maint", push(), "help"))
		h.d.Shutdown(context.Background())
		if elapsed := time.Since(started); elapsed != intakeTimeout {
			t.Fatalf("intake ran for %v, want %v", elapsed, intakeTimeout)
		}
		if err := h.queue.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
}
