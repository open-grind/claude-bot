package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"git.opengrind.org/open-grind/claude-bot/internal/agent"
	"git.opengrind.org/open-grind/claude-bot/internal/command"
	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
	"git.opengrind.org/open-grind/claude-bot/internal/workspace"
)

func answering(text string) *fakeClaude {
	return &fakeClaude{run: func(context.Context, agent.Request) (agent.Result, error) {
		return agent.Result{Passages: []agent.Passage{{Text: text}}}, nil
	}}
}

func reviewOf(t *testing.T, f *fakeForge, ws *fakeWorkspace, claude *fakeClaude) reply {
	t.Helper()
	result, err := execute(t, f, Review(deps(f, claude, ws)), commandJob(command.Review, "review", true))
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestReviewCapsInlineComments(t *testing.T) {
	var findings []string
	for line := 1; line <= maxInlineComments+3; line++ {
		findings = append(findings, fmt.Sprintf(`{"severity":"low","file":"gen.go","line":%d,"end_line":%d,"comment":"Rename v%d."}`, line, line, line))
	}
	f := pullForge()
	f.diff = addedLines("gen.go", 1, 100)
	result := reviewOf(t, f, pullWorkspace(), answering(`{"findings":[`+strings.Join(findings, ",")+`]}`))
	if got := len(result.Review.Comments); got != maxInlineComments {
		t.Fatalf("inline comments = %d, want %d", got, maxInlineComments)
	}
	for _, line := range []int{61, 62, 63} {
		if !strings.Contains(result.Review.Body, fmt.Sprintf("gen.go#L%d): Rename v%d.", line, line)) {
			t.Fatalf("review body lacks the overflowing finding on line %d:\n%s", line, result.Review.Body)
		}
	}
	if !strings.HasSuffix(result.Review.Body, "\n\nNote: 3 findings are listed above instead of inline, because the bot posts at most 60 inline comments per review.") {
		t.Fatalf("review body =\n%s", result.Review.Body)
	}
	if strings.Count(result.Body, "- [gen.go:") != maxInlineComments+3 || strings.Contains(result.Body, "Note: 3 findings") {
		t.Fatalf("the body-only fallback must list every finding without the overflow note:\n%s", result.Body)
	}
}

func TestReviewBodyHoldsOnlyWhatHasNoLine(t *testing.T) {
	const (
		note      = "the base branch \"main\" no longer exists, so rebase conflicts were not checked"
		block     = `{"severity":"medium","file":"gen.go","line":10,"end_line":80,"comment":"Extract the loop into ` + "`renameAll`" + `."}`
		blockLink = "- [gen.go:10-80](http://localhost:3300/owner1/pub/src/commit/604c7d08/gen.go#L10-L80): Extract the loop into `renameAll`."
	)
	tests := []struct {
		name       string
		report     string
		baseGone   bool
		review     string
		everything string
		comments   []forgejo.LineComment
	}{
		{"nothing to report", `{"requests":[],"findings":[],"unverified":[]}`, false, "No issues found.", "No issues found.", nil},
		{"only checks it could not run", `{"requests":[],"findings":[],"unverified":["go test: no Go toolchain"]}`, false, "No issues found.\n\n- Couldn't verify: go test: no Go toolchain", "No issues found.\n\n- Couldn't verify: go test: no Go toolchain", nil},
		{
			"a finding on a block",
			`{"requests":[],"findings":[` + block + `]}`, false, "", blockLink,
			[]forgejo.LineComment{{Path: "gen.go", Line: 10, ExtraLines: 49, Body: "Extract the loop into `renameAll`."}},
		},
		{
			"a finding on a block and a note",
			`{"findings":[` + block + `]}`, true, "Note: " + note + ".", blockLink + "\n\nNote: " + note + ".",
			[]forgejo.LineComment{{Path: "gen.go", Line: 10, ExtraLines: 49, Body: "Extract the loop into `renameAll`."}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := pullForge()
			f.diff = addedLines("gen.go", 1, 100)
			if tt.baseGone {
				f.mergeBase = "6e9df4db"
				f.branchErr = &forgejo.Error{StatusCode: 404}
			}
			result := reviewOf(t, f, pullWorkspace(), answering(tt.report))
			if result.Review == nil || result.Review.Body != tt.review || !reflect.DeepEqual(result.Review.Comments, tt.comments) {
				t.Fatalf("review = %+v, want body %q and comments %+v", result.Review, tt.review, tt.comments)
			}
			if result.Body != tt.everything {
				t.Fatalf("body-only fallback = %q, want %q", result.Body, tt.everything)
			}
		})
	}
}

func TestOverflowNote(t *testing.T) {
	for n, want := range map[int]string{
		1: "1 finding is listed above instead of inline, because the bot posts at most 60 inline comments per review",
		3: "3 findings are listed above instead of inline, because the bot posts at most 60 inline comments per review",
	} {
		if got := overflowNote(n); got != want {
			t.Errorf("overflowNote(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestReviewWithoutTheDiffListsEveryFindingInItsBody(t *testing.T) {
	f := pullForge()
	f.diffErr = &forgejo.Error{Method: "GET", Path: "/repos/owner1/pub/pulls/1.diff", StatusCode: 502}
	var logs bytes.Buffer
	d := deps(f, answering(reviewJSON), pullWorkspace())
	d.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	result, err := execute(t, f, Review(d), commandJob(command.Review, "review", true))
	if err != nil {
		t.Fatal(err)
	}
	if result.Review == nil || result.Review.Comments != nil || result.Review.Body != reviewEverything || result.Body != reviewEverything {
		t.Fatalf("review = %+v, body =\n%s", result.Review, result.Body)
	}
	if !strings.Contains(logs.String(), `"msg":"pull request diff unavailable; every finding goes into the review body"`) {
		t.Fatalf("logs = %s", logs.String())
	}
}

func TestReviewReadsTheDiffWhileClaudeReviews(t *testing.T) {
	f := pullForge()
	reviewing := make(chan struct{})
	f.diffGate = reviewing
	claude := &fakeClaude{run: func(context.Context, agent.Request) (agent.Result, error) {
		close(reviewing)
		return agent.Result{Passages: []agent.Passage{{Text: reviewJSON}}}, nil
	}}
	result := reviewOf(t, f, pullWorkspace(), claude)
	if result.Review == nil || !reflect.DeepEqual(*result.Review, reviewPosted) {
		t.Fatalf("review = %+v\nwant %+v", result.Review, reviewPosted)
	}
}

func TestReviewUploadsTheBaseBranchWhenItMoved(t *testing.T) {
	f := pullForge()
	f.mergeBase = "6e9df4db"
	ws := pullWorkspace()
	ws.ws.Files = append(ws.ws.Files, workspace.File{ID: "file_base", Name: "forgejo-claude-job1-base.tar.gz", Kind: workspace.Base})
	claude := answering(reviewJSON)
	reviewOf(t, f, ws, claude)
	if ws.targets[0].Base != "f8e7f868" || f.branches[len(f.branches)-1] != "main" {
		t.Fatalf("target = %+v, branches = %q, want the base branch head attached", ws.targets[0], f.branches)
	}
	req := claude.requests[0]
	if !strings.Contains(req.Prompt, "- forgejo-claude-job1-base.tar.gz: the base branch \"main\" at its current head f8e7f868; the pull request's merge base is 6e9df4db\n") {
		t.Fatalf("prompt =\n%s", req.Prompt)
	}
	if !strings.Contains(req.System, "The request lists the base branch archive") || strings.Contains(req.System, "No base branch archive is attached") {
		t.Fatal("system prompt does not explain the base branch archive")
	}
	if len(req.Files) != 3 || req.Files[2] != "file_base" {
		t.Fatalf("files = %q", req.Files)
	}
}

func TestReviewSkipsTheBaseBranchWhenItHasNotMoved(t *testing.T) {
	f := pullForge()
	ws := pullWorkspace()
	claude := answering(reviewJSON)
	reviewOf(t, f, ws, claude)
	if ws.targets[0].Base != "" {
		t.Fatalf("target = %+v, want no base upload when the base branch is the merge base", ws.targets[0])
	}
	req := claude.requests[0]
	if !strings.Contains(req.Prompt, "- no base branch archive: the base branch has not moved since the pull request's merge base, so the diff applies as is\n") {
		t.Fatalf("prompt =\n%s", req.Prompt)
	}
	if !strings.Contains(req.System, "request no rebase, and ignore get_pr_meta's mergeable flag") || strings.Contains(req.System, "add a request to rebase") {
		t.Fatal("system prompt does not rule out a rebase request when the base branch has not moved")
	}
}

func TestReviewNotesASkippedBaseArchive(t *testing.T) {
	const skipped = "the base branch archive (600 MB) exceeds the 500 MB upload limit and was not uploaded, so rebase conflicts were not checked"
	f := pullForge()
	f.mergeBase = "6e9df4db"
	ws := pullWorkspace()
	ws.ws.BaseSkipped = "the base branch archive (600 MB) exceeds the 500 MB upload limit and was not uploaded"
	claude := answering(reviewJSON)
	result := reviewOf(t, f, ws, claude)
	if !strings.Contains(claude.requests[0].Prompt, "- no base branch archive: "+skipped+"\n") {
		t.Fatalf("prompt =\n%s", claude.requests[0].Prompt)
	}
	if note := "\n\nNote: " + skipped + "."; !strings.HasSuffix(result.Review.Body, note) || !strings.HasSuffix(result.Body, note) {
		t.Fatalf("review body =\n%s", result.Review.Body)
	}
}

func TestReviewWithoutTheBaseBranch(t *testing.T) {
	const note = "the base branch \"main\" no longer exists, so rebase conflicts were not checked"
	f := pullForge()
	f.mergeBase = "6e9df4db"
	f.branchErr = &forgejo.Error{StatusCode: 404}
	ws := pullWorkspace()
	claude := answering(reviewJSON)
	result := reviewOf(t, f, ws, claude)
	if ws.targets[0].Base != "" || !strings.Contains(claude.requests[0].Prompt, "- no base branch archive: "+note+"\n") {
		t.Fatalf("target = %+v, prompt =\n%s", ws.targets[0], claude.requests[0].Prompt)
	}
	if suffix := "\n\nNote: " + note + "."; !strings.HasSuffix(result.Review.Body, suffix) || !strings.HasSuffix(result.Body, suffix) {
		t.Fatalf("review body =\n%s", result.Review.Body)
	}
}

func TestReviewNotesAnUnreadableBaseBranch(t *testing.T) {
	const note = "the base branch \"main\" could not be read, so rebase conflicts were not checked"
	f := pullForge()
	f.mergeBase = "6e9df4db"
	f.branchErr = &forgejo.Error{Method: "GET", Path: "/repos/owner1/pub/branches/main", StatusCode: 502}
	ws := pullWorkspace()
	claude := answering(reviewJSON)
	result := reviewOf(t, f, ws, claude)
	if ws.targets[0].Base != "" || !strings.Contains(claude.requests[0].Prompt, "- no base branch archive: "+note+"\n") {
		t.Fatalf("target = %+v, prompt =\n%s", ws.targets[0], claude.requests[0].Prompt)
	}
	if !strings.Contains(claude.requests[0].System, "No base branch archive is attached, and the request says why") {
		t.Fatal("system prompt does not fall back to the mergeable hint")
	}
	if suffix := "\n\nNote: " + note + "."; !strings.HasSuffix(result.Review.Body, suffix) || !strings.HasSuffix(result.Body, suffix) {
		t.Fatalf("review body =\n%s", result.Review.Body)
	}
}

func TestReviewFailsWhenTheJobEndsWhileReadingTheBaseBranch(t *testing.T) {
	f := pullForge()
	f.mergeBase = "6e9df4db"
	f.branchErr = fmt.Errorf("forgejo GET /repos/owner1/pub/branches/main: %w", context.Canceled)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := executeContext(ctx, t, f, Review(deps(f, answering(reviewJSON), pullWorkspace())), commandJob(command.Review, "review", true))
	if !errors.Is(err, context.Canceled) || !strings.HasPrefix(err.Error(), `base branch "main": forgejo GET`) {
		t.Fatalf("err = %v, want the job to stop instead of skipping the base", err)
	}
}

func TestReviewSeesEarlierReviewsAndCommits(t *testing.T) {
	f := pullForge()
	f.reviews = []forgejo.Review{
		{ID: 90, User: forgejo.User{Login: "claude-bot"}, State: "COMMENT", Body: "@\u200bmaint\n\nTypes were checked; mismatches are noted inline.\n\n- Fold 2c40ac9bd8 into the commit it amends.", CommitID: "9ac29fa941b878fca795b8988ec6414438f8db4f", CommentsCount: 2, SubmittedAt: at(20), HTMLURL: pullURL + "#issuecomment-4649"},
		{ID: 88, User: forgejo.User{Login: "owner1"}, State: "REQUEST_CHANGES", Official: true, Body: "Also: misleading commit title", CommitID: "81e3162493", SubmittedAt: at(15), HTMLURL: pullURL + "#issuecomment-4600"},
	}
	f.reviewComments = map[int64][]forgejo.ReviewComment{90: {
		{ID: 4636, Body: "Still passes with the `mounted` guard removed.", User: forgejo.User{Login: "claude-bot"}, Resolver: &forgejo.User{Login: "owner1"}, Path: "internal/greet/greet.go", Position: 7, CommitID: "9ac29fa941", DiffHunk: "@@ -5,3 +5,4 @@\n+\tname = strings.TrimSpace(name)", CreatedAt: at(21), HTMLURL: pullURL + "#issuecomment-4636"},
		{ID: 4662, Body: "Added an ID to the hint and linked it.", User: forgejo.User{Login: "maint"}, Path: "internal/greet/greet.go", Position: 7, CommitID: "9ac29fa941", CreatedAt: at(40), HTMLURL: pullURL + "#issuecomment-4662"},
	}}
	f.commits = []forgejo.Commit{
		{SHA: "68f2b82f251fd55088a04645046bc19d681a7877", Commit: forgejo.CommitDetails{Message: "Change app and config\n"}, Author: &forgejo.User{Login: "maint"}},
		{SHA: "2c40ac9bd8b1", Commit: forgejo.CommitDetails{Message: "fixup! Add new.go\n", Author: forgejo.CommitPerson{Name: "Maint"}}},
	}
	var thread []agent.Source
	var meta string
	claude := &fakeClaude{run: func(ctx context.Context, req agent.Request) (agent.Result, error) {
		out, err := tool(t, req, "get_thread").Run(ctx, json.RawMessage(`{}`))
		if err != nil {
			return agent.Result{}, err
		}
		thread = out.Sources
		if out, err = tool(t, req, "get_pr_meta").Run(ctx, json.RawMessage(`{}`)); err != nil {
			return agent.Result{}, err
		}
		meta = out.Text
		return agent.Result{Passages: []agent.Passage{{Text: `{"requests":["Fold 2c40ac9bd8 into the commit it amends."],"findings":[]}`}}}, nil
	}}
	result := reviewOf(t, f, pullWorkspace(), claude)
	titles := map[string]string{}
	for _, s := range thread {
		titles[s.Title] = s.Text
	}
	for title, text := range map[string]string{
		"review 88 (REQUEST_CHANGES, official) of commit 81e316249 by owner1, 2026-10-25 22:15 UTC":                                                         "Also: misleading commit title",
		"review 90 (COMMENT) of commit 9ac29fa94 with 2 inline comments by claude-bot, 2026-10-25 22:20 UTC":                                                "@\u200bmaint\n\nTypes were checked; mismatches are noted inline.\n\n- Fold 2c40ac9bd8 into the commit it amends.",
		"review comment 4636 (review 90, resolved by owner1) on \"internal/greet/greet.go\" line 7 of commit 9ac29fa94 by claude-bot, 2026-10-25 22:21 UTC": "Still passes with the `mounted` guard removed.\n\nDiff context:\n@@ -5,3 +5,4 @@\n+\tname = strings.TrimSpace(name)",
		"reply 4662 to review comment 4636 (review 90) on \"internal/greet/greet.go\" line 7 by maint, 2026-10-25 22:40 UTC":                                "Added an ID to the hint and linked it.",
	} {
		if got, ok := titles[title]; !ok || got != text {
			t.Errorf("get_thread lacks %q with %q; titles: %q", title, text, slices.Sorted(maps.Keys(titles)))
		}
	}
	wantCommits := `"commits":[{"sha":"2c40ac9bd","subject":"fixup! Add new.go","has_body":false,"marker":"fixup!","author":"Maint"},{"sha":"68f2b82f2","subject":"Change app and config","has_body":false,"author":"maint"}]`
	if !strings.Contains(meta, wantCommits) || !strings.Contains(meta, `"merge_base":"f8e7f868","mergeable":true`) {
		t.Fatalf("get_pr_meta =\n%s\nwant %s", meta, wantCommits)
	}
	if result.Review.Body != "- Fold 2c40ac9bd8 into the commit it amends." || result.Review.Comments != nil {
		t.Fatalf("review = %+v", result.Review)
	}
}

func TestReviewLogsWhichTurnsTheFallbackServed(t *testing.T) {
	f := pullForge()
	claude := &fakeClaude{run: func(ctx context.Context, req agent.Request) (agent.Result, error) {
		req.OnTurn(agent.Turn{Number: 1, Attempt: 1, Model: "claude-opus-5-5", StopReason: "tool_use"})
		req.OnTurn(agent.Turn{Number: 2, Attempt: 1, Model: "claude-opus-4-8", StopReason: "tool_use", Fallback: true, DeclinedModel: "claude-opus-5-5", DeclineCategory: "cyber"})
		req.OnTurn(agent.Turn{Number: 3, Attempt: 1, Model: "claude-opus-4-8", StopReason: "end_turn", Fallback: true})
		return agent.Result{Passages: []agent.Passage{{Text: reviewJSON}}}, nil
	}}
	var logs bytes.Buffer
	d := deps(f, claude, pullWorkspace())
	d.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	if _, err := execute(t, f, Review(d), commandJob(command.Review, "review", true)); err != nil {
		t.Fatal(err)
	}
	want := []map[string]any{
		{"turn": 1.0, "model": "claude-opus-5-5"},
		{"turn": 2.0, "model": "claude-opus-4-8", "fallback": true, "declined_model": "claude-opus-5-5", "decline_category": "cyber"},
		{"turn": 3.0, "model": "claude-opus-4-8", "fallback": true},
	}
	var got []map[string]any
	for line := range strings.Lines(logs.String()) {
		var attrs map[string]any
		if err := json.Unmarshal([]byte(line), &attrs); err != nil {
			t.Fatal(err)
		}
		if attrs["msg"] != "claude turn" {
			continue
		}
		kept := map[string]any{}
		for _, key := range []string{"turn", "model", "fallback", "declined_model", "decline_category"} {
			if v, ok := attrs[key]; ok {
				kept[key] = v
			}
		}
		got = append(got, kept)
	}
	if !slices.EqualFunc(got, want, maps.Equal) {
		t.Fatalf("turn log lines = %v, want %v", got, want)
	}
}
