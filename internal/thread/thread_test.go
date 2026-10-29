package thread

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
)

const (
	base            = "http://localhost:3300/owner1/pub/pulls/1"
	progressComment = 40
)

func at(minute int) time.Time {
	return time.Date(2026, 10, 25, 22, minute, 0, 0, time.UTC)
}

type fakeForge struct {
	issue          forgejo.Issue
	comments       []forgejo.Comment
	reviews        []forgejo.Review
	reviewComments map[int64][]forgejo.ReviewComment
	fail           string
	calls          []string
}

func (f *fakeForge) call(name string) error {
	f.calls = append(f.calls, name)
	if name == f.fail {
		return errors.New("forgejo GET " + name + ": status 500")
	}
	return nil
}

func (f *fakeForge) Issue(_ context.Context, owner, repo string, index int64) (forgejo.Issue, error) {
	if owner != "owner1" || repo != "pub" || index != f.issue.Number {
		return forgejo.Issue{}, errors.New("unexpected issue")
	}
	return f.issue, f.call("issue")
}

func (f *fakeForge) IssueComments(context.Context, string, string, int64) ([]forgejo.Comment, error) {
	return f.comments, f.call("comments")
}

func (f *fakeForge) PullReviews(context.Context, string, string, int64) ([]forgejo.Review, error) {
	return f.reviews, f.call("reviews")
}

func (f *fakeForge) PullReviewComments(_ context.Context, _, _ string, _, reviewID int64) ([]forgejo.ReviewComment, error) {
	return f.reviewComments[reviewID], f.call("review comments")
}

var maint = forgejo.User{ID: 3, Login: "maint"}

func pullFixture() *fakeForge {
	return &fakeForge{
		issue: forgejo.Issue{Number: 1, Title: "greet: trim whitespace", Body: "Trims whitespace.", User: forgejo.User{Login: "maint"}, HTMLURL: base, CreatedAt: at(5), PullRequest: &struct{}{}},
		comments: []forgejo.Comment{
			{ID: 32, Body: "Conversation comment.", User: forgejo.User{Login: "maint"}, HTMLURL: base + "#issuecomment-32", CreatedAt: at(12)},
			{ID: 35, Body: "@maint\n\nEarlier answer.", User: forgejo.User{Login: "claude-bot"}, HTMLURL: base + "#issuecomment-35", CreatedAt: at(12)},
			{ID: 40, Body: "⏳ Working on `summarize` for @maint", User: forgejo.User{Login: "claude-bot"}, HTMLURL: base + "#issuecomment-40", CreatedAt: at(13)},
			{ID: 41, Body: "@claude summarize", User: forgejo.User{Login: "maint"}, HTMLURL: base + "#issuecomment-41", CreatedAt: at(14)},
		},
		reviews: []forgejo.Review{
			{ID: 1, User: forgejo.User{Login: "owner1"}, State: "COMMENT", Body: "Looks good overall.", CommentsCount: 1, SubmittedAt: at(6), HTMLURL: base + "#issuecomment-7"},
			{ID: 5, User: forgejo.User{Login: "reader"}, State: "COMMENT", CommentsCount: 1, SubmittedAt: at(13), HTMLURL: base + "#issuecomment-38"},
			{ID: 6, User: forgejo.User{Login: "owner1"}, State: "APPROVED", Official: true, Dismissed: true, SubmittedAt: at(15), HTMLURL: base + "#issuecomment-50"},
			{ID: 11, User: maint, State: "REQUEST_CHANGES", Official: true, Body: "Rename it.", CommentsCount: 1, SubmittedAt: at(19), HTMLURL: base + "#issuecomment-70"},
			{ID: 7, User: forgejo.User{Login: "reader"}, State: "PENDING", Body: "draft", CommentsCount: 1, SubmittedAt: at(16)},
			{ID: 8, User: forgejo.User{Login: "reader"}, State: "COMMENT", SubmittedAt: at(17), HTMLURL: base + "#issuecomment-60"},
			{ID: 9, User: forgejo.User{Login: "owner1"}, State: "REQUEST_REVIEW", SubmittedAt: at(18), HTMLURL: base + "#issuecomment-61"},
			{ID: 10, State: "REQUEST_REVIEW", SubmittedAt: at(18), HTMLURL: base + "#issuecomment-62"},
		},
		reviewComments: map[int64][]forgejo.ReviewComment{
			1:  {{ID: 6, Body: "Should an empty name map to world?", User: forgejo.User{Login: "owner1"}, Path: "internal/greet/greet.go", Position: 7, CreatedAt: at(6), HTMLURL: base + "#issuecomment-6"}},
			5:  {{ID: 37, Body: "Removed line was fine.", User: forgejo.User{Login: "reader"}, Path: "internal/greet/greet.go", OriginalPosition: 3, CreatedAt: at(13), HTMLURL: base + "#issuecomment-37"}},
			7:  {{ID: 99, Body: "pending", User: forgejo.User{Login: "reader"}}},
			11: {{ID: 71, Body: "Use `strings.Cut`.", User: maint, Path: "internal/greet/greet.go", Position: 9, CreatedAt: at(19), HTMLURL: base + "#issuecomment-71"}},
		},
	}
}

func TestFetchPull(t *testing.T) {
	f := pullFixture()
	th, err := Fetch(context.Background(), f, Ref{Owner: "owner1", Repo: "pub", Number: 1}, progressComment)
	if err != nil {
		t.Fatal(err)
	}
	want := Thread{Number: 1, Title: "greet: trim whitespace", Pull: true, Items: []Item{
		{Kind: PullBody, ID: 1, Author: "maint", Created: at(5), URL: base, Body: "Trims whitespace."},
		{Kind: Review, ID: 1, Author: "owner1", Created: at(6), URL: base + "#issuecomment-7", Body: "Looks good overall.", State: "COMMENT", Inline: 1},
		{Kind: ReviewComment, ID: 6, Author: "owner1", Created: at(6), URL: base + "#issuecomment-6", Body: "Should an empty name map to world?", Review: 1, Path: "internal/greet/greet.go", Line: 7},
		{Kind: Comment, ID: 32, Author: "maint", Created: at(12), URL: base + "#issuecomment-32", Body: "Conversation comment."},
		{Kind: Comment, ID: 35, Author: "claude-bot", Created: at(12), URL: base + "#issuecomment-35", Body: "@maint\n\nEarlier answer."},
		{Kind: Review, ID: 5, Author: "reader", Created: at(13), URL: base + "#issuecomment-38", State: "COMMENT", Inline: 1},
		{Kind: ReviewComment, ID: 37, Author: "reader", Created: at(13), URL: base + "#issuecomment-37", Body: "Removed line was fine.", Review: 5, Path: "internal/greet/greet.go", OldLine: 3},
		{Kind: Comment, ID: 41, Author: "maint", Created: at(14), URL: base + "#issuecomment-41", Body: "@claude summarize"},
		{Kind: Review, ID: 6, Author: "owner1", Created: at(15), URL: base + "#issuecomment-50", State: "APPROVED, dismissed", Official: true},
		{Kind: Review, ID: 8, Author: "reader", Created: at(17), URL: base + "#issuecomment-60", State: "COMMENT"},
		{Kind: Review, ID: 11, Author: "maint", Created: at(19), URL: base + "#issuecomment-70", Body: "Rename it.", State: "REQUEST_CHANGES", Official: true, Inline: 1},
		{Kind: ReviewComment, ID: 71, Author: "maint", Created: at(19), URL: base + "#issuecomment-71", Body: "Use `strings.Cut`.", Review: 11, Official: true, Path: "internal/greet/greet.go", Line: 9},
	}}
	if !reflect.DeepEqual(th, want) {
		t.Fatalf("thread =\n%+v\nwant\n%+v", th, want)
	}
	if got := strings.Join(f.calls, ","); got != "issue,comments,reviews,review comments,review comments,review comments" {
		t.Fatalf("calls = %s, want review comments only for submitted reviews with comments, and no pending drafts or review requests", got)
	}
}

func TestFetchThreadsEarlierReviewConversations(t *testing.T) {
	const hunk = "@@ -0,0 +312,4 @@\n+\t\tunmount();\n+\t\tawait Promise.resolve();"
	f := pullFixture()
	f.reviews = []forgejo.Review{{ID: 90, User: forgejo.User{Login: "claude"}, State: "COMMENT", Body: "Thank you, most of it is fixed. Remaining:\n- Make the commit message one line, no body.", CommitID: "9ac29fa941b878fca795b8988ec6414438f8db4f", CommentsCount: 4, SubmittedAt: at(20), HTMLURL: base + "#issuecomment-4649"}}
	f.reviewComments = map[int64][]forgejo.ReviewComment{90: {
		{ID: 4662, Body: "Moved the test. It now waits for a macrotask.", User: forgejo.User{Login: "Enucatl"}, Path: "src/Tab.test.ts", Position: 315, CommitID: "9ac29fa941", DiffHunk: hunk, CreatedAt: at(40), HTMLURL: base + "#issuecomment-4662"},
		{ID: 4636, Body: "Still passes with the `mounted` guard removed.", User: forgejo.User{Login: "claude"}, Resolver: &forgejo.User{Login: "hloth"}, Path: "src/Tab.test.ts", Position: 315, CommitID: "9ac29fa941", DiffHunk: "\n" + hunk + "\n", CreatedAt: at(21), HTMLURL: base + "#issuecomment-4636"},
		{ID: 4640, Body: "Remove comment", User: forgejo.User{Login: "claude"}, Path: "src/GeoMap.svelte", Position: 94, CommitID: "9ac29fa941", DiffHunk: "@@ -0,0 +91,4 @@", CreatedAt: at(22), HTMLURL: base + "#issuecomment-4640"},
		{ID: 4641, Body: "Old side.", User: forgejo.User{Login: "claude"}, Path: "src/GeoMap.svelte", OriginalPosition: 94, CommitID: "2b796904", CreatedAt: at(23), HTMLURL: base + "#issuecomment-4641"},
	}}
	th, err := Fetch(context.Background(), f, Ref{Owner: "owner1", Repo: "pub", Number: 1}, progressComment)
	if err != nil {
		t.Fatal(err)
	}
	var got []Item
	for _, it := range th.Items {
		if it.Kind == Review || it.Kind == ReviewComment {
			got = append(got, it)
		}
	}
	want := []Item{
		{Kind: Review, ID: 90, Author: "claude", Created: at(20), URL: base + "#issuecomment-4649", Body: "Thank you, most of it is fixed. Remaining:\n- Make the commit message one line, no body.", State: "COMMENT", Commit: "9ac29fa941b878fca795b8988ec6414438f8db4f", Inline: 4},
		{Kind: ReviewComment, ID: 4636, Author: "claude", Created: at(21), URL: base + "#issuecomment-4636", Body: "Still passes with the `mounted` guard removed.", Commit: "9ac29fa941", Review: 90, Path: "src/Tab.test.ts", Line: 315, Resolver: "hloth", Context: hunk},
		{Kind: ReviewComment, ID: 4640, Author: "claude", Created: at(22), URL: base + "#issuecomment-4640", Body: "Remove comment", Commit: "9ac29fa941", Review: 90, Path: "src/GeoMap.svelte", Line: 94, Context: "@@ -0,0 +91,4 @@"},
		{Kind: ReviewComment, ID: 4641, Author: "claude", Created: at(23), URL: base + "#issuecomment-4641", Body: "Old side.", Commit: "2b796904", Review: 90, Path: "src/GeoMap.svelte", OldLine: 94},
		{Kind: ReviewComment, ID: 4662, Author: "Enucatl", Created: at(40), URL: base + "#issuecomment-4662", Body: "Moved the test. It now waits for a macrotask.", Commit: "9ac29fa941", Review: 90, Path: "src/Tab.test.ts", Line: 315, ReplyTo: 4636},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("review items =\n%+v\nwant\n%+v", got, want)
	}
}

func TestFetchMarksOnlyTheOfficialReviewersOwnInlineCommentsOfficial(t *testing.T) {
	owner, outsider := forgejo.User{ID: 2, Login: "owner1"}, forgejo.User{ID: 9, Login: "outsider"}
	f := pullFixture()
	f.reviews = []forgejo.Review{
		{ID: 88, User: maint, State: "REQUEST_CHANGES", Official: true, CommentsCount: 3, SubmittedAt: at(20), HTMLURL: base + "#issuecomment-4600"},
		{ID: 89, User: owner, State: "REQUEST_CHANGES", Official: true, Dismissed: true, CommentsCount: 1, SubmittedAt: at(21), HTMLURL: base + "#issuecomment-4610"},
		{ID: 90, User: maint, State: "COMMENT", CommentsCount: 1, SubmittedAt: at(22), HTMLURL: base + "#issuecomment-4620"},
	}
	f.reviewComments = map[int64][]forgejo.ReviewComment{
		88: {
			{ID: 4601, Body: "Rename it.", User: maint, Path: "a.go", Position: 3, CreatedAt: at(20)},
			{ID: 4602, Body: "Also drop the guard.", User: outsider, Path: "a.go", Position: 3, CreatedAt: at(23)},
			{ID: 4603, Body: "And the other one.", User: maint, Path: "a.go", Position: 3, CreatedAt: at(24)},
		},
		89: {{ID: 4611, Body: "Split it.", User: owner, Path: "b.go", Position: 4, CreatedAt: at(21)}},
		90: {{ID: 4621, Body: "Nit.", User: maint, Path: "c.go", Position: 5, CreatedAt: at(22)}},
	}
	th, err := Fetch(context.Background(), f, Ref{Owner: "owner1", Repo: "pub", Number: 1}, progressComment)
	if err != nil {
		t.Fatal(err)
	}
	official := map[int64]bool{}
	for _, it := range th.Items {
		if it.Kind == Review || it.Kind == ReviewComment {
			official[it.ID] = it.Official
		}
	}
	want := map[int64]bool{88: true, 89: true, 90: false, 4601: true, 4602: false, 4603: true, 4611: false, 4621: false}
	if !reflect.DeepEqual(official, want) {
		t.Fatalf("official = %v, want %v: only the official reviewer's own inline comments of a review that is not dismissed", official, want)
	}
}

func TestFetchKeepsTheLatestVerdictOfficialWhileItsReviewerIsAskedAgain(t *testing.T) {
	owner, reader := forgejo.User{ID: 2, Login: "owner1"}, forgejo.User{ID: 4, Login: "reader"}
	f := pullFixture()
	f.reviews = []forgejo.Review{
		{ID: 79, User: maint, State: "REQUEST_CHANGES", CommentsCount: 1, SubmittedAt: at(20)},
		{ID: 87, User: maint, State: "REQUEST_CHANGES", CommentsCount: 1, SubmittedAt: at(21)},
		{ID: 88, User: maint, State: "COMMENT", SubmittedAt: at(22)},
		{ID: 90, User: owner, State: "APPROVED", SubmittedAt: at(23)},
		{ID: 91, User: reader, State: "COMMENT", SubmittedAt: at(24)},
		{ID: 95, User: maint, State: "REQUEST_REVIEW", Official: true, SubmittedAt: at(30)},
		{ID: 96, User: owner, State: "REQUEST_REVIEW", SubmittedAt: at(30)},
		{ID: 97, User: reader, State: "REQUEST_REVIEW", Official: true, SubmittedAt: at(30)},
		{ID: 98, State: "REQUEST_REVIEW", Official: true, SubmittedAt: at(30)},
	}
	f.reviewComments = map[int64][]forgejo.ReviewComment{
		79: {{ID: 7901, Body: "Rename it.", User: maint, Path: "a.go", Position: 3, CreatedAt: at(20)}},
		87: {{ID: 8701, Body: "Drop the guard.", User: maint, Path: "a.go", Position: 5, CreatedAt: at(21)}},
	}
	th, err := Fetch(context.Background(), f, Ref{Owner: "owner1", Repo: "pub", Number: 1}, progressComment)
	if err != nil {
		t.Fatal(err)
	}
	official := map[int64]bool{}
	for _, it := range th.Items {
		if it.Kind == Review || it.Kind == ReviewComment {
			official[it.ID] = it.Official
		}
	}
	want := map[int64]bool{79: false, 87: true, 88: false, 90: false, 91: false, 7901: false, 8701: true}
	if !reflect.DeepEqual(official, want) {
		t.Fatalf("official = %v, want %v: an official review request keeps its reviewer's latest approval or change request official", official, want)
	}
}

func TestFetchTruncatesHugeDiffContext(t *testing.T) {
	f := pullFixture()
	f.reviewComments[1][0].DiffHunk = strings.Repeat("+x\n", maxContextRunes)
	th, err := Fetch(context.Background(), f, Ref{Owner: "owner1", Repo: "pub", Number: 1}, progressComment)
	if err != nil {
		t.Fatal(err)
	}
	it, _ := th.Comment(6)
	if !strings.HasSuffix(it.Context, "\n\n[truncated by forgejo-claude]") || len([]rune(it.Context)) != maxContextRunes+len("\n\n[truncated by forgejo-claude]") {
		t.Fatalf("context has %d runes", len([]rune(it.Context)))
	}
}

func TestFetchIssueSkipsReviews(t *testing.T) {
	f := &fakeForge{
		issue:    forgejo.Issue{Number: 5, Title: "bug", User: forgejo.User{Login: "outsider"}, HTMLURL: "http://localhost:3300/owner1/pub/issues/5", CreatedAt: at(1)},
		comments: []forgejo.Comment{{ID: 199, Body: "@claude summarize", User: forgejo.User{Login: "outsider"}, CreatedAt: at(2)}},
	}
	th, err := Fetch(context.Background(), f, Ref{Owner: "owner1", Repo: "pub", Number: 5}, progressComment)
	if err != nil {
		t.Fatal(err)
	}
	if th.Pull || len(th.Items) != 2 || th.Items[0].Kind != IssueBody || th.Items[1].ID != 199 {
		t.Fatalf("thread = %+v", th)
	}
	if !slices.Equal(f.calls, []string{"issue", "comments"}) {
		t.Fatalf("calls = %q", f.calls)
	}
}

func TestFetchErrors(t *testing.T) {
	for _, step := range []string{"issue", "comments", "reviews", "review comments"} {
		t.Run(step, func(t *testing.T) {
			f := pullFixture()
			f.fail = step
			if _, err := Fetch(context.Background(), f, Ref{Owner: "owner1", Repo: "pub", Number: 1}, progressComment); err == nil || !strings.Contains(err.Error(), "status 500") {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestFetchTruncatesHugeBodies(t *testing.T) {
	f := pullFixture()
	f.comments = []forgejo.Comment{{ID: 32, Body: strings.Repeat("é", maxBodyRunes+10), User: forgejo.User{Login: "spammer"}, CreatedAt: at(12)}}
	th, err := Fetch(context.Background(), f, Ref{Owner: "owner1", Repo: "pub", Number: 1}, progressComment)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(th.Items, func(it Item) bool { return it.ID == 32 })
	if body := th.Items[i].Body; !strings.HasSuffix(body, "[truncated by forgejo-claude]") || strings.Count(body, "é") != maxBodyRunes {
		t.Fatalf("body has %d runes", len([]rune(body)))
	}
}

func TestReplyTarget(t *testing.T) {
	items := []Item{
		{Kind: PullBody, ID: 1, Author: "maint", URL: base, Body: "Trims whitespace and falls back to `world`."},
		{Kind: Review, ID: 1, Author: "owner1", URL: base + "#issuecomment-7", Body: "Looks good overall, ship it."},
		{Kind: ReviewComment, ID: 6, Author: "owner1", URL: base + "#issuecomment-6", Body: "Should an empty name\nreally map to world?"},
		{Kind: Comment, ID: 32, Author: "slop", URL: base + "#issuecomment-32", Body: "As an AI language model, I believe this change is transformative and robust."},
		{Kind: Comment, ID: 33, Author: "echo", URL: base + "#issuecomment-33", Body: "> As an AI language model, I believe this change\n\nIndeed."},
		{Kind: Comment, ID: 34, Author: "zh", URL: base + "#issuecomment-34", Body: "这是一个测试。我们需要更多时间审查这个变更。"},
		{Kind: Comment, ID: 35, Author: "ru", URL: base + "#issuecomment-35", Body: "Слишком сложное решение для простой задачи."},
	}
	tests := []struct {
		name    string
		trigger string
		want    int64
		found   bool
	}{
		{"link to a comment", "@claude summarize " + base + "#issuecomment-32", 32, true},
		{"bare anchor", "@claude tldr #issuecomment-6 please", 6, true},
		{"link to a review uses its summary comment anchor", "@claude summarize #issuecomment-7", 1, true},
		{"first resolvable link wins", "#issuecomment-999 then #issuecomment-6 and #issuecomment-32", 6, true},
		{"link to the trigger itself is ignored", "@claude summarize #issuecomment-100", 0, false},
		{"zero anchor never matches an item without one", "@claude summarize #issuecomment-0", 0, false},
		{"overflowing anchor never matches an item without one", "@claude summarize #issuecomment-99999999999999999999", 0, false},
		{"zero anchor skipped for a later link", "#issuecomment-0 then #issuecomment-6", 6, true},
		{"quote matches with normalized whitespace", ">   As an AI language model,\n> I believe   this change is transformative\n\n@claude tldr", 32, true},
		{"quote across lines of a review comment", "> Should an empty name really map\n> to world?\n@claude summarize", 6, true},
		{"earliest item containing the quote wins", "> As an AI language model, I believe this change\n@claude summarize", 32, true},
		{"nested quote markers", "> > Looks good overall, ship it.\n@claude summarize", 1, true},
		{"short quote ignored", "> ship it.\n@claude summarize", 0, false},
		{"short quote counted in characters, not bytes", "> 这是一个测试。\n@claude summarize", 0, false},
		{"long non-ASCII quote matches", "> Слишком сложное   решение для простой\n@claude tldr", 35, true},
		{"unknown quote", "> This sentence appears nowhere in the thread.\n@claude summarize", 0, false},
		{"indented code is not a quote", "    > Looks good overall, ship it.\n@claude summarize", 0, false},
		{"quote marker inside fenced code is not a quote", "```\n> Looks good overall, ship it.\n```\n@claude summarize", 0, false},
		{"unresolvable link falls back to quote", "#issuecomment-999\n> Looks good overall, ship it.\n@claude summarize", 1, true},
		{"no hints", "@claude summarize", 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			th := Thread{Items: append(slices.Clone(items), Item{Kind: Comment, ID: 100, URL: base + "#issuecomment-100", Body: tt.trigger})}
			got, found := ReplyTarget(th, 100)
			if found != tt.found || got.ID != tt.want {
				t.Fatalf("ReplyTarget = %+v, %v; want id %d, %v", got, found, tt.want, tt.found)
			}
		})
	}
}

func TestReplyTargetFromInlineReply(t *testing.T) {
	const greet = "internal/greet/greet.go"
	type reviewed struct {
		review  int64
		comment forgejo.ReviewComment
	}
	inline := func(id, review int64, path string, line, oldLine int64, minute int, body string) reviewed {
		return reviewed{review, forgejo.ReviewComment{ID: id, Body: body, User: forgejo.User{Login: "reader"}, Path: path, Position: line, OriginalPosition: oldLine, CreatedAt: at(minute), HTMLURL: base + "#issuecomment-" + strconv.FormatInt(id, 10)}}
	}
	finding := "This drops the fallback for empty names, so callers that pass \"\" now get \"Hello, !\"."
	tests := []struct {
		name     string
		comments []reviewed
		want     int64
		found    bool
	}{
		{"reply in the conversation of a review comment", []reviewed{inline(37, 5, greet, 7, 0, 13, finding), inline(105, 5, greet, 7, 0, 15, "@claude summarize")}, 37, true},
		{"the latest earlier comment of the conversation", []reviewed{inline(37, 5, greet, 7, 0, 13, finding), inline(38, 5, greet, 7, 0, 14, "Agreed."), inline(105, 5, greet, 7, 0, 15, "@claude summarize")}, 38, true},
		{"the reply's own review first", []reviewed{inline(37, 5, greet, 7, 0, 13, finding), inline(60, 9, greet, 7, 0, 14, "Same line, other review."), inline(105, 5, greet, 7, 0, 15, "@claude summarize")}, 37, true},
		{"another review on the same line otherwise", []reviewed{inline(37, 5, greet, 7, 0, 13, finding), inline(105, 9, greet, 7, 0, 15, "@claude summarize")}, 37, true},
		{"a removed line", []reviewed{inline(37, 5, greet, 0, 3, 13, finding), inline(105, 5, greet, 0, 3, 15, "@claude summarize")}, 37, true},
		{"another removed line", []reviewed{inline(37, 5, greet, 0, 4, 13, finding), inline(105, 5, greet, 0, 3, 15, "@claude summarize")}, 0, false},
		{"the same number on the other side of the diff", []reviewed{inline(37, 5, greet, 0, 7, 13, finding), inline(105, 5, greet, 7, 0, 15, "@claude summarize")}, 0, false},
		{"another line", []reviewed{inline(37, 5, greet, 8, 0, 13, finding), inline(105, 5, greet, 7, 0, 15, "@claude summarize")}, 0, false},
		{"another file", []reviewed{inline(37, 5, "internal/greet/greet_test.go", 7, 0, 13, finding), inline(105, 5, greet, 7, 0, 15, "@claude summarize")}, 0, false},
		{"never a later comment", []reviewed{inline(105, 5, greet, 7, 0, 13, "@claude summarize"), inline(37, 5, greet, 7, 0, 15, finding)}, 0, false},
		{"a quote wins over the conversation", []reviewed{inline(37, 5, greet, 7, 0, 13, finding), inline(105, 5, greet, 7, 0, 15, "> A long enough comment to be quoted\n@claude summarize")}, 32, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reviews := map[int64][]forgejo.ReviewComment{}
			for _, c := range tt.comments {
				reviews[c.review] = append(reviews[c.review], c.comment)
			}
			f := &fakeForge{
				issue:          forgejo.Issue{Number: 1, Title: "greet", Body: "PR body", HTMLURL: base, CreatedAt: at(5), PullRequest: &struct{}{}},
				comments:       []forgejo.Comment{{ID: 32, Body: "A long enough comment to be quoted later.", User: forgejo.User{Login: "maint"}, HTMLURL: base + "#issuecomment-32", CreatedAt: at(12)}},
				reviewComments: reviews,
			}
			for id := range reviews {
				f.reviews = append(f.reviews, forgejo.Review{ID: id, State: "COMMENT", CommentsCount: int64(len(reviews[id])), SubmittedAt: at(13), HTMLURL: base + "#issuecomment-" + strconv.FormatInt(id+30, 10)})
			}
			slices.SortFunc(f.reviews, func(a, b forgejo.Review) int { return int(a.ID - b.ID) })
			th, err := Fetch(context.Background(), f, Ref{Owner: "owner1", Repo: "pub", Number: 1}, progressComment)
			if err != nil {
				t.Fatal(err)
			}
			got, found := ReplyTarget(th, 105)
			if found != tt.found || got.ID != tt.want {
				t.Fatalf("ReplyTarget = %+v, %v; want id %d, %v", got, found, tt.want, tt.found)
			}
		})
	}
}

func TestReplyTargetOfAConversationCommentIgnoresInlineComments(t *testing.T) {
	th := Thread{Items: []Item{
		{Kind: PullBody, ID: 1, URL: base, Body: "PR body"},
		{Kind: ReviewComment, ID: 37, Review: 5, Path: "internal/greet/greet.go", URL: base + "#issuecomment-37", Body: "Inline."},
		{Kind: Comment, ID: 100, URL: base + "#issuecomment-100", Body: "@claude summarize"},
	}}
	if got, found := ReplyTarget(th, 100); found {
		t.Fatalf("ReplyTarget = %+v, want the whole thread for a conversation comment without a link or quote", got)
	}
}

func TestReplyTargetWithoutTrigger(t *testing.T) {
	th := Thread{Items: []Item{{Kind: PullBody, ID: 41, URL: base}, {Kind: Review, ID: 41, URL: base + "#issuecomment-7"}}}
	if _, found := ReplyTarget(th, 41); found {
		t.Fatal("a body or review with the trigger's id must not count as the trigger")
	}
}

func TestComment(t *testing.T) {
	th := Thread{Items: []Item{{Kind: PullBody, ID: 6}, {Kind: Review, ID: 6}, {Kind: ReviewComment, ID: 6, Body: "inline"}, {Kind: Comment, ID: 7, Body: "plain"}}}
	if it, ok := th.Comment(6); !ok || it.Body != "inline" {
		t.Fatalf("Comment(6) = %+v, %v", it, ok)
	}
	if it, ok := th.Comment(7); !ok || it.Body != "plain" {
		t.Fatalf("Comment(7) = %+v, %v", it, ok)
	}
	if _, ok := th.Comment(8); ok {
		t.Fatal("Comment(8) found")
	}
}

func TestAnchor(t *testing.T) {
	for url, want := range map[string]int64{base + "#issuecomment-7": 7, base: 0, "": 0, base + "#issuecomment-x": 0} {
		if got := (Item{URL: url}).anchor(); got != want {
			t.Errorf("Anchor(%q) = %d, want %d", url, got, want)
		}
	}
}
