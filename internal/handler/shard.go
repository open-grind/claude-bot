package handler

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"git.opengrind.org/open-grind/claude-bot/internal/agent"
	"git.opengrind.org/open-grind/claude-bot/internal/crash"
	"git.opengrind.org/open-grind/claude-bot/internal/job"
	"git.opengrind.org/open-grind/claude-bot/internal/progress"
	"git.opengrind.org/open-grind/claude-bot/internal/prompt"
	"git.opengrind.org/open-grind/claude-bot/internal/render"
	"git.opengrind.org/open-grind/claude-bot/internal/review"
	"git.opengrind.org/open-grind/claude-bot/internal/usage"
)

var errShardPanicked = errors.New(crash.Reason)

type unitRun struct {
	report      review.Report
	text        string
	err         error
	container   string
	interrupted bool
}

func (r unitRun) reported() bool {
	return r.err == nil
}

func (r unitRun) answered() bool {
	return r.text != ""
}

func (r unitRun) status() prompt.ShardStatus {
	switch {
	case r.reported():
		return prompt.ShardReported
	case r.answered():
		return prompt.ShardUnparsed
	}
	return prompt.ShardFailed
}

type shardedSession struct {
	session
	shard           session
	plan            review.Plan
	units           []review.Unit
	request         prompt.Job
	spend           *usage.Meter
	shardSystem     string
	synthesisSystem string
}

func (d Deps) shardedReview(ctx context.Context, j job.Job, p *progress.Tracker, spend *usage.Meter, s session, plan review.Plan) (job.Result, error) {
	if plan.Omitted > 0 {
		s.notes = append(s.notes, fmt.Sprintf("only the first %d of the %d changed files were split into shards; no shard reviewed the other %d", len(plan.Files), len(plan.Files)+plan.Omitted, plan.Omitted))
	}
	ss := shardedSession{session: s, shard: s.withoutBase(), plan: plan, units: plan.Units(), request: d.promptJob(s.thread, j), spend: spend}
	var err error
	if ss.shardSystem, err = prompt.ShardSystem(ss.shard.sandbox(), plan); err != nil {
		return job.Result{}, err
	}
	if ss.synthesisSystem, err = prompt.SynthesisSystem(s.sandbox(), plan); err != nil {
		return job.Result{}, err
	}
	spend.Add(usage.Report{Shards: len(plan.Shards), Reviewers: len(ss.units)})
	return d.shardedBody(ctx, j, p, ss)
}

func (d Deps) shardedBody(ctx context.Context, j job.Job, p *progress.Tracker, ss shardedSession) (job.Result, error) {
	runs := d.runUnits(ctx, ss, p)
	first := slices.IndexFunc(runs, unitRun.answered)
	switch {
	case first < 0 && ctx.Err() != nil:
		return job.Result{}, ctx.Err()
	case first < 0:
		return job.Result{}, fmt.Errorf("every %s failed; %s: %w", ss.reviewer(), ss.unitName(ss.units[0]), runs[0].err)
	case ctx.Err() != nil:
		return ss.stopped(ctx, j, runs, "never ran"), nil
	}
	task := p.Begin("Synthesizing")
	report, output, err := d.synthesis(ctx, ss, task, runs, runs[first].container)
	switch {
	case err == nil:
		task.Done()
		return ss.reviewResult(j, report), nil
	case ctx.Err() != nil && output == "":
		return ss.stopped(ctx, j, runs, "was interrupted"), nil
	}
	task.Fail()
	ss.log.Warn("synthesis failed; posting the shard findings unverified", "err", err)
	return job.Result{Body: ss.unsynthesized(j, runs, "the synthesis failed ("+job.Describe(err)+")", output)}, nil
}

func (ss shardedSession) stopped(ctx context.Context, j job.Job, runs []unitRun, synthesis string) job.Result {
	reason := job.Interruption(ctx)
	ss.log.Warn("review interrupted; posting the shard findings unverified", "synthesis", synthesis, "reason", reason)
	return job.Result{Body: ss.unsynthesized(j, runs, "the synthesis "+synthesis+" ("+reason+")", ""), Interrupted: true}
}

func (d Deps) runUnits(ctx context.Context, ss shardedSession, p *progress.Tracker) []unitRun {
	runs := make([]unitRun, len(ss.units))
	prefix := prompt.ReviewContext(ss.request, ss.shard.sandbox(), ss.plan)
	slots := make(chan struct{}, max(d.Review.Parallel, 1))
	cached := make(chan struct{})
	started := sync.OnceFunc(func() { close(cached) })
	var wg sync.WaitGroup
	for i, u := range ss.units {
		if err := acquire(ctx, slots); err != nil {
			runs[i] = unitRun{err: err, interrupted: true}
			continue
		}
		task := p.Begin(ss.unitTitle(u))
		wg.Go(func() {
			defer func() { <-slots }()
			defer started()
			runs[i] = d.runUnit(ctx, ss, u, prefix, task, started)
		})
		select {
		case <-cached:
		case <-ctx.Done():
		}
	}
	wg.Wait()
	return runs
}

func acquire(ctx context.Context, slots chan struct{}) error {
	select {
	case slots <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		<-slots
		return err
	}
	return nil
}

func (d Deps) runUnit(ctx context.Context, ss shardedSession, u review.Unit, prefix string, task *progress.Task, started func()) unitRun {
	unit := ss.shard
	unit.log = ss.log.With(ss.unitAttrs(u)...)
	var run unitRun
	err := crash.Catch(func() error {
		run = unitOutcome(d.converse(ctx, unit, task, ss.spend, agent.Request{
			System:  ss.shardSystem,
			Prefix:  prefix,
			Prompt:  prompt.Shard(ss.request, ss.shard.sandbox(), ss.plan, u),
			OnStart: started,
		}))
		return nil
	})
	var panicked *crash.Error
	switch {
	case errors.As(err, &panicked):
		run = unitRun{err: errShardPanicked}
		task.Fail()
		unit.log.Error("shard panicked", panicked.Attrs()...)
	case run.reported():
		task.Done()
		unit.log.Info("shard reported", "findings", len(run.report.Findings), "container", run.container)
	case ctx.Err() != nil && !run.answered():
		run.interrupted = true
		unit.log.Warn("shard interrupted", "err", run.err)
	default:
		task.Fail()
		unit.log.Warn("shard failed", "err", run.err)
	}
	return run
}

func unitOutcome(result agent.Result, err error) unitRun {
	if err != nil {
		return unitRun{err: err}
	}
	text, err := answerText(result)
	if err != nil {
		return unitRun{err: err}
	}
	report, err := review.ParseShard(text)
	return unitRun{report: report, text: text, err: err, container: result.Container}
}

func (d Deps) synthesis(ctx context.Context, ss shardedSession, task *progress.Task, runs []unitRun, container string) (review.Report, string, error) {
	s := ss.session
	s.log = ss.log.With("phase", "synthesis")
	req := agent.Request{
		System:    ss.synthesisSystem,
		Prompt:    prompt.Synthesis(ss.request, ss.sandbox(), ss.plan, ss.reports(runs)),
		Container: container,
	}
	if container == "" {
		s.log.Warn("the chosen shard reported no container; synthesizing in a fresh container")
	}
	result, err := d.converse(ctx, s, task, ss.spend, req)
	if errors.Is(err, agent.ErrContainerGone) {
		s.log.Warn("shard container is gone; synthesizing in a fresh container", "container", container, "err", err)
		req.Container = ""
		result, err = d.converse(ctx, s, task, ss.spend, req)
	}
	if err != nil {
		return review.Report{}, "", err
	}
	text, err := answerText(result)
	if err != nil {
		return review.Report{}, "", err
	}
	report, err := review.Parse(text)
	if err != nil {
		return review.Report{}, text, fmt.Errorf("unparsable output: %w", err)
	}
	return report, "", nil
}

func (ss shardedSession) reports(runs []unitRun) []prompt.ShardReport {
	reports := make([]prompt.ShardReport, len(runs))
	for i, r := range runs {
		u := ss.units[i]
		reports[i] = unitReport(prompt.ShardReport{Shard: u.Shard + 1, Label: ss.plan.Shards[u.Shard].Label, Lens: u.Lens}, r)
	}
	return reports
}

func unitReport(report prompt.ShardReport, r unitRun) prompt.ShardReport {
	report.Status = r.status()
	switch report.Status {
	case prompt.ShardReported:
		report.Requests, report.Findings, report.Unverified = r.report.Requests, r.report.Findings, r.report.Unverified
	case prompt.ShardUnparsed:
		report.Error, report.Output = job.Describe(r.err), r.text
	default:
		report.Error = job.Describe(r.err)
	}
	return report
}

func (ss shardedSession) unsynthesized(j job.Job, runs []unitRun, why, output string) string {
	var reports []review.Report
	var missed, raw []string
	for i, r := range runs {
		name := ss.unitName(ss.units[i])
		switch status := r.status(); {
		case status == prompt.ShardReported:
			reports = append(reports, r.report)
		case status == prompt.ShardUnparsed:
			raw = append(raw, "### Raw output of "+render.Line(name)+"\n\n"+r.text)
		case r.interrupted:
			missed = append(missed, name+" was interrupted before it reported")
		default:
			missed = append(missed, name+" produced no usable report: "+job.Describe(r.err))
		}
	}
	merged := review.Merge(reports)
	merged.Unverified = append(merged.Unverified, missed...)
	outcome := ", so these are the " + ss.reviewer() + "s' findings as reported."
	if merged.Clean() && len(raw)+len(missed) == 0 {
		outcome = "; the " + ss.reviewer() + "s reported no findings."
	}
	sections := []string{"Not re-verified: " + why + outcome}
	if listed := render.Listing(merged, ss.commitAt(j)); listed != "" {
		sections = append(sections, listed)
	}
	sections = append(sections, raw...)
	if output != "" {
		sections = append(sections, "### Raw output of the synthesis\n\n"+output)
	}
	return withNotes(strings.Join(sections, "\n\n"), ss.notes)
}

func (ss shardedSession) reviewer() string {
	if len(ss.plan.Lenses) == 0 {
		return "shard"
	}
	return "reviewer"
}

func (ss shardedSession) unitName(u review.Unit) string {
	return ss.describe(u, "the %s review", "shard %s (%s)")
}

func (ss shardedSession) unitTitle(u review.Unit) string {
	title := ss.describe(u, "%s review", "shard %s: %s")
	return strings.ToUpper(title[:1]) + title[1:]
}

func (ss shardedSession) describe(u review.Unit, lensFormat, shardFormat string) string {
	shard := fmt.Sprintf(shardFormat, ss.shardNumber(u), ss.plan.Shards[u.Shard].Label)
	switch {
	case u.Lens == "":
		return shard
	case len(ss.plan.Shards) == 1:
		return fmt.Sprintf(lensFormat, u.Lens)
	}
	return fmt.Sprintf(lensFormat, u.Lens) + " of " + shard
}

func (ss shardedSession) unitAttrs(u review.Unit) []any {
	attrs := []any{"shard", ss.shardNumber(u)}
	if u.Lens != "" {
		attrs = append(attrs, "lens", string(u.Lens))
	}
	return attrs
}

func (ss shardedSession) shardNumber(u review.Unit) string {
	return fmt.Sprintf("%d/%d", u.Shard+1, len(ss.plan.Shards))
}
