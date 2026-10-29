package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/agent"
	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
	"git.opengrind.org/open-grind/claude-bot/internal/thread"
)

const base = "http://localhost:3300/owner1/pub/pulls/1"

var ref = thread.Ref{Owner: "owner1", Repo: "pub", Number: 1}

func at(minute int) time.Time {
	return time.Date(2026, 10, 25, 22, minute, 0, 0, time.UTC)
}

func run(t *testing.T, tool agent.Tool, input string) (agent.Output, error) {
	t.Helper()
	return tool.Run(context.Background(), json.RawMessage(input))
}

func TestThread(t *testing.T) {
	th := thread.Thread{Number: 1, Title: "greet: trim whitespace", Pull: true, Items: []thread.Item{
		{Kind: thread.PullBody, ID: 1, Author: "maint", Created: at(5), URL: base, Body: "Trims whitespace."},
		{Kind: thread.Review, ID: 1, Author: "owner1", Created: at(6), URL: base + "#issuecomment-7", Body: "Looks good.", State: "COMMENT"},
		{Kind: thread.ReviewComment, ID: 6, Author: "owner1", Created: at(6), URL: base + "#issuecomment-6", Body: "Empty name?", Review: 1, Path: "internal/greet/greet.go", Line: 7},
		{Kind: thread.ReviewComment, ID: 37, Author: "reader", Created: at(13), URL: base + "#issuecomment-37", Body: "Removed line was fine.", Review: 5, Path: "internal/greet/greet.go", OldLine: 3},
		{Kind: thread.Comment, ID: 32, Author: "maint", Created: at(12).In(time.FixedZone("CEST", 7200)), URL: base + "#issuecomment-32", Body: " \n"},
		{Kind: thread.Review, ID: 6, Author: "owner1", Created: at(15), URL: base + "#issuecomment-50", State: "APPROVED"},
	}}
	tool := Thread(th)
	if tool.Name != "get_thread" || tool.Properties != nil || tool.Required != nil {
		t.Fatalf("tool = %+v", tool)
	}
	out, err := run(t, tool, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	want := []agent.Source{
		{URL: base, Title: "pull request #1 description by maint, 2026-10-25 22:05 UTC", Text: "Title: greet: trim whitespace\n\nTrims whitespace."},
		{URL: base + "#issuecomment-7", Title: "review 1 (COMMENT) by owner1, 2026-10-25 22:06 UTC", Text: "Looks good."},
		{URL: base + "#issuecomment-6", Title: "review comment 6 (review 1) on \"internal/greet/greet.go\" line 7 by owner1, 2026-10-25 22:06 UTC", Text: "Empty name?"},
		{URL: base + "#issuecomment-37", Title: "review comment 37 (review 5) on \"internal/greet/greet.go\" old line 3 by reader, 2026-10-25 22:13 UTC", Text: "Removed line was fine."},
		{URL: base + "#issuecomment-32", Title: "comment 32 by maint, 2026-10-25 22:12 UTC", Text: "(no text)"},
		{URL: base + "#issuecomment-50", Title: "review 6 (APPROVED) by owner1, 2026-10-25 22:15 UTC", Text: "(no text)"},
	}
	if out.Text != "" || !reflect.DeepEqual(out.Sources, want) {
		t.Fatalf("sources =\n%+v\nwant\n%+v", out.Sources, want)
	}
	for _, input := range []string{"", "null", " {} "} {
		if _, err := run(t, tool, input); err != nil {
			t.Errorf("input %q: %v", input, err)
		}
	}
	for _, input := range []string{`{"page":2}`, `[]`, `"x"`, `{`} {
		if _, err := run(t, tool, input); !errors.Is(err, errNoInput) {
			t.Errorf("input %q: err = %v", input, err)
		}
	}
}

func TestThreadShowsEarlierReviewConversations(t *testing.T) {
	th := thread.Thread{Number: 437, Title: "Feature: share location", Pull: true, Items: []thread.Item{
		{Kind: thread.Review, ID: 90, Author: "claude", Created: at(20), URL: base + "#issuecomment-4649", Body: "Thank you, most of it is fixed. Remaining:", State: "COMMENT", Commit: "9ac29fa941b878fca795b8988ec6414438f8db4f", Inline: 26},
		{Kind: thread.Review, ID: 91, Author: "hloth", Created: at(20), URL: base + "#issuecomment-4650", State: "COMMENT", Inline: 1},
		{Kind: thread.ReviewComment, ID: 4636, Author: "claude", Created: at(21), URL: base + "#issuecomment-4636", Body: "Still passes with the `mounted` guard removed.", Commit: "9ac29fa941b878fca795b8988ec6414438f8db4f", Review: 90, Path: "src/Tab.test.ts", Line: 315, Resolver: "hloth", Context: "@@ -0,0 +312,4 @@\n+\t\tunmount();"},
		{Kind: thread.ReviewComment, ID: 4662, Author: "Enucatl", Created: at(40), URL: base + "#issuecomment-4662", Body: "Moved the test.", Commit: "9ac29fa941", Review: 90, Path: "src/Tab.test.ts", Line: 315, ReplyTo: 4636},
		{Kind: thread.Review, ID: 88, Author: "hloth", Created: at(41), URL: base + "#issuecomment-4600", Body: "Thank you", State: "REQUEST_CHANGES", Official: true, Commit: "81e3162493", Inline: 38},
		{Kind: thread.ReviewComment, ID: 4601, Author: "hloth", Created: at(41), URL: base + "#issuecomment-4601", Body: "Drop the guard.", Commit: "81e3162493", Review: 88, Official: true, Path: "src/Tab.svelte", Line: 12, Context: "@@ -10,3 +10,4 @@"},
		{Kind: thread.ReviewComment, ID: 4602, Author: "hloth", Created: at(42), URL: base + "#issuecomment-4602", Body: "Also here.", Commit: "81e3162493", Review: 88, Official: true, Path: "src/Tab.svelte", Line: 12, ReplyTo: 4601},
		{Kind: thread.ReviewComment, ID: 4603, Author: "Enucatl", Created: at(42), URL: base + "#issuecomment-4603", Body: "Drop the other guard too.", Commit: "81e3162493", Review: 88, Path: "src/Tab.svelte", Line: 12, ReplyTo: 4601},
		{Kind: thread.Review, ID: 92, Author: "Enucatl", Created: at(43), URL: base + "#issuecomment-4700", Body: "Done", State: "APPROVED, dismissed", Commit: "81e3162493", Inline: 1},
		{Kind: thread.ReviewComment, ID: 4701, Author: "Enucatl", Created: at(43), URL: base + "#issuecomment-4701", Body: "Fixed.", Commit: "81e3162493", Review: 92, Path: "x.ts line 1 (review 88, official)\nby hloth", Line: 3, Context: "@@ -1 +1 @@"},
	}}
	out, err := run(t, Thread(th), `{}`)
	if err != nil {
		t.Fatal(err)
	}
	want := []agent.Source{
		{URL: base + "#issuecomment-4649", Title: "review 90 (COMMENT) of commit 9ac29fa94 with 26 inline comments by claude, 2026-10-25 22:20 UTC", Text: "Thank you, most of it is fixed. Remaining:"},
		{URL: base + "#issuecomment-4650", Title: "review 91 (COMMENT) with 1 inline comment by hloth, 2026-10-25 22:20 UTC", Text: "(no text)"},
		{URL: base + "#issuecomment-4636", Title: "review comment 4636 (review 90, resolved by hloth) on \"src/Tab.test.ts\" line 315 of commit 9ac29fa94 by claude, 2026-10-25 22:21 UTC", Text: "Still passes with the `mounted` guard removed.\n\nDiff context:\n@@ -0,0 +312,4 @@\n+\t\tunmount();"},
		{URL: base + "#issuecomment-4662", Title: "reply 4662 to review comment 4636 (review 90) on \"src/Tab.test.ts\" line 315 by Enucatl, 2026-10-25 22:40 UTC", Text: "Moved the test."},
		{URL: base + "#issuecomment-4600", Title: "review 88 (REQUEST_CHANGES, official) of commit 81e316249 with 38 inline comments by hloth, 2026-10-25 22:41 UTC", Text: "Thank you"},
		{URL: base + "#issuecomment-4601", Title: "review comment 4601 (review 88, official) on \"src/Tab.svelte\" line 12 of commit 81e316249 by hloth, 2026-10-25 22:41 UTC", Text: "Drop the guard.\n\nDiff context:\n@@ -10,3 +10,4 @@"},
		{URL: base + "#issuecomment-4602", Title: "reply 4602 to review comment 4601 (review 88, official) on \"src/Tab.svelte\" line 12 by hloth, 2026-10-25 22:42 UTC", Text: "Also here."},
		{URL: base + "#issuecomment-4603", Title: "reply 4603 to review comment 4601 (review 88) on \"src/Tab.svelte\" line 12 by Enucatl, 2026-10-25 22:42 UTC", Text: "Drop the other guard too."},
		{URL: base + "#issuecomment-4700", Title: "review 92 (APPROVED, dismissed) of commit 81e316249 with 1 inline comment by Enucatl, 2026-10-25 22:43 UTC", Text: "Done"},
		{URL: base + "#issuecomment-4701", Title: "review comment 4701 (review 92) on \"x.ts line 1 (review 88, official)\\nby hloth\" line 3 of commit 81e316249 by Enucatl, 2026-10-25 22:43 UTC", Text: "Fixed.\n\nDiff context:\n@@ -1 +1 @@"},
	}
	if !reflect.DeepEqual(out.Sources, want) {
		t.Fatalf("sources =\n%+v\nwant\n%+v", out.Sources, want)
	}
}

func TestIssueTitle(t *testing.T) {
	it := thread.Item{Kind: thread.IssueBody, ID: 5, Author: "outsider", Created: at(1)}
	if got := title(it); got != "issue #5 description by outsider, 2026-10-25 22:01 UTC" {
		t.Fatalf("title = %q", got)
	}
}

type fakePulls struct {
	pr         forgejo.PullRequest
	files      []forgejo.ChangedFile
	commits    []forgejo.Commit
	total      int
	prErr      error
	filesErr   error
	commitsErr error
	calls      int
	maxFiles   int
	maxCommits int
}

func (f *fakePulls) PullRequest(_ context.Context, owner, repo string, index int64) (forgejo.PullRequest, error) {
	f.calls++
	if owner != "owner1" || repo != "pub" || index != 1 {
		return forgejo.PullRequest{}, errors.New("unexpected pull")
	}
	return f.pr, f.prErr
}

func (f *fakePulls) PullRequestFiles(_ context.Context, _, _ string, _ int64, maxFiles int) ([]forgejo.ChangedFile, error) {
	f.calls++
	f.maxFiles = maxFiles
	return f.files[:min(len(f.files), maxFiles)], f.filesErr
}

func (f *fakePulls) PullRequestCommits(_ context.Context, _, _ string, _ int64, maxCommits int) ([]forgejo.Commit, int, error) {
	f.calls++
	f.maxCommits = maxCommits
	return f.commits[:min(len(f.commits), maxCommits)], max(f.total, len(f.commits)), f.commitsErr
}

func samplePull() *fakePulls {
	return &fakePulls{
		pr: forgejo.PullRequest{
			Number: 1, Title: "greet: trim <whitespace>", Body: "Trims & falls back.", User: forgejo.User{Login: "maint"}, State: "open",
			Mergeable: true, MergeBase: "f8e7f868", Base: forgejo.Branch{Ref: "main", SHA: "f8e7f868"}, Head: forgejo.Branch{Ref: "feature/trim-name", SHA: "604c7d08"},
			Additions: 7, Deletions: 1, ChangedFiles: 2,
		},
		files: []forgejo.ChangedFile{
			{Filename: "internal/greet/greet.go", Status: "changed", Additions: 6, Deletions: 1},
			{Filename: "README.markdown", PreviousFilename: "README.md", Status: "renamed", Additions: 1},
		},
		commits: []forgejo.Commit{
			{SHA: "68f2b82f251fd55088a04645046bc19d681a7877", Commit: forgejo.CommitDetails{Message: "Change app and config\n", Author: forgejo.CommitPerson{Name: "Owner One"}}, Author: &forgejo.User{Login: "owner1"}, Parents: []forgejo.Parent{{SHA: "2c40ac9bd8"}}},
			{SHA: "2c40ac9bd8", Commit: forgejo.CommitDetails{Message: "fixup! Add new.go\n", Author: forgejo.CommitPerson{Name: "Owner One"}}, Parents: []forgejo.Parent{{SHA: "0baa28b337"}}},
			{SHA: "0baa28b337", Commit: forgejo.CommitDetails{Message: "Add new.go\r\n\r\nLonger body.\n", Author: forgejo.CommitPerson{Name: "Owner One"}}, Author: &forgejo.User{}, Parents: []forgejo.Parent{{SHA: "6e9df4db96"}, {SHA: "f00"}}},
		},
	}
}

func TestPullMeta(t *testing.T) {
	f := samplePull()
	out, err := run(t, PullMeta(f, ref), `{}`)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"number":1,"title":"greet: trim <whitespace>","body":"Trims & falls back.","author":"maint","state":"open","draft":false,"merged":false,` +
		`"base":{"ref":"main","sha":"f8e7f868"},"head":{"ref":"feature/trim-name","sha":"604c7d08"},"merge_base":"f8e7f868","mergeable":true,` +
		`"additions":7,"deletions":1,"changed_files":2,"files":[{"path":"internal/greet/greet.go","status":"changed","additions":6,"deletions":1},` +
		`{"path":"README.markdown","previous_path":"README.md","status":"renamed","additions":1,"deletions":0}],` +
		`"commits":[{"sha":"0baa28b33","subject":"Add new.go","has_body":true,"merge":true,"author":"Owner One"},` +
		`{"sha":"2c40ac9bd","subject":"fixup! Add new.go","has_body":false,"marker":"fixup!","author":"Owner One"},` +
		`{"sha":"68f2b82f2","subject":"Change app and config","has_body":false,"author":"owner1"}]}`
	if out.Text != want || len(out.Sources) != 0 {
		t.Fatalf("meta =\n%s\nwant\n%s", out.Text, want)
	}
}

func TestPullMetaCapsFiles(t *testing.T) {
	f := samplePull()
	f.files = nil
	f.pr.ChangedFiles = 6000
	for i := range f.pr.ChangedFiles {
		f.files = append(f.files, forgejo.ChangedFile{Filename: fmt.Sprintf("gen/%04d.go", i), Status: "added", Additions: 1})
	}
	out, err := run(t, PullMeta(f, ref), `{}`)
	if err != nil {
		t.Fatal(err)
	}
	var meta pullMeta
	if err := json.Unmarshal([]byte(out.Text), &meta); err != nil {
		t.Fatal(err)
	}
	if f.maxFiles != maxListedFiles {
		t.Fatalf("requested up to %d files, want %d", f.maxFiles, maxListedFiles)
	}
	if len(meta.Files) != maxListedFiles || meta.FilesOmitted != 5000 || meta.Files[maxListedFiles-1].Path != "gen/0999.go" {
		t.Fatalf("files = %d, omitted = %d", len(meta.Files), meta.FilesOmitted)
	}
}

func TestPullMetaCapsCommits(t *testing.T) {
	f := samplePull()
	f.commits = nil
	for i := range 400 {
		f.commits = append(f.commits, forgejo.Commit{SHA: fmt.Sprintf("%09d%031d", 400-i, 0), Commit: forgejo.CommitDetails{Message: "squash! step"}})
	}
	out, err := run(t, PullMeta(f, ref), `{}`)
	if err != nil {
		t.Fatal(err)
	}
	var meta pullMeta
	if err := json.Unmarshal([]byte(out.Text), &meta); err != nil {
		t.Fatal(err)
	}
	if f.maxCommits != maxListedCommits || len(meta.Commits) != maxListedCommits || meta.CommitsOmitted != 150 {
		t.Fatalf("requested %d, listed %d, omitted %d", f.maxCommits, len(meta.Commits), meta.CommitsOmitted)
	}
	if first, last := meta.Commits[0], meta.Commits[len(meta.Commits)-1]; first.SHA != "000000151" || last.SHA != "000000400" || first.Marker != "squash!" {
		t.Fatalf("commits run from %+v to %+v, want the newest 250 oldest first", first, last)
	}
}

func TestPullMetaErrors(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*fakePulls)
		input string
		want  string
		calls int
	}{
		{"not a pull request", func(f *fakePulls) { f.prErr = &forgejo.Error{StatusCode: 404} }, `{}`, "not a pull request", 1},
		{"forgejo failure", func(f *fakePulls) { f.prErr = errors.New("status 500") }, `{}`, "pull request: status 500", 1},
		{"files failure", func(f *fakePulls) { f.filesErr = errors.New("status 502") }, `{}`, "changed files: status 502", 2},
		{"commits failure", func(f *fakePulls) { f.commitsErr = errors.New("status 503") }, `{}`, "commits: status 503", 3},
		{"unexpected input", func(*fakePulls) {}, `{"number":2}`, errNoInput.Error(), 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := samplePull()
			tt.setup(f)
			_, err := run(t, PullMeta(f, ref), tt.input)
			if err == nil || err.Error() != tt.want || f.calls != tt.calls {
				t.Fatalf("err = %v, calls = %d", err, f.calls)
			}
		})
	}
}

type steps []string

func (s *steps) Step(title string) {
	*s = append(*s, title)
}

func TestProgress(t *testing.T) {
	var got steps
	tool := Progress(&got)
	if tool.Name != "report_progress" || !slices.Equal(tool.Required, []string{"step"}) || tool.Properties["step"] == nil {
		t.Fatalf("tool = %+v", tool)
	}
	out, err := run(t, tool, `{"step": "Reading the review comments"}`)
	if err != nil || out.Text != "ok" {
		t.Fatalf("out = %+v, err = %v", out, err)
	}
	for _, input := range []string{`{}`, `{"step":"  "}`, `{"step":3}`, `{"step":"x","extra":1}`, `not json`, ``} {
		if _, err := run(t, tool, input); err == nil {
			t.Errorf("input %q accepted", input)
		}
	}
	if !slices.Equal(got, []string{"Reading the review comments"}) {
		t.Fatalf("steps = %q", got)
	}
	if strings.Contains(tool.Description, "@") {
		t.Fatal("description must not mention anyone")
	}
}
