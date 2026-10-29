package dispatch

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/command"
	"git.opengrind.org/open-grind/claude-bot/internal/crash"
	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
	"git.opengrind.org/open-grind/claude-bot/internal/job"
	"git.opengrind.org/open-grind/claude-bot/internal/progress"
	"git.opengrind.org/open-grind/claude-bot/internal/queue"
	"git.opengrind.org/open-grind/claude-bot/internal/ratelimit"
	"git.opengrind.org/open-grind/claude-bot/internal/render"
)

const (
	intakeTimeout  = time.Minute
	startTimeout   = 20 * time.Second
	cleanupTimeout = 30 * time.Second
	CancelGrace    = startTimeout + cleanupTimeout
	rateLimited    = "rate limited"
	queueFull      = "queue full"
	dailyBudget    = "daily budget"
)

type Forge interface {
	progress.Forge
	RepositoryByID(ctx context.Context, repoID int64) (forgejo.Repository, error)
	AddCommentReaction(ctx context.Context, owner, repo string, commentID int64, login, content string) error
	RemoveCommentReaction(ctx context.Context, owner, repo string, commentID int64, content string) error
}

type Budget interface {
	Exhausted() bool
}

type Recorder interface {
	RecordDrop(reason string)
}

type Request struct {
	Delivery string
	Event    forgejo.IssueCommentPayload
	Text     string
}

type Options struct {
	Forge            Forge
	Limiter          *ratelimit.Limiter
	Budget           Budget
	Metrics          Recorder
	Queue            *queue.Queue
	NewTask          func(job.Job, *progress.Tracker) queue.Task
	BotLogin         string
	BusyReaction     string
	Mention          string
	ProgressInterval time.Duration
	Logger           *slog.Logger
}

type Dispatcher struct {
	opts   Options
	base   context.Context
	cancel context.CancelFunc
	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
}

func New(opts Options) *Dispatcher {
	base, cancel := context.WithCancel(context.Background())
	return &Dispatcher{opts: opts, base: base, cancel: cancel}
}

func (d *Dispatcher) Dispatch(r Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		d.logger(r).Warn("dispatch dropped", "reason", "shutting down")
		return
	}
	d.wg.Go(func() {
		ctx, cancel := context.WithTimeout(d.base, intakeTimeout)
		defer cancel()
		in := &intake{d: d, log: d.logger(r)}
		in.run(ctx, r)
	})
}

func (d *Dispatcher) Shutdown(ctx context.Context) {
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()
	done := make(chan struct{})
	go func() {
		d.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
	d.cancel()
	<-done
}

type intake struct {
	d         *Dispatcher
	log       *slog.Logger
	repo      forgejo.Repository
	comment   int64
	slot      *queue.Slot
	reacted   bool
	job       job.Job
	tracker   *progress.Tracker
	handedOff bool
}

func (in *intake) run(ctx context.Context, r Request) {
	crash.Guard(in.log, "dispatch panicked", func() { in.handle(ctx, r) })
	crash.Guard(in.log, "dispatch cleanup panicked", func() { in.settle(ctx) })
}

func (in *intake) handle(ctx context.Context, r Request) {
	d := in.d
	repo, err := d.opts.Forge.RepositoryByID(ctx, r.Event.Repository.ID)
	switch {
	case forgejo.IsNotFound(err):
		in.log.Info("dispatch ignored", "reason", "repository not visible")
		return
	case err != nil:
		in.log.Error("dispatch failed", "step", "resolve repository", "err", err)
		return
	}
	in.repo, in.comment = repo, r.Event.Comment.ID
	in.log = in.log.With("repo", repo.FullName)
	if !repo.Public() {
		in.log.Info("dispatch ignored", "reason", "not public")
		return
	}
	requester := r.Event.Comment.User.Login
	if p := r.Event.Repository.Permissions; p == nil || !(p.Admin || p.Push) {
		in.log.Info("dispatch denied", "reason", "no write access")
		return
	}
	cmd := command.Parse(r.Text)
	in.log = in.log.With("command", string(cmd.Name))
	if cmd.Name == command.Help {
		in.help(ctx, r.Event.Issue.Number, requester)
		return
	}
	if !in.admit(ctx, requester) {
		return
	}
	in.start(ctx, job.Job{
		ID:        job.NewID(),
		Delivery:  r.Delivery,
		Repo:      repo,
		Issue:     r.Event.Issue.Number,
		IsPull:    r.Event.IsPull,
		CommentID: r.Event.Comment.ID,
		Requester: requester,
		Command:   cmd,
	})
}

func (in *intake) admit(ctx context.Context, requester string) bool {
	d := in.d
	if d.opts.Budget.Exhausted() {
		in.busy(ctx, dailyBudget)
		return false
	}
	slot, ok := d.opts.Queue.Reserve()
	if !ok {
		in.busy(ctx, queueFull)
		return false
	}
	in.slot = slot
	if !d.opts.Limiter.Allow(requester, in.repo.ID, time.Now()) {
		slot.Release()
		in.busy(ctx, rateLimited)
		return false
	}
	return true
}

func (in *intake) start(ctx context.Context, j job.Job) {
	if err := ctx.Err(); err != nil {
		in.log.Warn("dispatch dropped", "reason", "intake ended", "err", err)
		return
	}
	started, cancel := context.WithTimeout(context.WithoutCancel(ctx), startTimeout)
	defer cancel()
	d := in.d
	in.job = j
	in.reacted = in.react(started, job.WorkingReaction, "working reaction")
	tracker, err := progress.Start(started, progress.Options{
		Forge:     d.opts.Forge,
		Owner:     j.Repo.Owner.Login,
		Repo:      j.Repo.Name,
		Issue:     j.Issue,
		Command:   string(j.Command.Name),
		Requester: j.Requester,
		Interval:  d.opts.ProgressInterval,
		Logger:    in.log,
	})
	if err != nil {
		in.log.Error("dispatch failed", "step", "progress comment", "err", err)
		return
	}
	in.tracker = tracker
	in.slot.Submit(d.opts.NewTask(j, tracker))
	in.handedOff = true
	in.log.Info("dispatch queued", "job", j.ID, "progress_comment", tracker.CommentID())
}

func (in *intake) settle(ctx context.Context) {
	if in.handedOff {
		return
	}
	if in.slot != nil {
		in.slot.Release()
	}
	if in.tracker == nil && !in.reacted {
		return
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if in.tracker != nil {
		in.fail(cleanup)
	}
	if in.reacted {
		if err := in.d.opts.Forge.RemoveCommentReaction(cleanup, in.repo.Owner.Login, in.repo.Name, in.comment, job.WorkingReaction); err != nil {
			in.log.Error("dispatch failed", "step", "remove working reaction", "err", err)
		}
	}
}

func (in *intake) fail(ctx context.Context) {
	if err := in.tracker.Fail(ctx, crash.Reason, ""); err != nil {
		in.log.Error("dispatch failed", "step", "finalize progress comment", "err", err)
	}
	body := render.Result(in.job.Requester, render.Failure(string(in.job.Command.Name), crash.Reason))
	if _, err := in.d.opts.Forge.CreateIssueComment(ctx, in.repo.Owner.Login, in.repo.Name, in.job.Issue, body); err != nil {
		in.log.Error("dispatch failed", "step", "result comment", "err", err)
	}
}

func (in *intake) help(ctx context.Context, issue int64, requester string) {
	d := in.d
	if !d.opts.Limiter.Allow(requester, in.repo.ID, time.Now()) {
		in.busy(ctx, rateLimited)
		return
	}
	body := render.Reply(requester, command.HelpText(d.opts.Mention))
	reply, err := d.opts.Forge.CreateIssueComment(ctx, in.repo.Owner.Login, in.repo.Name, issue, body)
	if err != nil {
		in.log.Error("dispatch failed", "step", "help reply", "err", err)
		return
	}
	in.log.Info("help replied", "reply", reply.ID)
}

func (in *intake) busy(ctx context.Context, reason string) {
	in.log.Info("dispatch dropped", "reason", reason)
	in.d.opts.Metrics.RecordDrop(strings.ReplaceAll(reason, " ", "_"))
	in.react(ctx, in.d.opts.BusyReaction, "busy reaction")
}

func (in *intake) react(ctx context.Context, content, step string) bool {
	if err := in.d.opts.Forge.AddCommentReaction(ctx, in.repo.Owner.Login, in.repo.Name, in.comment, in.d.opts.BotLogin, content); err != nil {
		in.log.Error("dispatch failed", "step", step, "err", err)
		return false
	}
	return true
}

func (d *Dispatcher) logger(r Request) *slog.Logger {
	return d.opts.Logger.With(
		"delivery", r.Delivery,
		"repo_id", r.Event.Repository.ID,
		"issue", r.Event.Issue.Number,
		"comment", r.Event.Comment.ID,
		"user", r.Event.Comment.User.Login,
	)
}
