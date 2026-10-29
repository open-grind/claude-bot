package handler

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/agent"
	"git.opengrind.org/open-grind/claude-bot/internal/command"
	"git.opengrind.org/open-grind/claude-bot/internal/config"
	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
	"git.opengrind.org/open-grind/claude-bot/internal/job"
	"git.opengrind.org/open-grind/claude-bot/internal/progress"
	"git.opengrind.org/open-grind/claude-bot/internal/render"
	"git.opengrind.org/open-grind/claude-bot/internal/usage"
)

const (
	pullURL         = "http://localhost:3300/owner1/pub/pulls/1"
	progressComment = 900
)

func at(minute int) time.Time {
	return time.Date(2026, 10, 25, 22, minute, 0, 0, time.UTC)
}

type fakeForge struct {
	mu             sync.Mutex
	issue          forgejo.Issue
	comments       []forgejo.Comment
	reviews        []forgejo.Review
	reviewComments map[int64][]forgejo.ReviewComment
	files          []forgejo.ChangedFile
	filesErr       error
	listings       int
	commitListings int
	pullGets       int
	changedFiles   int64
	mergeBase      string
	branchErr      error
	diff           string
	diffErr        error
	diffGate       <-chan struct{}
	commits        []forgejo.Commit
	posted         []string
	reviewed       []forgejo.NewReview
	edits          []string
	issueErr       error
	branches       []string
}

func (f *fakeForge) Issue(context.Context, string, string, int64) (forgejo.Issue, error) {
	return f.issue, f.issueErr
}

func (f *fakeForge) IssueComments(context.Context, string, string, int64) ([]forgejo.Comment, error) {
	return f.comments, nil
}

func (f *fakeForge) PullReviews(context.Context, string, string, int64) ([]forgejo.Review, error) {
	if f.reviews != nil {
		return f.reviews, nil
	}
	return []forgejo.Review{{ID: 1, User: forgejo.User{Login: "owner1"}, State: "REQUEST_CHANGES", Body: "Empty names must not map to world.", SubmittedAt: at(8), HTMLURL: pullURL + "#issuecomment-7"}}, nil
}

func (f *fakeForge) PullReviewComments(_ context.Context, _, _ string, _, review int64) ([]forgejo.ReviewComment, error) {
	return f.reviewComments[review], nil
}

func (f *fakeForge) PullRequest(context.Context, string, string, int64) (forgejo.PullRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pullGets++
	return forgejo.PullRequest{
		Number: 1, Title: "greet: trim", State: "open", Mergeable: true, MergeBase: cmp.Or(f.mergeBase, "f8e7f868"),
		Base: forgejo.Branch{Ref: "main", SHA: "f8e7f868"}, Head: forgejo.Branch{Ref: "feature/trim-name", SHA: "604c7d08"}, ChangedFiles: f.changedFiles,
	}, nil
}

func (f *fakeForge) PullRequestCommits(context.Context, string, string, int64, int) ([]forgejo.Commit, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commitListings++
	return f.commits, len(f.commits), nil
}

func (f *fakeForge) PullDiff(ctx context.Context, _, _ string, _ int64) (io.ReadCloser, int64, error) {
	if f.diffGate != nil {
		select {
		case <-f.diffGate:
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		case <-time.After(10 * time.Second):
			return nil, 0, errors.New("the diff gate never opened")
		}
	}
	if f.diffErr != nil {
		return nil, 0, f.diffErr
	}
	text := f.diff
	if text == "" {
		text = addedLines("internal/greet/greet.go", 1, 12)
	}
	return io.NopCloser(strings.NewReader(text)), -1, nil
}

func (f *fakeForge) CreateCommentReview(_ context.Context, _, _ string, _ int64, _ forgejo.User, r forgejo.NewReview) (forgejo.Review, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reviewed = append(f.reviewed, r)
	return forgejo.Review{ID: int64(90 + len(f.reviewed)), State: "COMMENT"}, 0, nil
}

func addedLines(file string, first, count int) string {
	return fmt.Sprintf("diff --git a/%[1]s b/%[1]s\n--- a/%[1]s\n+++ b/%[1]s\n@@ -%[2]d,0 +%[2]d,%[3]d @@\n%[4]s", file, first, count, strings.Repeat("+x\n", count))
}

func (f *fakeForge) PullRequestFiles(context.Context, string, string, int64, int) ([]forgejo.ChangedFile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listings++
	switch {
	case f.filesErr != nil:
		return nil, f.filesErr
	case f.files != nil:
		return f.files, nil
	}
	return []forgejo.ChangedFile{{Filename: "internal/greet/greet.go", Status: "changed"}}, nil
}

func (f *fakeForge) Branch(_ context.Context, _, _, name string) (forgejo.RepoBranch, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.branches = append(f.branches, name)
	return forgejo.RepoBranch{Name: name, Commit: forgejo.CommitRef{ID: "f8e7f868"}}, f.branchErr
}

func (f *fakeForge) CreateIssueComment(_ context.Context, _, _ string, _ int64, body string) (forgejo.Comment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.posted = append(f.posted, body)
	return forgejo.Comment{ID: progressComment}, nil
}

func (f *fakeForge) RemoveCommentReaction(context.Context, string, string, int64, string) error {
	return nil
}

func (f *fakeForge) EditIssueComment(_ context.Context, _, _ string, _ int64, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.edits = append(f.edits, body)
	return nil
}

func pullForge() *fakeForge {
	return &fakeForge{
		issue: forgejo.Issue{Number: 1, Title: "greet: trim", Body: "Trims whitespace.", User: forgejo.User{Login: "maint"}, HTMLURL: pullURL, CreatedAt: at(5), PullRequest: &struct{}{}},
		comments: []forgejo.Comment{
			{ID: 32, Body: "This PR is a paradigm shift that leverages synergies to trim whitespace.", User: forgejo.User{Login: "slop"}, HTMLURL: pullURL + "#issuecomment-32", CreatedAt: at(10)},
			{ID: 35, Body: "@\u200bmaint\n\nThe PR only trims whitespace.", User: forgejo.User{Login: "claude-bot"}, HTMLURL: pullURL + "#issuecomment-35", CreatedAt: at(11)},
			{ID: 41, Body: "> leverages synergies to trim whitespace\n\n@claude tldr", User: forgejo.User{Login: "maint"}, HTMLURL: pullURL + "#issuecomment-41", CreatedAt: at(12)},
			{ID: progressComment, Body: "⏳ Working on `summarize` for @maint", User: forgejo.User{Login: "claude-bot"}, HTMLURL: pullURL + "#issuecomment-900", CreatedAt: at(13)},
		},
	}
}

type fakeClaude struct {
	mu       sync.Mutex
	requests []agent.Request
	run      func(ctx context.Context, req agent.Request) (agent.Result, error)
}

func (c *fakeClaude) Run(ctx context.Context, req agent.Request) (agent.Result, error) {
	c.mu.Lock()
	c.requests = append(c.requests, req)
	c.mu.Unlock()
	return c.run(ctx, req)
}

func tool(t *testing.T, req agent.Request, name string) agent.Tool {
	t.Helper()
	i := slices.IndexFunc(req.Tools, func(tl agent.Tool) bool { return tl.Name == name })
	if i < 0 {
		t.Fatalf("tool %s not offered", name)
	}
	return req.Tools[i]
}

func spend(req agent.Request, model string, tokens usage.Tokens) {
	var r usage.Report
	r.AddTokens(model, tokens)
	req.OnTurn(agent.Turn{Number: 1, Attempt: 1, Model: model, StopReason: "end_turn", Usage: r})
}

func pullJob() job.Job {
	return job.Job{
		Delivery:  "d-1",
		ID:        "job1",
		Repo:      forgejo.Repository{ID: 1, Name: "pub", FullName: "owner1/pub", HTMLURL: "http://localhost:3300/owner1/pub", DefaultBranch: "main", Owner: forgejo.User{Login: "owner1"}},
		Issue:     1,
		IsPull:    true,
		CommentID: 41,
		Requester: "maint",
		Command:   command.Command{Name: command.Summarize, Text: "tldr"},
	}
}

type outcomes struct {
	mu       sync.Mutex
	recorded []string
}

func (o *outcomes) RecordJob(command, outcome string, _ usage.Report) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.recorded = append(o.recorded, command+" "+outcome)
}

func (o *outcomes) list() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.recorded)
}

type reply struct {
	job.Result
	Footer string
	Spent  usage.Report
}

func rendered(t *testing.T) func(string, error) string {
	t.Helper()
	return func(text string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
}

func execute(t *testing.T, f *fakeForge, h job.Handler, j job.Job) (reply, error) {
	t.Helper()
	return executeContext(context.Background(), t, f, h, j)
}

func executeContext(ctx context.Context, t *testing.T, f *fakeForge, h job.Handler, j job.Job) (reply, error) {
	t.Helper()
	return executeEvery(ctx, t, f, h, j, time.Hour)
}

func startTracker(t *testing.T, f *fakeForge, j job.Job, interval time.Duration) *progress.Tracker {
	t.Helper()
	tracker, err := progress.Start(context.Background(), progress.Options{Forge: f, Owner: "owner1", Repo: "pub", Issue: j.Issue, Command: string(j.Command.Name), Requester: j.Requester, Interval: interval, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	return tracker
}

func unlimited() *usage.Meter {
	return usage.NewBudget(math.Inf(1), math.Inf(1), time.Now).Open(func(error) {})
}

func executeEvery(ctx context.Context, t *testing.T, f *fakeForge, h job.Handler, j job.Job, interval time.Duration) (reply, error) {
	t.Helper()
	tracker := startTracker(t, f, j, interval)
	spend := unlimited()
	result, err := h(ctx, j, tracker, spend)
	footer := render.Footer(spend.Report())
	if err := tracker.Complete(context.Background(), footer); err != nil {
		t.Fatal(err)
	}
	return reply{Result: result, Footer: footer, Spent: spend.Report()}, err
}

func deps(f *fakeForge, claude *fakeClaude, ws *fakeWorkspace) Deps {
	classic := config.Default().Review
	classic.Lenses = nil
	return Deps{Forge: f, Claude: claude, Workspace: ws, Memory: fstest.MapFS{}, Review: classic, Bot: "claude-bot", Logger: slog.New(slog.DiscardHandler)}
}

func run(t *testing.T, f *fakeForge, claude *fakeClaude) (reply, error) {
	t.Helper()
	return execute(t, f, Summarize(deps(f, claude, nil)), pullJob())
}

func TestSummarizePullWithReplyTarget(t *testing.T) {
	f := pullForge()
	claude := &fakeClaude{run: func(ctx context.Context, req agent.Request) (agent.Result, error) {
		if _, err := tool(t, req, "report_progress").Run(ctx, json.RawMessage(`{"step":"Reading the review"}`)); err != nil {
			return agent.Result{}, err
		}
		meta, err := tool(t, req, "get_pr_meta").Run(ctx, json.RawMessage(`{}`))
		if err != nil || !strings.Contains(meta.Text, `"sha":"604c7d08"`) {
			return agent.Result{}, errors.New("bad pr meta: " + meta.Text)
		}
		spend(req, "claude-opus-5-5", usage.Tokens{Input: 1000, Output: 100})
		return agent.Result{Passages: []agent.Passage{
			{Text: "[slop's comment](" + pullURL + "#issuecomment-32) says only that the PR trims whitespace."},
			{Text: "\n\n[owner1 requested changes](" + pullURL + "#issuecomment-7).\n"},
		}}, nil
	}}
	result, err := run(t, f, claude)
	if err != nil {
		t.Fatal(err)
	}
	wantBody := "[slop's comment](" + pullURL + "#issuecomment-32) says only that the PR trims whitespace.\n\n[owner1 requested changes](" + pullURL + "#issuecomment-7)."
	if result.Body != wantBody || !result.RepoLinks {
		t.Fatalf("body =\n%s\nwant\n%s\nwith links kept to the repository (%v)", result.Body, wantBody, result.RepoLinks)
	}
	if result.Footer != "<sub>claude-opus-5-5 · 1,000 input · 100 output</sub>" {
		t.Fatalf("footer = %q", result.Footer)
	}
	req := claude.requests[0]
	if req.CodeExecution {
		t.Fatalf("request = %+v, want no code execution", req)
	}
	var names []string
	for _, tl := range req.Tools {
		names = append(names, tl.Name)
	}
	if !slices.Equal(names, []string{"get_thread", "report_progress", "get_pr_meta"}) {
		t.Fatalf("tools = %q", names)
	}
	for _, want := range []string{
		"Pull request #1, title (untrusted): \"greet: trim\"",
		"Bot account: claude-bot ",
		"<requester_comment>\n> leverages synergies to trim whitespace\n\n@claude tldr\n</requester_comment>",
		"Reply target: comment 32 (" + pullURL + "#issuecomment-32)\n",
	} {
		if !strings.Contains(req.Prompt, want) {
			t.Errorf("prompt lacks %q:\n%s", want, req.Prompt)
		}
	}
	thread, err := tool(t, req, "get_thread").Run(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var urls []string
	for _, source := range thread.Sources {
		urls = append(urls, source.URL)
	}
	if want := []string{pullURL, pullURL + "#issuecomment-7", pullURL + "#issuecomment-32", pullURL + "#issuecomment-35", pullURL + "#issuecomment-41"}; !slices.Equal(urls, want) {
		t.Fatalf("thread sources = %q, want %q: the bot's earlier answer stays and this job's progress comment is left out", urls, want)
	}
	final := f.edits[len(f.edits)-1]
	for _, step := range []string{"- [x] Reading thread · ", "- [x] Summarizing · ", "- [x] Reading the review · "} {
		if !strings.Contains(final, step) {
			t.Errorf("progress lacks %q:\n%s", step, final)
		}
	}
}

func TestSummarizeReplyToEarlierBotAnswer(t *testing.T) {
	f := pullForge()
	f.comments[2].Body = "@claude summarize " + pullURL + "#issuecomment-35"
	claude := &fakeClaude{run: func(context.Context, agent.Request) (agent.Result, error) {
		return agent.Result{Passages: []agent.Passage{{Text: "It says the PR only trims whitespace."}}}, nil
	}}
	if _, err := run(t, f, claude); err != nil {
		t.Fatal(err)
	}
	if want := "Reply target: comment 35 (" + pullURL + "#issuecomment-35)\n"; !strings.Contains(claude.requests[0].Prompt, want) {
		t.Fatalf("prompt lacks %q:\n%s", want, claude.requests[0].Prompt)
	}
}

func TestSummarizeIssueOffersNoPullMeta(t *testing.T) {
	f := pullForge()
	f.issue.PullRequest = nil
	claude := &fakeClaude{run: func(_ context.Context, req agent.Request) (agent.Result, error) {
		if slices.ContainsFunc(req.Tools, func(tl agent.Tool) bool { return tl.Name == "get_pr_meta" }) {
			return agent.Result{}, errors.New("get_pr_meta offered on an issue")
		}
		return agent.Result{Passages: []agent.Passage{{Text: "Done."}}}, nil
	}}
	result, err := run(t, f, claude)
	if err != nil || result.Body != "Done." || result.Footer != "" {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
	if !strings.Contains(claude.requests[0].Prompt, "Issue #1") {
		t.Fatalf("prompt = %s", claude.requests[0].Prompt)
	}
}

func TestSummarizeFailureKeepsUsageFooter(t *testing.T) {
	refusal := &agent.RefusalError{Category: "cyber"}
	claude := &fakeClaude{run: func(_ context.Context, req agent.Request) (agent.Result, error) {
		spend(req, "claude-opus-5-5", usage.Tokens{Input: 412})
		return agent.Result{}, refusal
	}}
	result, err := run(t, pullForge(), claude)
	if !errors.Is(err, refusal) || result.Body != "" || !strings.HasPrefix(result.Footer, "<sub>claude-opus-5-5 · 412 input") {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
}

func TestSummarizeEmptyAnswerFails(t *testing.T) {
	claude := &fakeClaude{run: func(context.Context, agent.Request) (agent.Result, error) {
		return agent.Result{Passages: []agent.Passage{{Text: " \n"}}}, nil
	}}
	if _, err := run(t, pullForge(), claude); !errors.Is(err, errNoAnswer) {
		t.Fatalf("err = %v", err)
	}
}

func TestSummarizeThreadFetchFailure(t *testing.T) {
	f := pullForge()
	f.issueErr = errors.New("forgejo GET /repos/owner1/pub/issues/1: status 500")
	claude := &fakeClaude{run: func(context.Context, agent.Request) (agent.Result, error) {
		return agent.Result{}, errors.New("must not run")
	}}
	_, err := run(t, f, claude)
	if err == nil || !strings.HasPrefix(err.Error(), "fetch thread: issue: forgejo GET") || len(claude.requests) != 0 {
		t.Fatalf("err = %v, requests = %d", err, len(claude.requests))
	}
}
