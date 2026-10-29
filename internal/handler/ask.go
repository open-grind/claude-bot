package handler

import (
	"context"

	"git.opengrind.org/open-grind/claude-bot/internal/agent"
	"git.opengrind.org/open-grind/claude-bot/internal/job"
	"git.opengrind.org/open-grind/claude-bot/internal/progress"
	"git.opengrind.org/open-grind/claude-bot/internal/prompt"
	"git.opengrind.org/open-grind/claude-bot/internal/usage"
)

func Ask(d Deps) job.Handler {
	return d.ask
}

func (d Deps) ask(ctx context.Context, j job.Job, p *progress.Tracker, spend *usage.Meter) (job.Result, error) {
	s, err := d.openSandbox(ctx, j, p)
	if err != nil {
		return job.Result{}, err
	}
	system, err := prompt.AskSystem(s.sandbox())
	if err != nil {
		return job.Result{}, err
	}
	p.Phase("Investigating")
	result, err := d.converse(ctx, s, p, spend, agent.Request{
		System:    system,
		Prompt:    prompt.Ask(d.promptJob(s.thread, j), s.sandbox()),
		Citations: true,
	})
	if err != nil {
		return job.Result{}, err
	}
	body, err := citedAnswer(result, s.thread)
	if err != nil {
		return job.Result{}, err
	}
	return job.Result{Body: withNotes(body, s.notes)}, nil
}
