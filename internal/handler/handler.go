package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"

	"git.opengrind.org/open-grind/claude-bot/internal/agent"
	"git.opengrind.org/open-grind/claude-bot/internal/config"
	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
	"git.opengrind.org/open-grind/claude-bot/internal/job"
	"git.opengrind.org/open-grind/claude-bot/internal/prompt"
	"git.opengrind.org/open-grind/claude-bot/internal/render"
	"git.opengrind.org/open-grind/claude-bot/internal/thread"
	"git.opengrind.org/open-grind/claude-bot/internal/tools"
	"git.opengrind.org/open-grind/claude-bot/internal/usage"
	"git.opengrind.org/open-grind/claude-bot/internal/workspace"
)

var errNoAnswer = errors.New("claude returned no text")

type Forge interface {
	thread.Forge
	tools.PullForge
	Branch(ctx context.Context, owner, repo, name string) (forgejo.RepoBranch, error)
	PullDiff(ctx context.Context, owner, repo string, index int64) (io.ReadCloser, int64, error)
}

type Claude interface {
	Run(ctx context.Context, req agent.Request) (agent.Result, error)
}

type Workspace interface {
	Prepare(ctx context.Context, job string, t workspace.Target, p workspace.Phaser) (workspace.Workspace, error)
}

type Deps struct {
	Forge     Forge
	Claude    Claude
	Workspace Workspace
	Memory    fs.FS
	Review    config.Review
	Bot       string
	Logger    *slog.Logger
}

func (d Deps) converse(ctx context.Context, s session, step tools.Stepper, spend *usage.Meter, req agent.Request) (agent.Result, error) {
	if ids := s.workspace.IDs(); len(ids) > 0 {
		req.Files, req.CodeExecution = ids, true
	}
	req.Tools = s.toolset(step)
	started := req.OnStart
	req.OnTurn = func(t agent.Turn) {
		if started != nil {
			started()
		}
		logTurn(s.log, t)
		spend.Add(t.Usage)
	}
	return d.Claude.Run(ctx, req)
}

func (s session) toolset(step tools.Stepper) []agent.Tool {
	set := []agent.Tool{tools.Thread(s.thread), tools.Progress(step)}
	if s.thread.Pull {
		set = append(set, tools.PullMeta(s.pulls, s.ref))
	}
	for i, t := range set {
		set[i] = describingFailures(s.log, t)
	}
	return set
}

func describingFailures(log *slog.Logger, t agent.Tool) agent.Tool {
	run := t.Run
	t.Run = func(ctx context.Context, input json.RawMessage) (agent.Output, error) {
		out, err := run(ctx, input)
		switch {
		case err != nil && ctx.Err() != nil:
			log.Debug("client tool interrupted", "tool", t.Name, "cause", context.Cause(ctx))
			return out, errors.New(job.Describe(err))
		case err != nil:
			log.Warn("client tool failed", "tool", t.Name, "err", err)
			return out, errors.New(job.Describe(err))
		}
		return out, nil
	}
	return t
}

func (d Deps) promptJob(th thread.Thread, j job.Job) prompt.Job {
	return prompt.Job{
		Repo:      j.Repo.FullName,
		Number:    th.Number,
		Pull:      th.Pull,
		Title:     th.Title,
		Requester: j.Requester,
		Bot:       d.Bot,
		Comment:   triggerText(th, j),
	}
}

func refOf(j job.Job) thread.Ref {
	return thread.Ref{Owner: j.Repo.Owner.Login, Repo: j.Repo.Name, Number: j.Issue}
}

func triggerText(th thread.Thread, j job.Job) string {
	if trigger, ok := th.Comment(j.CommentID); ok {
		return trigger.Body
	}
	return j.Command.Text
}

func cited(passages []agent.Passage, th thread.Thread) []render.Passage {
	known := make(map[string]bool, len(th.Items))
	for _, it := range th.Items {
		known[it.URL] = true
	}
	out := make([]render.Passage, len(passages))
	for i, p := range passages {
		out[i] = render.Passage{Text: p.Text}
		for _, source := range p.Sources {
			if known[source] {
				out[i].Sources = append(out[i].Sources, source)
			}
		}
	}
	return out
}

func logTurn(log *slog.Logger, t agent.Turn) {
	total := t.Usage.Total()
	attrs := []any{
		"turn", t.Number,
		"attempt", t.Attempt,
		"model", t.Model,
		"container", t.Container,
		"stop_reason", t.StopReason,
		"duration", t.Duration.String(),
		"input_tokens", total.Input,
		"output_tokens", total.Output,
		"cache_write_tokens", total.CacheWrite,
		"cache_read_tokens", total.CacheRead,
		"code_execution_requests", t.Usage.CodeExecutionRequests,
	}
	if t.Fallback {
		attrs = append(attrs, "fallback", true)
	}
	if t.DeclinedModel != "" {
		attrs = append(attrs, "declined_model", t.DeclinedModel)
	}
	if t.DeclineCategory != "" {
		attrs = append(attrs, "decline_category", t.DeclineCategory)
	}
	if t.Err != nil {
		log.Warn("claude turn failed", append(attrs, "err", t.Err)...)
		return
	}
	log.Info("claude turn", attrs...)
}
