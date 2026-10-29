package handler

import (
	"context"
	"fmt"

	"git.opengrind.org/open-grind/claude-bot/internal/agent"
	"git.opengrind.org/open-grind/claude-bot/internal/job"
	"git.opengrind.org/open-grind/claude-bot/internal/progress"
	"git.opengrind.org/open-grind/claude-bot/internal/prompt"
	"git.opengrind.org/open-grind/claude-bot/internal/thread"
	"git.opengrind.org/open-grind/claude-bot/internal/usage"
)

func Summarize(d Deps) job.Handler {
	return d.summarize
}

func (d Deps) summarize(ctx context.Context, j job.Job, p *progress.Tracker, spend *usage.Meter) (job.Result, error) {
	s, err := d.readThread(ctx, j, p)
	if err != nil {
		return job.Result{}, err
	}
	target, targeted := thread.ReplyTarget(s.thread, j.CommentID)
	s.log.Info("thread fetched", "items", len(s.thread.Items), "pull", s.thread.Pull, "target", target.ID, "target_kind", string(target.Kind))
	request := d.promptJob(s.thread, j)
	if targeted {
		request.Target = fmt.Sprintf("%s %d (%s)", target.Kind, target.ID, target.URL)
	}
	system, err := prompt.SummarizeSystem()
	if err != nil {
		return job.Result{}, err
	}
	p.Phase("Summarizing")
	result, err := d.converse(ctx, s, p, spend, agent.Request{
		System:    system,
		Prompt:    prompt.Summarize(request),
		Citations: true,
	})
	if err != nil {
		return job.Result{}, err
	}
	body, err := citedAnswer(result, s.thread)
	if err != nil {
		return job.Result{}, err
	}
	return job.Result{Body: body}, nil
}
