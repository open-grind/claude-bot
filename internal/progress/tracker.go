package progress

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/crash"
	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
	"git.opengrind.org/open-grind/claude-bot/internal/render"
	"git.opengrind.org/open-grind/claude-bot/internal/retry"
)

const (
	EditTimeout     = 4 * time.Second
	resendDelay     = 2 * time.Second
	FinalizeTimeout = 3*EditTimeout + resendDelay
	queuedStep      = "Queued"
)

type Forge interface {
	CreateIssueComment(ctx context.Context, owner, repo string, index int64, body string) (forgejo.Comment, error)
	EditIssueComment(ctx context.Context, owner, repo string, commentID int64, body string) error
}

type Options struct {
	Forge     Forge
	Owner     string
	Repo      string
	Issue     int64
	Command   string
	Requester string
	Interval  time.Duration
	Logger    *slog.Logger
}

type Tracker struct {
	opts       Options
	commentID  int64
	kick       chan struct{}
	quit       chan struct{}
	stopped    chan struct{}
	abortEdits context.CancelFunc
	timedOut   bool

	mu        sync.Mutex
	steps     []step
	dirty     bool
	urgent    bool
	lastWrite time.Time
	finished  bool
}

func Start(ctx context.Context, opts Options) (*Tracker, error) {
	now := time.Now()
	t := &Tracker{
		opts:      opts,
		kick:      make(chan struct{}, 1),
		quit:      make(chan struct{}),
		stopped:   make(chan struct{}),
		steps:     []step{{title: queuedStep, start: now}},
		lastWrite: now,
	}
	comment, err := opts.Forge.CreateIssueComment(ctx, opts.Owner, opts.Repo, opts.Issue, running(opts.Command, opts.Requester, t.steps))
	if err != nil {
		return nil, err
	}
	t.commentID = comment.ID
	writer, abort := context.WithCancel(context.Background())
	t.abortEdits = abort
	go t.write(writer)
	return t, nil
}

func (t *Tracker) CommentID() int64 {
	return t.commentID
}

func (t *Tracker) Phase(title string) {
	t.advance(title, true)
}

func (t *Tracker) Step(title string) {
	t.advance(title, false)
}

func (t *Tracker) Complete(ctx context.Context, footer string) error {
	return t.finish(ctx, "", footer)
}

func (t *Tracker) Fail(ctx context.Context, reason, footer string) error {
	reason = render.Inline(reason)
	if reason == "" {
		reason = crash.Reason
	}
	return t.finish(ctx, reason, footer)
}

func (t *Tracker) Begin(title string) *Task {
	t.mu.Lock()
	defer t.mu.Unlock()
	task := &Task{tracker: t, index: len(t.steps)}
	if !t.finished {
		t.append(step{title: render.Inline(title), task: true}, true)
	}
	return task
}

func (t *Tracker) advance(title string, urgent bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.finished {
		t.append(step{title: render.Inline(title)}, urgent)
	}
}

func (t *Tracker) append(s step, urgent bool) {
	s.start = time.Now()
	if last := &t.steps[len(t.steps)-1]; !last.task {
		last.end = s.start
	}
	t.steps = append(t.steps, s)
	t.changed(urgent)
}

func (t *Tracker) changed(urgent bool) {
	t.dirty = true
	t.urgent = t.urgent || urgent
	select {
	case t.kick <- struct{}{}:
	default:
	}
}

func (t *Tracker) write(ctx context.Context) {
	defer close(t.stopped)
	throttle := time.NewTimer(t.opts.Interval)
	throttle.Stop()
	for {
		select {
		case <-t.quit:
			return
		case <-t.kick:
		case <-throttle.C:
		}
		body, wait := t.next()
		switch {
		case wait > 0:
			throttle.Reset(wait)
		case body != "":
			t.update(ctx, body)
		}
	}
}

func (t *Tracker) update(writer context.Context, body string) {
	ctx, cancel := context.WithTimeout(writer, EditTimeout)
	defer cancel()
	err := t.edit(ctx, body)
	if err == nil || writer.Err() != nil {
		return
	}
	t.timedOut = t.timedOut || errors.Is(ctx.Err(), context.DeadlineExceeded)
	t.opts.Logger.Warn("progress edit failed", "progress_comment", t.commentID, "err", err)
}

func (t *Tracker) next() (string, time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.finished || !t.dirty {
		return "", 0
	}
	now := time.Now()
	if wait := t.lastWrite.Add(t.opts.Interval).Sub(now); wait > 0 && !t.urgent {
		return "", wait
	}
	t.dirty, t.urgent, t.lastWrite = false, false, now
	return running(t.opts.Command, t.opts.Requester, t.steps), 0
}

func (t *Tracker) finish(ctx context.Context, failure, footer string) error {
	t.mu.Lock()
	if t.finished {
		t.mu.Unlock()
		return nil
	}
	t.finished = true
	now := time.Now()
	for i := range t.steps {
		if s := &t.steps[i]; s.end.IsZero() {
			s.end, s.unfinished = now, true
		}
	}
	body := final(failure, now.Sub(t.steps[0].start), t.steps, footer)
	t.mu.Unlock()
	close(t.quit)
	defer t.abortEdits()
	select {
	case <-t.stopped:
	case <-ctx.Done():
		return fmt.Errorf("finalize progress comment %d: previous edit still in flight: %w", t.commentID, context.Cause(ctx))
	}
	if err := t.edit(ctx, body); err != nil || !t.timedOut {
		return err
	}
	return t.resend(ctx, body)
}

func (t *Tracker) resend(ctx context.Context, body string) error {
	if err := retry.Backoff(ctx, resendDelay, 1); err != nil {
		return fmt.Errorf("finalize progress comment %d: re-send after an aborted edit: %w", t.commentID, err)
	}
	return t.edit(ctx, body)
}

func (t *Tracker) edit(ctx context.Context, body string) error {
	return t.opts.Forge.EditIssueComment(ctx, t.opts.Owner, t.opts.Repo, t.commentID, body)
}
