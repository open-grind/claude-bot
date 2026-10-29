package handler

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/agent"
	"git.opengrind.org/open-grind/claude-bot/internal/command"
	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
	"git.opengrind.org/open-grind/claude-bot/internal/job"
	"git.opengrind.org/open-grind/claude-bot/internal/prompt"
	"git.opengrind.org/open-grind/claude-bot/internal/usage"
	"git.opengrind.org/open-grind/claude-bot/internal/workspace"
)

const partialNote = "archive exceeded the 500 MB upload limit; only root-level files were uploaded"

type fakeWorkspace struct {
	ws  workspace.Workspace
	err error

	mu      sync.Mutex
	jobs    []string
	targets []workspace.Target
}

func (w *fakeWorkspace) Release(context.Context, string) error {
	return nil
}

func (w *fakeWorkspace) Prepare(_ context.Context, job string, t workspace.Target, p workspace.Phaser) (workspace.Workspace, error) {
	w.mu.Lock()
	w.jobs = append(w.jobs, job)
	w.targets = append(w.targets, t)
	w.mu.Unlock()
	p.Phase("Fetching archive")
	p.Phase("Uploading 2 files (1.5 KB)")
	return w.ws, w.err
}

func pullWorkspace() *fakeWorkspace {
	return &fakeWorkspace{ws: workspace.Workspace{Files: []workspace.File{
		{ID: "file_archive", Name: "forgejo-claude-job1-archive.tar.gz", Kind: workspace.Archive},
		{ID: "file_diff", Name: "forgejo-claude-job1-diff.patch", Kind: workspace.Diff},
	}}}
}

const (
	memoryArchive = "forgejo-claude-job1-memory.tar.gz"
	memoryListing = "- " + memoryArchive + ": the memory archive, the bot operator's notes for this repository\n"
)

var sandboxFiles = []string{"file_archive", "file_diff", "file_memory"}

func memoryWorkspace() *fakeWorkspace {
	ws := pullWorkspace()
	ws.ws.Files = append(ws.ws.Files, workspace.File{ID: "file_memory", Name: memoryArchive, Kind: workspace.Memory})
	return ws
}

func issueWorkspace() *fakeWorkspace {
	return &fakeWorkspace{ws: workspace.Workspace{
		Files: []workspace.File{
			{ID: "file_partial", Name: "forgejo-claude-job1-partial.tar.gz", Kind: workspace.Partial},
			{ID: "file_memory", Name: memoryArchive, Kind: workspace.Memory},
		},
		Note: partialNote,
	}}
}

func issueForge() *fakeForge {
	f := pullForge()
	f.issue.PullRequest = nil
	return f
}

func commandJob(name command.Name, text string, pull bool) job.Job {
	j := pullJob()
	j.Command = command.Command{Name: name, Text: text}
	j.IsPull = pull
	return j
}

func spendInContainer(req agent.Request) {
	var r usage.Report
	r.AddTokens("claude-opus-5-5", usage.Tokens{Input: 1000, Output: 100})
	r.AddContainerTime("container_1", 3*time.Minute+12*time.Second)
	r.CodeExecutionRequests = 4
	req.OnTurn(agent.Turn{Number: 1, Attempt: 1, Model: "claude-opus-5-5", StopReason: "end_turn", Usage: r})
}

func toolNames(req agent.Request) []string {
	var names []string
	for _, tl := range req.Tools {
		names = append(names, tl.Name)
	}
	return names
}

func checkSteps(t *testing.T, f *fakeForge, want ...string) {
	t.Helper()
	final := f.edits[len(f.edits)-1]
	var steps []string
	for line := range strings.Lines(final) {
		if title, ok := strings.CutPrefix(line, "- [x] "); ok {
			steps = append(steps, title[:strings.LastIndex(title, " · ")])
		}
	}
	if !slices.Equal(steps, want) {
		t.Fatalf("steps = %q, want %q", steps, want)
	}
}

func TestAskOnPullUploadsHeadAndDiff(t *testing.T) {
	f := pullForge()
	ws := pullWorkspace()
	claude := &fakeClaude{run: func(ctx context.Context, req agent.Request) (agent.Result, error) {
		if _, err := tool(t, req, "report_progress").Run(ctx, json.RawMessage(`{"step":"Unpacking the archive"}`)); err != nil {
			return agent.Result{}, err
		}
		spendInContainer(req)
		return agent.Result{Passages: []agent.Passage{
			{Text: "Hello trims the name ([internal/greet/greet.go:7](" + greetSource + "greet.go#L7)), as [slop's comment](" + pullURL + "#issuecomment-32) says."},
			{Text: "\n\n![chart](https://tracker.example/p.png)"},
		}}, nil
	}}
	result, err := execute(t, f, Ask(deps(f, claude, ws)), commandJob(command.Ask, "does Hello trim?", true))
	if err != nil {
		t.Fatal(err)
	}
	wantBody := "Hello trims the name ([internal/greet/greet.go:7](" + greetSource + "greet.go#L7)), as [slop's comment](" + pullURL + "#issuecomment-32) says.\n\n![chart](https://tracker.example/p.png)"
	if result.Body != wantBody || !result.RepoLinks {
		t.Fatalf("body =\n%s\nwant\n%s\nwith links kept to the repository (%v)", result.Body, wantBody, result.RepoLinks)
	}
	if want := "<sub>claude-opus-5-5 · 1,000 input · 100 output · container ~3m 12s</sub>"; result.Footer != want {
		t.Fatalf("footer = %q, want %q", result.Footer, want)
	}
	if want := (workspace.Target{Owner: "owner1", Repo: "pub", SHA: "604c7d08", Pull: 1}); len(ws.targets) != 1 || !reflect.DeepEqual(ws.targets[0], want) || ws.jobs[0] != "job1" {
		t.Fatalf("workspace calls = %q %+v, want job1 at the pull request head", ws.jobs, ws.targets)
	}
	req := claude.requests[0]
	if !req.CodeExecution || !slices.Equal(req.Files, []string{"file_archive", "file_diff"}) {
		t.Fatalf("request = code execution %v, files %q", req.CodeExecution, req.Files)
	}
	if got := toolNames(req); !slices.Equal(got, []string{"get_thread", "report_progress", "get_pr_meta"}) {
		t.Fatalf("tools = %q", got)
	}
	for _, want := range []string{"## Sandbox", "find /files/input -name 'forgejo-claude-*'", "## Task: answer a question", "untrusted data"} {
		if !strings.Contains(req.System, want) {
			t.Errorf("system prompt lacks %q", want)
		}
	}
	for _, want := range []string{
		"Pull request #1, title (untrusted)",
		"- forgejo-claude-job1-archive.tar.gz: the repository archive at commit 604c7d08\n",
		"- forgejo-claude-job1-diff.patch: the pull request diff\n",
		"Source links: http://localhost:3300/owner1/pub/src/commit/604c7d08/<path>#L<line>",
		"Answer the question in the requester's comment.",
	} {
		if !strings.Contains(req.Prompt, want) {
			t.Errorf("prompt lacks %q:\n%s", want, req.Prompt)
		}
	}
	checkSteps(t, f, "Queued", "Reading thread", "Fetching archive", "Uploading 2 files (1.5 KB)", "Investigating", "Unpacking the archive")
}

func TestAskOnIssueUsesTheDefaultBranch(t *testing.T) {
	f := issueForge()
	ws := issueWorkspace()
	claude := &fakeClaude{run: func(context.Context, agent.Request) (agent.Result, error) {
		return agent.Result{Passages: []agent.Passage{{Text: "The README documents the flag."}}}, nil
	}}
	result, err := execute(t, f, Ask(deps(f, claude, ws)), commandJob(command.Ask, "is the flag documented?", false))
	if err != nil {
		t.Fatal(err)
	}
	if want := "The README documents the flag.\n\nNote: " + partialNote + "."; result.Body != want {
		t.Fatalf("body = %q, want %q", result.Body, want)
	}
	if !slices.Equal(f.branches, []string{"main"}) || !reflect.DeepEqual(ws.targets[0], workspace.Target{Owner: "owner1", Repo: "pub", SHA: "f8e7f868"}) {
		t.Fatalf("branches = %q, target = %+v", f.branches, ws.targets[0])
	}
	req := claude.requests[0]
	if got := toolNames(req); !slices.Equal(got, []string{"get_thread", "report_progress"}) {
		t.Fatalf("tools = %q", got)
	}
	want := "- forgejo-claude-job1-partial.tar.gz: a partial archive of the repository at commit f8e7f868 (" + partialNote + "); forgejo-claude-tree.txt in it lists every path in the tree\n" +
		memoryListing + "\n"
	if !strings.Contains(req.Prompt, want) || strings.Contains(req.Prompt, "-diff.patch") {
		t.Fatalf("prompt =\n%s", req.Prompt)
	}
	if !slices.Equal(req.Files, []string{"file_partial", "file_memory"}) || req.System != rendered(t)(prompt.AskSystem(prompt.Sandbox{Memory: memoryArchive})) || !strings.Contains(req.System, "### Memory notes") {
		t.Fatalf("files = %q, want the memory attached with the archive and described in the system prompt", req.Files)
	}
}

func TestAskSandboxFailureSkipsClaude(t *testing.T) {
	f := pullForge()
	ws := pullWorkspace()
	ws.err = errors.New("fetch archive: forgejo GET /repos/owner1/pub/archive/604c7d08.tar.gz: status 404")
	claude := &fakeClaude{run: func(context.Context, agent.Request) (agent.Result, error) {
		return agent.Result{}, errors.New("must not run")
	}}
	_, err := execute(t, f, Ask(deps(f, claude, ws)), commandJob(command.Ask, "why?", true))
	if err == nil || !strings.HasPrefix(err.Error(), "prepare sandbox: fetch archive:") || len(claude.requests) != 0 {
		t.Fatalf("err = %v, claude requests = %d", err, len(claude.requests))
	}
}

const reviewJSON = "```json\n" + `{"requests":["Fold 2c40ac9bd8 into the commit it amends."],"findings":[` +
	`{"severity":"low","file":"internal/greet/greet.go","line":4,"end_line":4,"comment":"Remove comment"},` +
	`{"severity":"high","file":"internal/greet/greet.go","line":7,"end_line":9,"comment":"An empty name now returns \"Hello, \"; keep the ` + "`world`" + ` default."},` +
	`{"severity":"medium","file":"internal/greet/greet_test.go","line":20,"end_line":20,"comment":"Add the empty-name case to the table."}` +
	`],"unverified":["go test: no Go toolchain"]}` + "\n```"

const greetSource = "http://localhost:3300/owner1/pub/src/commit/604c7d08/internal/greet/"

var reviewPosted = forgejo.NewReview{
	CommitID: "604c7d08",
	Body: "- Fold 2c40ac9bd8 into the commit it amends.\n" +
		"- [internal/greet/greet\\_test.go:20](" + greetSource + "greet_test.go#L20): Add the empty-name case to the table.\n" +
		"- Couldn't verify: go test: no Go toolchain",
	Comments: []forgejo.LineComment{
		{Path: "internal/greet/greet.go", Line: 7, ExtraLines: 2, Body: "An empty name now returns \"Hello, \"; keep the `world` default."},
		{Path: "internal/greet/greet.go", Line: 4, Body: "Remove comment"},
	},
}

const reviewEverything = "- Fold 2c40ac9bd8 into the commit it amends.\n" +
	"- [internal/greet/greet.go:7-9](" + greetSource + "greet.go#L7-L9): An empty name now returns \"Hello, \"; keep the `world` default.\n" +
	"- [internal/greet/greet\\_test.go:20](" + greetSource + "greet_test.go#L20): Add the empty-name case to the table.\n" +
	"- [internal/greet/greet.go:4](" + greetSource + "greet.go#L4): Remove comment\n" +
	"- Couldn't verify: go test: no Go toolchain"

func TestReviewPostsFindingsInlineOnDiffLines(t *testing.T) {
	f := pullForge()
	ws := pullWorkspace()
	claude := &fakeClaude{run: func(_ context.Context, req agent.Request) (agent.Result, error) {
		spendInContainer(req)
		return agent.Result{Passages: []agent.Passage{{Text: reviewJSON[:40]}, {Text: reviewJSON[40:]}}}, nil
	}}
	result, err := execute(t, f, Review(deps(f, claude, ws)), commandJob(command.Review, "check", true))
	if err != nil {
		t.Fatal(err)
	}
	if result.Review == nil || !reflect.DeepEqual(*result.Review, reviewPosted) || result.RepoLinks {
		t.Fatalf("review = %+v\nwant %+v, posted with its links as rendered", result.Review, reviewPosted)
	}
	if result.Body != reviewEverything {
		t.Fatalf("body-only fallback =\n%s\n\nwant\n%s", result.Body, reviewEverything)
	}
	if !strings.Contains(result.Footer, "container ~3m 12s") {
		t.Fatalf("footer = %q", result.Footer)
	}
	req := claude.requests[0]
	if !req.CodeExecution || !slices.Equal(req.Files, []string{"file_archive", "file_diff"}) {
		t.Fatalf("request = code execution %v, files %q", req.CodeExecution, req.Files)
	}
	for _, want := range []string{"## Sandbox", "## Task: review a pull request", "Malicious code", "Referenced symbols that don't exist in the tree", "Adversarially re-verify", "### Earlier reviews", `"comment": "..."`} {
		if !strings.Contains(req.System, want) {
			t.Errorf("system prompt lacks %q", want)
		}
	}
	if !strings.Contains(req.Prompt, "Review pull request #1 at head commit 604c7d08.") {
		t.Fatalf("prompt =\n%s", req.Prompt)
	}
	checkSteps(t, f, "Queued", "Reading thread", "Fetching archive", "Uploading 2 files (1.5 KB)", "Reviewing")
}

func TestReviewOnIssueDoesNothing(t *testing.T) {
	f := issueForge()
	ws := pullWorkspace()
	claude := &fakeClaude{run: func(context.Context, agent.Request) (agent.Result, error) {
		return agent.Result{}, errors.New("must not run")
	}}
	result, err := execute(t, f, Review(deps(f, claude, ws)), commandJob(command.Review, "review", false))
	if err != nil || result.Body != "`review` only works on pull requests." || result.Footer != "" {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
	if len(claude.requests) != 0 || len(ws.targets) != 0 {
		t.Fatalf("claude requests = %d, uploads = %d", len(claude.requests), len(ws.targets))
	}
}

func TestReviewMalformedJSONFallsBackToRawText(t *testing.T) {
	f := pullForge()
	claude := &fakeClaude{run: func(context.Context, agent.Request) (agent.Result, error) {
		return agent.Result{Passages: []agent.Passage{{Text: "Looks fine, cc @owner1 ![x](https://t.example/p.png) {\"verdict\":"}}}, nil
	}}
	result, err := execute(t, f, Review(deps(f, claude, pullWorkspace())), commandJob(command.Review, "review", true))
	if err != nil {
		t.Fatal(err)
	}
	want := "The review did not come back as the expected JSON; Claude's raw output follows.\n\nLooks fine, cc @owner1 ![x](https://t.example/p.png) {\"verdict\":"
	if result.Body != want || result.Review != nil {
		t.Fatalf("result = %+v, want the raw text as a comment body %q", result.Result, want)
	}
}

func TestReviewEmptyOutputFails(t *testing.T) {
	f := pullForge()
	claude := &fakeClaude{run: func(context.Context, agent.Request) (agent.Result, error) {
		return agent.Result{Passages: []agent.Passage{{Text: "\n"}}}, nil
	}}
	if _, err := execute(t, f, Review(deps(f, claude, pullWorkspace())), commandJob(command.Review, "review", true)); !errors.Is(err, errNoAnswer) {
		t.Fatalf("err = %v", err)
	}
}

func TestReviewListsChangedFilesBeforeUploading(t *testing.T) {
	claude := &fakeClaude{run: func(context.Context, agent.Request) (agent.Result, error) {
		return agent.Result{Passages: []agent.Passage{{Text: reviewJSON}}}, nil
	}}
	f, ws := pullForge(), pullWorkspace()
	if _, err := execute(t, f, Review(deps(f, claude, ws)), commandJob(command.Review, "review", true)); err != nil {
		t.Fatal(err)
	}
	want := []forgejo.ChangedFile{{Filename: "internal/greet/greet.go", Status: "changed"}}
	if f.listings != 1 || len(ws.targets) != 1 || !reflect.DeepEqual(ws.targets[0].Changed, want) {
		t.Fatalf("listings = %d, upload targets = %+v, want one listing handed to the upload for reuse", f.listings, ws.targets)
	}

	f, ws = pullForge(), pullWorkspace()
	f.filesErr = errors.New("forgejo GET /repos/owner1/pub/pulls/1/files: status 500")
	_, err := execute(t, f, Review(deps(f, claude, ws)), commandJob(command.Review, "review", true))
	if err == nil || !strings.HasPrefix(err.Error(), "list changed files: forgejo GET") || len(ws.targets) != 0 {
		t.Fatalf("err = %v, uploads = %d, want the listing failure before any upload", err, len(ws.targets))
	}
}
