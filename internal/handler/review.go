package handler

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"git.opengrind.org/open-grind/claude-bot/internal/agent"
	"git.opengrind.org/open-grind/claude-bot/internal/crash"
	"git.opengrind.org/open-grind/claude-bot/internal/diff"
	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
	"git.opengrind.org/open-grind/claude-bot/internal/job"
	"git.opengrind.org/open-grind/claude-bot/internal/progress"
	"git.opengrind.org/open-grind/claude-bot/internal/prompt"
	"git.opengrind.org/open-grind/claude-bot/internal/render"
	"git.opengrind.org/open-grind/claude-bot/internal/review"
	"git.opengrind.org/open-grind/claude-bot/internal/thread"
	"git.opengrind.org/open-grind/claude-bot/internal/usage"
	"git.opengrind.org/open-grind/claude-bot/internal/workspace"
)

const (
	pullRequestsOnly  = "`review` only works on pull requests."
	rawReview         = "The review did not come back as the expected JSON; Claude's raw output follows.\n\n"
	maxInlineComments = 60
)

func Review(d Deps) job.Handler {
	return d.review
}

func (d Deps) review(ctx context.Context, j job.Job, p *progress.Tracker, spend *usage.Meter) (job.Result, error) {
	if !j.IsPull {
		return job.Result{Body: pullRequestsOnly}, nil
	}
	s, err := d.inspect(ctx, j, p)
	if err != nil {
		return job.Result{}, err
	}
	if s.changed, err = s.pulls.PullRequestFiles(ctx, s.ref.Owner, s.ref.Repo, s.ref.Number, workspace.MaxChangedFiles); err != nil {
		return job.Result{}, fmt.Errorf("list changed files: %w", err)
	}
	plan := review.NewPlan(s.changed, d.Review.ShardLines, d.Review.MaxShards)
	plan.Omitted = max(int(s.pull.ChangedFiles)-len(s.changed), 0)
	plan.Lenses = d.Review.Lenses
	s.log.Info("review planned", "changed_files", len(plan.Files), "omitted_files", plan.Omitted, "shards", len(plan.Shards), "lenses", len(plan.Lenses))
	lines, stop := d.commentable(ctx, s)
	defer stop()
	s.lines = lines
	if s, err = d.baseBranch(ctx, s); err != nil {
		return job.Result{}, err
	}
	if s, err = d.attach(ctx, j, p, s); err != nil {
		return job.Result{}, err
	}
	if plan.Solo() {
		return d.soloReview(ctx, j, p, spend, s)
	}
	return d.shardedReview(ctx, j, p, spend, s, plan)
}

func (d Deps) commentable(ctx context.Context, s session) (lines func() diff.Lines, stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	read := make(chan diff.Lines, 1)
	go func() {
		var parsed diff.Lines
		crash.Guard(s.log, "pull request diff panicked; every finding goes into the review body", func() { parsed = d.readDiff(ctx, s) })
		read <- parsed
	}()
	lines = sync.OnceValue(func() diff.Lines { return <-read })
	return lines, func() {
		cancel()
		lines()
	}
}

func (d Deps) readDiff(ctx context.Context, s session) diff.Lines {
	body, _, err := d.Forge.PullDiff(ctx, s.ref.Owner, s.ref.Repo, s.ref.Number)
	if err != nil {
		s.log.Warn("pull request diff unavailable; every finding goes into the review body", "err", err)
		return diff.Lines{}
	}
	defer body.Close()
	lines, err := diff.Read(body, workspace.MaxFileSize)
	if err != nil {
		s.log.Warn("pull request diff unreadable; every finding goes into the review body", "err", err)
		return diff.Lines{}
	}
	if lines.Truncated {
		s.log.Warn("pull request diff only partly read; findings past that go into the review body", "files", lines.Files())
	}
	return lines
}

func (d Deps) baseBranch(ctx context.Context, s session) (session, error) {
	branch, err := d.Forge.Branch(ctx, s.ref.Owner, s.ref.Repo, s.pull.Base.Ref)
	switch {
	case err != nil && ctx.Err() != nil:
		return session{}, fmt.Errorf("base branch %q: %w", s.pull.Base.Ref, err)
	case forgejo.IsNotFound(err):
		return s.withoutBaseBranch("no longer exists"), nil
	case err != nil:
		s.log.Warn("base branch unavailable; reviewing without it", "branch", s.pull.Base.Ref, "err", err)
		return s.withoutBaseBranch("could not be read"), nil
	}
	if branch.Commit.ID == s.pull.MergeBase {
		s.baseUnmoved = true
		return s, nil
	}
	s.baseCommit = branch.Commit.ID
	return s, nil
}

func (s session) withoutBaseBranch(reason string) session {
	return s.withoutRebaseCheck(fmt.Sprintf("the base branch %q %s", s.pull.Base.Ref, reason))
}

func (d Deps) soloReview(ctx context.Context, j job.Job, p *progress.Tracker, spend *usage.Meter, s session) (job.Result, error) {
	system, err := prompt.ReviewSystem(s.sandbox())
	if err != nil {
		return job.Result{}, err
	}
	p.Phase("Reviewing")
	result, err := d.converse(ctx, s, p, spend, agent.Request{
		System: system,
		Prompt: prompt.Review(d.promptJob(s.thread, j), s.sandbox()),
	})
	if err != nil {
		return job.Result{}, err
	}
	text, err := answerText(result)
	if err != nil {
		return job.Result{}, err
	}
	report, err := review.Parse(text)
	if err != nil {
		s.log.Warn("review output is not the expected JSON", "err", err)
		return job.Result{Body: withNotes(rawReview+text, s.notes)}, nil
	}
	return s.reviewResult(j, report), nil
}

func (s session) reviewResult(j job.Job, report review.Report) job.Result {
	at := s.commitAt(j)
	draft := render.InlineReview(report, at, s.lines().Anchor, maxInlineComments)
	notes := s.notes
	if draft.Overflow > 0 {
		notes = append(slices.Clone(notes), overflowNote(draft.Overflow))
	}
	attrs := []any{"requests", len(report.Requests), "findings", len(report.Findings), "inline", len(draft.Comments), "unverified", len(report.Unverified)}
	for _, severity := range review.Severities() {
		attrs = append(attrs, string(severity), review.Count(report.Findings, severity))
	}
	s.log.Info("review parsed", attrs...)
	return job.Result{
		Body:   withNotes(render.Review(report, at), s.notes),
		Review: &forgejo.NewReview{CommitID: s.commit, Body: withNotes(draft.Body, notes), Comments: draft.Comments},
	}
}

func overflowNote(n int) string {
	verb := "are"
	if n == 1 {
		verb = "is"
	}
	return fmt.Sprintf("%s %s listed above instead of inline, because the bot posts at most %d inline comments per review", render.Plural(n, "finding"), verb, maxInlineComments)
}

func (s session) commitAt(j job.Job) render.Commit {
	return render.Commit{RepoURL: j.Repo.HTMLURL, SHA: s.commit}
}

func answerText(r agent.Result) (string, error) {
	if text := strings.TrimSpace(plain(r.Passages)); text != "" {
		return text, nil
	}
	return "", errNoAnswer
}

func citedAnswer(r agent.Result, th thread.Thread) (string, error) {
	if body := render.Cited(cited(r.Passages, th)); body != "" {
		return body, nil
	}
	return "", errNoAnswer
}

func plain(passages []agent.Passage) string {
	var b strings.Builder
	for _, p := range passages {
		b.WriteString(p.Text)
	}
	return b.String()
}
