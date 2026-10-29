package job

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"

	"git.opengrind.org/open-grind/claude-bot/internal/crash"
	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
	"git.opengrind.org/open-grind/claude-bot/internal/progress"
	"git.opengrind.org/open-grind/claude-bot/internal/queue"
	"git.opengrind.org/open-grind/claude-bot/internal/reach"
	"git.opengrind.org/open-grind/claude-bot/internal/render"
	"git.opengrind.org/open-grind/claude-bot/internal/usage"
)

const (
	progressTimeout = progress.FinalizeTimeout
	inlineTimeout   = 20 * time.Second
	lookupTimeout   = 3 * time.Second
	retryTimeout    = 5 * time.Second
	commentTimeout  = 5 * time.Second
	resultTimeout   = inlineTimeout + 2*lookupTimeout + retryTimeout + commentTimeout
	reactionTimeout = 8 * time.Second
	uploadsTimeout  = 30 * time.Second
	finalizeTimeout = progressTimeout + resultTimeout + uploadsTimeout + reactionTimeout
	restarting      = "bot is restarting"
	abandonReason   = restarting + ", please retry"
	shutdownReason  = "interrupted: " + restarting
)

const (
	outcomeCompleted = "completed"
	outcomeFailed    = "failed"
	outcomeTimeout   = "timeout"
	outcomeShutdown  = "shutdown"
	outcomeBudget    = "budget"
)

var (
	errTimeout = errors.New("timed out")
	urlPattern = regexp.MustCompile(`"?https?://[^\s"]*"?`)
)

type Forge interface {
	CreateIssueComment(ctx context.Context, owner, repo string, index int64, body string) (forgejo.Comment, error)
	CreateCommentReview(ctx context.Context, owner, repo string, index int64, reviewer forgejo.User, r forgejo.NewReview) (posted forgejo.Review, newestBefore int64, err error)
	PullReviews(ctx context.Context, owner, repo string, index int64) ([]forgejo.Review, error)
	RemoveCommentReaction(ctx context.Context, owner, repo string, commentID int64, content string) error
}

type Releaser interface {
	Release(ctx context.Context, job string) error
}

type Recorder interface {
	RecordJob(command, outcome string, u usage.Report)
}

type Options struct {
	Forge    Forge
	Uploads  Releaser
	Handlers Handlers
	Budget   *usage.Budget
	Metrics  Recorder
	Bot      forgejo.User
	Site     string
	Timeout  time.Duration
	Logger   *slog.Logger
}

type Runner struct {
	opts     Options
	job      Job
	progress *progress.Tracker
	log      *slog.Logger
}

type ending struct {
	result  Result
	failure string
	outcome string
}

type delivery struct {
	comment int64
	review  int64
}

func NewRunner(opts Options, j Job, p *progress.Tracker) *Runner {
	return &Runner{
		opts:     opts,
		job:      j,
		progress: p,
		log:      opts.Logger.With(append(j.LogAttrs(), "progress_comment", p.CommentID())...),
	}
}

func (r *Runner) Run(ctx context.Context) {
	started := time.Now()
	r.log.Info("job started")
	ctx, cancel := context.WithTimeoutCause(ctx, r.opts.Timeout, fmt.Errorf("%w after %s", errTimeout, render.Duration(r.opts.Timeout)))
	defer cancel()
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	meter := r.opts.Budget.Open(stop)
	end := r.execute(ctx, meter)
	meter.Close()
	r.finish(ctx, end, meter.Report(), started)
}

func (r *Runner) Abandon() {
	r.finish(context.Background(), ending{failure: abandonReason, outcome: outcomeShutdown}, usage.Report{}, time.Now())
}

func (r *Runner) execute(ctx context.Context, meter *usage.Meter) ending {
	handler, ok := r.opts.Handlers[r.job.Command.Name]
	if !ok {
		return ending{failure: "`" + string(r.job.Command.Name) + "` is not supported", outcome: outcomeFailed}
	}
	result, err := r.invoke(ctx, handler, meter)
	var panicked *crash.Error
	switch {
	case errors.As(err, &panicked):
		r.log.Error("job handler panicked", panicked.Attrs()...)
		return ending{failure: crash.Reason, outcome: outcomeFailed}
	case err != nil:
		r.log.Warn("job handler failed", "err", err)
		outcome := outcomeOf(ctx, outcomeFailed)
		return ending{result: result, failure: failureReason(ctx, outcome, err), outcome: outcome}
	}
	if result.Interrupted {
		return ending{result: result, outcome: outcomeOf(ctx, outcomeCompleted)}
	}
	return ending{result: result, outcome: outcomeCompleted}
}

func (r *Runner) invoke(ctx context.Context, h Handler, meter *usage.Meter) (Result, error) {
	var result Result
	err := crash.Catch(func() error {
		var err error
		result, err = h(ctx, r.job, r.progress, meter)
		return err
	})
	return result, err
}

func outcomeOf(ctx context.Context, uninterrupted string) string {
	var limit *usage.LimitError
	switch cause := context.Cause(ctx); {
	case errors.Is(cause, errTimeout):
		return outcomeTimeout
	case errors.Is(cause, queue.ErrShutdown):
		return outcomeShutdown
	case errors.As(cause, &limit):
		return outcomeBudget
	}
	return uninterrupted
}

func failureReason(ctx context.Context, outcome string, err error) string {
	switch outcome {
	case outcomeTimeout, outcomeBudget:
		return context.Cause(ctx).Error()
	case outcomeShutdown:
		return shutdownReason
	}
	return Describe(err)
}

func Interruption(ctx context.Context) string {
	switch cause := context.Cause(ctx); {
	case cause == nil:
		return ""
	case errors.Is(cause, queue.ErrShutdown):
		return restarting
	default:
		return Describe(cause)
	}
}

func (r *Runner) finish(parent context.Context, end ending, spent usage.Report, started time.Time) {
	posted := r.finalize(context.WithoutCancel(parent), end, render.Footer(spent))
	r.opts.Metrics.RecordJob(string(r.job.Command.Name), end.outcome, spent)
	r.log.Info("job finished",
		"outcome", end.outcome,
		"reason", end.failure,
		"result_comment", posted.comment,
		"review", posted.review,
		"duration", time.Since(started).String(),
		"cost_usd", spent.Cost().USD,
	)
}

func (r *Runner) finalize(ctx context.Context, end ending, footer string) delivery {
	owner, repo := r.job.Repo.Owner.Login, r.job.Repo.Name
	r.bounded(ctx, "progress comment", progressTimeout, func(ctx context.Context) error {
		if end.failure == "" {
			return r.progress.Complete(ctx, footer)
		}
		return r.progress.Fail(ctx, end.failure, footer)
	})
	var posted delivery
	r.bounded(ctx, "result", resultTimeout, func(ctx context.Context) error {
		var err error
		posted, err = r.deliver(ctx, end)
		return err
	})
	r.bounded(ctx, "delete uploads", uploadsTimeout, func(ctx context.Context) error {
		return r.opts.Uploads.Release(ctx, r.job.ID)
	})
	r.bounded(ctx, "remove working reaction", reactionTimeout, func(ctx context.Context) error {
		return r.opts.Forge.RemoveCommentReaction(ctx, owner, repo, r.job.CommentID, WorkingReaction)
	})
	return posted
}

func (r *Runner) deliver(ctx context.Context, end ending) (delivery, error) {
	body := end.result.Body
	switch {
	case end.failure != "":
		body = render.Failure(string(r.job.Command.Name), end.failure)
	case end.result.Review != nil:
		if id, ok := r.postReview(ctx, *end.result.Review, body); ok {
			return delivery{review: id}, nil
		}
	}
	reply, err := r.opts.Forge.CreateIssueComment(ctx, r.job.Repo.Owner.Login, r.job.Repo.Name, r.job.Issue, r.reply(end.result, body))
	return delivery{comment: reply.ID}, err
}

func (r *Runner) reply(result Result, body string) string {
	if !result.RepoLinks {
		return render.Result(r.job.Requester, body)
	}
	repo := render.Repo{Site: r.opts.Site, Owner: r.job.Repo.Owner.Login, Name: r.job.Repo.Name}
	return repo.Result(r.job.Requester, body)
}

func (r *Runner) postReview(ctx context.Context, rv forgejo.NewReview, everything string) (int64, bool) {
	inline := r.addressed(rv)
	bodyOnly := r.addressed(forgejo.NewReview{CommitID: rv.CommitID, Body: everything})
	id, newestBefore, ok := r.createReview(ctx, inlineTimeout, inline)
	if ok {
		return id, true
	}
	if id, ok := r.findPosted(ctx, newestBefore, inline); ok {
		return id, true
	}
	if id, _, ok := r.createReview(ctx, retryTimeout, bodyOnly); ok {
		return id, true
	}
	if id, ok := r.findPosted(ctx, newestBefore, inline, bodyOnly); ok {
		return id, true
	}
	r.log.Warn("posting the result as a comment instead of a review")
	return 0, false
}

func (r *Runner) addressed(rv forgejo.NewReview) forgejo.NewReview {
	var comments []forgejo.LineComment
	for _, c := range rv.Comments {
		c.Body = render.Neutralize(c.Body)
		comments = append(comments, c)
	}
	return forgejo.NewReview{CommitID: rv.CommitID, Body: render.Result(r.job.Requester, rv.Body), Comments: comments}
}

func (r *Runner) createReview(ctx context.Context, timeout time.Duration, review forgejo.NewReview) (id, newestBefore int64, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	posted, newestBefore, err := r.opts.Forge.CreateCommentReview(ctx, r.job.Repo.Owner.Login, r.job.Repo.Name, r.job.Issue, r.opts.Bot, review)
	if err != nil {
		r.log.Warn("posting the review failed", "err", err, "inline_comments", len(review.Comments))
		return 0, newestBefore, false
	}
	r.log.Info("review posted", "review", posted.ID, "inline_comments", len(review.Comments))
	return posted.ID, newestBefore, true
}

func (r *Runner) findPosted(ctx context.Context, newestBefore int64, attempts ...forgejo.NewReview) (int64, bool) {
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	reviews, err := r.opts.Forge.PullReviews(ctx, r.job.Repo.Owner.Login, r.job.Repo.Name, r.job.Issue)
	if err != nil {
		r.log.Warn("listing the reviews failed, so a failed post may have gone through", "err", err)
		return 0, false
	}
	for _, review := range slices.Backward(reviews) {
		if review.ID > newestBefore && review.By(r.opts.Bot) && slices.ContainsFunc(attempts, review.Publishes) {
			r.log.Info("review posted despite the failed request", "review", review.ID)
			return review.ID, true
		}
	}
	return 0, false
}

func (r *Runner) bounded(parent context.Context, step string, timeout time.Duration, fn func(context.Context) error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	log := r.log.With("step", step)
	crash.Guard(log, "finalize panicked", func() {
		if err := fn(ctx); err != nil {
			log.Error("finalize failed", "err", err)
		}
	})
}

func Describe(err error) string {
	var network *reach.Error
	if errors.As(err, &network) {
		return oneLine(contextOf(err, network) + "couldn't reach " + network.Service)
	}
	var apiErr *anthropic.Error
	if errors.As(err, &apiErr) {
		if prefix, ok := strings.CutSuffix(err.Error(), apiErr.Error()); ok {
			return oneLine(prefix + apiReason(apiErr))
		}
	}
	msg, _, _ := strings.Cut(err.Error(), "{")
	return oneLine(msg)
}

func contextOf(err, network error) string {
	suffix := network.Error()
	var request *url.Error
	if errors.As(err, &request) && errors.Is(request, network) {
		suffix = request.Error()
	}
	if prefix, ok := strings.CutSuffix(err.Error(), suffix); ok {
		return prefix
	}
	return ""
}

func apiReason(e *anthropic.Error) string {
	var body anthropic.ErrorResponse
	_ = json.Unmarshal([]byte(e.RawJSON()), &body)
	kind, message := string(e.Type()), body.Error.Message
	if kind == "" && message == "" {
		return strconv.Itoa(e.StatusCode) + " " + http.StatusText(e.StatusCode)
	}
	reason := kind + ": " + message
	if e.StatusCode >= http.StatusBadRequest {
		reason = strconv.Itoa(e.StatusCode) + " " + reason
	}
	return reason
}

func oneLine(msg string) string {
	msg = strings.TrimRight(render.Line(urlPattern.ReplaceAllString(msg, "<url>")), " :")
	if msg == "" {
		return crash.Reason
	}
	return msg
}
