package render

import (
	"reflect"
	"strings"
	"testing"

	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
	"git.opengrind.org/open-grind/claude-bot/internal/review"
)

var head = Commit{RepoURL: "http://localhost:3300/owner1/pub", SHA: "604c7d08ed9e69729b643b30efafd24729e5629e"}

const src = "http://localhost:3300/owner1/pub/src/commit/604c7d08ed9e69729b643b30efafd24729e5629e/"

func within(file string, first, last int) Anchor {
	return func(f string, line, end int) (int, bool) {
		if f != file || line < first || line > last {
			return 0, false
		}
		return min(max(end, line), last) - line, true
	}
}

func TestInlineReviewInTheShapeOfAFirstRound(t *testing.T) {
	r := review.Report{
		Requests: []string{
			"Rebase onto main. Git reports 2 conflict hunks at the end of `components.schemas`: keep main's `RightNowPostResponse` and add the 3 new components after it.",
			"Fold 0152d88d0 and 2b5cd2511 into the commits they amend and keep each commit message to one line. Drop `GET /v3/rightnow/active-post` from the PR description; this PR no longer changes it.",
		},
		Findings: []review.Finding{
			{Severity: review.Low, File: "docs/lib/openapi.json", Line: 1704, EndLine: 1704, Comment: "Remove; with the `status` values listed this adds nothing."},
			{Severity: review.High, File: "docs/lib/openapi.json", Line: 2898, Comment: "Remove this description. Main marks this route deprecated with its own `description`; the merge keeps both keys and `JSON.parse` takes this one."},
			{Severity: review.Critical, File: "docs/lib/legacy.json", Line: 12, Comment: "Leaks the session token in an example; remove it."},
			{Severity: review.Medium, File: "./docs/lib/openapi.json", Line: 1009, EndLine: 1012, Comment: "Type the items from the client model (`ConsumableInventory`):\n`profileId` (string), `remaining` (integer)."},
			{Severity: review.Medium, File: "docs/README.md", Comment: "List the 30 documented endpoints."},
		},
	}
	draft := InlineReview(r, head, within("docs/lib/openapi.json", 1000, 3000), 60)
	wantBody := "- [docs/lib/legacy.json:12](" + src + "docs/lib/legacy.json#L12): Leaks the session token in an example; remove it.\n" +
		"- Rebase onto main. Git reports 2 conflict hunks at the end of `components.schemas`: keep main's `RightNowPostResponse` and add the 3 new components after it.\n" +
		"- Fold 0152d88d0 and 2b5cd2511 into the commits they amend and keep each commit message to one line. Drop `GET /v3/rightnow/active-post` from the PR description; this PR no longer changes it.\n" +
		"- [docs/README.md](" + src + "docs/README.md): List the 30 documented endpoints."
	if draft.Body != wantBody {
		t.Fatalf("body =\n%s\n\nwant\n%s", draft.Body, wantBody)
	}
	wantComments := []forgejo.LineComment{
		{Path: "docs/lib/openapi.json", Line: 2898, Body: "Remove this description. Main marks this route deprecated with its own `description`; the merge keeps both keys and `JSON.parse` takes this one."},
		{Path: "docs/lib/openapi.json", Line: 1009, ExtraLines: 3, Body: "Type the items from the client model (`ConsumableInventory`):\n`profileId` (string), `remaining` (integer)."},
		{Path: "docs/lib/openapi.json", Line: 1704, Body: "Remove; with the `status` values listed this adds nothing."},
	}
	if !reflect.DeepEqual(draft.Comments, wantComments) || draft.Overflow != 0 {
		t.Fatalf("comments = %+v, overflow %d", draft.Comments, draft.Overflow)
	}
	for _, c := range draft.Comments {
		if strings.Contains(draft.Body, c.Body) {
			t.Errorf("body repeats the inline comment %q", c.Body)
		}
	}
	for _, banned := range []string{"Verdict", "###", "Critical", "**", noIssues} {
		if strings.Contains(draft.Body, banned) {
			t.Errorf("body carries %q, want no verdict, headings or decorative bold", banned)
		}
	}
}

func TestInlineReviewInTheShapeOfAFollowUp(t *testing.T) {
	r := review.Report{
		Requests: []string{
			"Make the commit message one line, no body.",
			"docs/content/privacy.md: extend the OpenStreetMap entry to the chat Location tab and to opening a shared location on openstreetmap.org.",
		},
		Findings: []review.Finding{{Severity: review.Medium, File: "src/LocateMeButton.svelte.test.ts", Line: 40, EndLine: 41, Comment: "Still passes with the `mounted` guard removed; wait a macrotask (`setTimeout(0)`)."}},
	}
	draft := InlineReview(r, head, within("src/LocateMeButton.svelte.test.ts", 1, 80), 60)
	want := "- Make the commit message one line, no body.\n" +
		"- docs/content/privacy.md: extend the OpenStreetMap entry to the chat Location tab and to opening a shared location on openstreetmap.org."
	if draft.Body != want {
		t.Fatalf("body =\n%s\n\nwant\n%s", draft.Body, want)
	}
	if len(draft.Comments) != 1 || draft.Comments[0] != (forgejo.LineComment{Path: "src/LocateMeButton.svelte.test.ts", Line: 40, ExtraLines: 1, Body: r.Findings[0].Comment}) {
		t.Fatalf("comments = %+v", draft.Comments)
	}
	if posted := Result("Enucatl", draft.Body); !strings.HasPrefix(posted, "@Enucatl\n\n- Make") {
		t.Fatalf("posted body = %q", posted)
	}
}

func TestPostedFollowUpAfterAPartialFix(t *testing.T) {
	r := review.Report{
		Requests: []string{
			"Rebase onto main. Only the `main.go` hunk conflicts: main greets `strings.Join(os.Args[1:], \" \")` and imports `\"strings\"` (see inline).",
			"Fold 0637686a3 and d7162ba22 into 936ea8fc2 and cut its message to the subject line. Drop \"`Names` is covered by new unit tests\" from the PR description; the head has no `_test.go` file.",
		},
		Findings: []review.Finding{
			{Severity: review.High, File: "main.go", Line: 15, EndLine: 15, Comment: "Still exits 0 on a missing file: `./smoke /nonexistent` prints nothing. Check `err`, print it to stderr and `os.Exit(1)`."},
			{Severity: review.Medium, File: "main.go", Line: 11, EndLine: 18, Comment: "`go run . Alice` (README.md:6) opens a file named `Alice`. Keep main's joined arguments as the name and read the names file behind a flag such as `-names <file>`."},
		},
	}
	draft := InlineReview(r, head, within("main.go", 9, 20), 60)
	wantBody := "@owner1\n\n" +
		"- Rebase onto main. Only the `main.go` hunk conflicts: main greets `strings.Join(os.Args[1:], \" \")` and imports `\"strings\"` (see inline).\n" +
		"- Fold 0637686a3 and d7162ba22 into 936ea8fc2 and cut its message to the subject line. Drop \"`Names` is covered by new unit tests\" from the PR description; the head has no `_test.go` file."
	if got := Result("owner1", draft.Body); got != wantBody {
		t.Fatalf("posted body =\n%s\n\nwant\n%s", got, wantBody)
	}
	wantComments := []string{
		"Still exits 0 on a missing file: `./smoke /nonexistent` prints nothing. Check `err`, print it to stderr and `os.Exit(1)`.",
		"`go run . Alice` (README.md:6) opens a file named `Alice`. Keep main's joined arguments as the name and read the names file behind a flag such as `-names <file>`.",
	}
	for i, c := range draft.Comments {
		if got := Neutralize(c.Body); got != wantComments[i] {
			t.Errorf("inline comment %d = %q, want it byte for byte %q", i, got, wantComments[i])
		}
	}
	if len(draft.Comments) != len(wantComments) {
		t.Fatalf("comments = %+v", draft.Comments)
	}
}

func TestReviewBodyWithoutRequestsOrListedFindings(t *testing.T) {
	inline := []review.Finding{{Severity: review.High, File: "a.go", Line: 2, Comment: "Return `nil, err` here."}}
	tests := []struct {
		name   string
		report review.Report
		posted string
	}{
		{"nothing to report", review.Report{Requests: []string{}, Findings: []review.Finding{}}, "@alice\n\nNo issues found."},
		{"nothing at all", review.Report{}, "@alice\n\nNo issues found."},
		{"only unverified checks", review.Report{Unverified: []string{"go test: no toolchain"}}, "@alice\n\nNo issues found.\n\n- Couldn't verify: go test: no toolchain"},
		{"only inline findings", review.Report{Findings: inline}, "@alice"},
		{"inline findings and unverified checks", review.Report{Findings: inline, Unverified: []string{"go test: no toolchain"}}, "@alice\n\n- Couldn't verify: go test: no toolchain"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			draft := InlineReview(tt.report, head, within("a.go", 1, 9), 60)
			if posted := Result("alice", draft.Body); posted != tt.posted {
				t.Fatalf("posted body = %q, want %q", posted, tt.posted)
			}
			if len(draft.Comments) != len(tt.report.Findings) {
				t.Fatalf("comments = %+v", draft.Comments)
			}
		})
	}
}

func TestInlineCommentsAreCapped(t *testing.T) {
	var r review.Report
	for i, s := range []review.Severity{review.Low, review.High, review.Medium, review.Low, review.Critical} {
		r.Findings = append(r.Findings, review.Finding{Severity: s, File: "a.go", Line: i + 1, Comment: string(s) + " " + string(rune('a'+i))})
	}
	draft := InlineReview(r, head, within("a.go", 1, 9), 3)
	var inline []string
	for _, c := range draft.Comments {
		inline = append(inline, c.Body)
	}
	if want := []string{"critical e", "high b", "medium c"}; !reflect.DeepEqual(inline, want) || draft.Overflow != 2 {
		t.Fatalf("inline = %q, overflow %d", inline, draft.Overflow)
	}
	want := "- [a.go:1](" + src + "a.go#L1): low a\n- [a.go:4](" + src + "a.go#L4): low d"
	if draft.Body != want {
		t.Fatalf("body =\n%s\nwant\n%s", draft.Body, want)
	}
}

func TestReviewListsEveryFindingForTheBodyOnlyFallback(t *testing.T) {
	r := review.Report{
		Requests:   []string{"Rebase onto main."},
		Findings:   []review.Finding{{Severity: review.Low, File: "a.go", Line: 3, EndLine: 5, Comment: "Remove comment"}, {Severity: review.Critical, File: "b.go", Line: 9, Comment: "Logs the token."}},
		Unverified: []string{"go test: the container has go 1.22.0;\nthe module needs 1.25", "npm test: no node_modules"},
	}
	want := "- [b.go:9](" + src + "b.go#L9): Logs the token.\n" +
		"- Rebase onto main.\n" +
		"- [a.go:3-5](" + src + "a.go#L3-L5): Remove comment\n" +
		"- Couldn't verify: go test: the container has go 1.22.0; the module needs 1.25; npm test: no node_modules"
	if got := Review(r, head); got != want {
		t.Fatalf("body =\n%s\n\nwant\n%s", got, want)
	}
	if got := Review(review.Report{Unverified: r.Unverified[1:]}, head); got != "No issues found.\n\n- Couldn't verify: npm test: no node_modules" {
		t.Fatalf("clean review = %q", got)
	}
}

func TestListingNeverClaimsNoIssues(t *testing.T) {
	r := review.Report{
		Requests: []string{"Rebase onto main."},
		Findings: []review.Finding{{Severity: review.Low, File: "a.go", Line: 3, Comment: "Remove comment"}},
	}
	tests := []struct {
		name   string
		report review.Report
		want   string
	}{
		{"nothing at all", review.Report{}, ""},
		{"only unverified checks", review.Report{Unverified: []string{"npm test: no node_modules"}}, "- Couldn't verify: npm test: no node_modules"},
		{"findings", r, Review(r, head)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Listing(tt.report, head); got != tt.want {
				t.Fatalf("listing = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestMultiParagraphCommentsStayInTheirBullet(t *testing.T) {
	r := review.Report{Findings: []review.Finding{{Severity: review.High, File: "x.go", Line: 2, Comment: "Use the shared helper:\r\n\r\n```go\nreturn trim(name)\n```\n### not a heading"}}}
	want := "- [x.go:2](" + src + "x.go#L2): Use the shared helper:\n\n  ```go\n  return trim(name)\n  ```\n  ### not a heading"
	if got := Review(r, head); got != want {
		t.Fatalf("body =\n%q\nwant\n%q", got, want)
	}
}

func TestReviewTextIsNeutralizedLikeComments(t *testing.T) {
	r := review.Report{
		Requests: []string{"Drop ![x](https://t.example/p.png) from the description, cc @owner1, see #12.", "Ask @maint about <img src=x>."},
		Findings: []review.Finding{{Severity: review.High, File: "a.go", Line: 2, Comment: "cc @owner1, fixes #3:\n\n```go\n// @types/node #12 ![x](y) <b>\n```"}},
	}
	draft := InlineReview(r, head, within("a.go", 1, 9), 60)
	body := Result("maint", draft.Body)
	for _, want := range []string{"@maint\n\n", "Drop !\u200b[x](https://t.example/p.png) from the description, cc @\u200bowner1, see #\u200b12.", "Ask @\u200bmaint about <\u200bimg"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q:\n%s", want, body)
		}
	}
	comment := Neutralize(draft.Comments[0].Body)
	if want := "cc @\u200bowner1, fixes #\u200b3:\n\n```go\n// @types/node #12 ![x](y) <b>\n```"; comment != want {
		t.Fatalf("inline comment = %q, want the mention and reference defused and the code block byte for byte", comment)
	}
}

func TestFindingLinks(t *testing.T) {
	tests := []struct {
		name string
		f    review.Finding
		want string
	}{
		{"single line", review.Finding{File: "a.go", Line: 3, EndLine: 3}, "[a.go:3](" + src + "a.go#L3)"},
		{"backwards range", review.Finding{File: "a.go", Line: 9, EndLine: 2}, "[a.go:9](" + src + "a.go#L9)"},
		{"escaped segments", review.Finding{File: "docs/my notes/(draft)#1.md", Line: 1}, "[docs/my notes/(draft)#1.md:1](" + src + "docs/my%20notes/%28draft%29%231.md#L1)"},
		{"markdown in the path", review.Finding{File: "a_b/*x*.go", Line: 1}, "[a\\_b/\\*x\\*.go:1](" + src + "a_b/%2Ax%2A.go#L1)"},
		{"scoped package", review.Finding{File: "packages/@scope/x.ts"}, "[packages/@scope/x.ts](" + src + "packages/%40scope/x.ts)"},
		{"stays inside the commit", review.Finding{File: "../../../other/repo/x.go", Line: 1}, "[other/repo/x.go:1](" + src + "other/repo/x.go#L1)"},
		{"leading dot", review.Finding{File: "./cmd/main.go"}, "[cmd/main.go](" + src + "cmd/main.go)"},
		{"no file", review.Finding{Line: 3}, ""},
	}
	for _, tt := range tests {
		if got := location(tt.f, head); got != tt.want {
			t.Errorf("%s: location = %q, want %q", tt.name, got, tt.want)
		}
	}
}
