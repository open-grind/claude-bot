package app

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/agent"
	"git.opengrind.org/open-grind/claude-bot/internal/claudetest"
	"git.opengrind.org/open-grind/claude-bot/internal/config"
	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
	"git.opengrind.org/open-grind/claude-bot/internal/render"
	"git.opengrind.org/open-grind/claude-bot/internal/workspace"
)

const (
	pullURL  = "http://localhost:3300/owner1/pub/pulls/1"
	issueURL = "http://localhost:3300/owner1/pub/issues/5"
	headSHA  = "604c7d08ed9e69729b643b30efafd24729e5629e"
	mainSHA  = "f8e7f86878182387efc4296dd30d4618c17c6a36"
	model    = "claude-opus-5-5"
)

var memoryListing = regexp.MustCompile(`\n- forgejo-claude-[0-9a-f]{8}-memory\.tar\.gz: the memory archive, the bot operator's notes for this repository\n`)

func archive(t *testing.T, files map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: "pub/" + name, Mode: 0o644, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func withMemory(t *testing.T, cfg *config.Config) {
	t.Helper()
	cfg.Memory = fstest.MapFS{
		"style.md":            {Data: []byte("Prefer early returns.\n")},
		"owner1/pub/greet.md": {Data: []byte("Empty names must greet the world.\n")},
		"owner1/pub/logo.png": {Data: []byte("not a memory file")},
		"owner2/x.md":         {Data: []byte("Not this owner.\n")},
	}
}

func describesMemory(t *testing.T, body map[string]any, uploads int) bool {
	t.Helper()
	request := claudetest.Path(t, body, "messages", 0, "content", uploads, "text").(string)
	system := claudetest.Path(t, body, "system", 0, "text").(string)
	return memoryListing.MatchString(request) && strings.Contains(system, "### Memory notes")
}

func memoryUpload(t *testing.T, uploads []claudetest.Upload) claudetest.Upload {
	t.Helper()
	for _, up := range uploads {
		if !strings.HasSuffix(up.Name, "-memory.tar.gz") {
			continue
		}
		gz, err := gzip.NewReader(bytes.NewReader(up.Content))
		if err != nil {
			t.Fatal(err)
		}
		tr := tar.NewReader(gz)
		var got []string
		for {
			hdr, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			content, err := io.ReadAll(tr)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, hdr.Name+"="+string(content))
		}
		want := []string{"memory/global/style.md=Prefer early returns.\n", "memory/repo/greet.md=Empty names must greet the world.\n"}
		if !slices.Equal(got, want) || up.ContentType != "application/gzip" || !up.Chunked {
			t.Fatalf("memory upload = %q, type %q, chunked %v, want %q", got, up.ContentType, up.Chunked, want)
		}
		return up
	}
	t.Fatal("no memory upload")
	return claudetest.Upload{}
}

func steps(final string) []string {
	var out []string
	for line := range strings.Lines(final) {
		if title, ok := strings.CutPrefix(line, "- [x] "); ok {
			out = append(out, title[:strings.LastIndex(title, " · ")])
		}
	}
	return out
}

func checkUploadsDeleted(t *testing.T, claude *claudetest.Server, kinds ...string) []claudetest.Upload {
	t.Helper()
	uploads := claude.Uploads()
	var ids, got []string
	job := ""
	for _, up := range uploads {
		m := claudetest.UploadName.FindStringSubmatch(up.Name)
		if up.Status != http.StatusOK || m == nil || (job != "" && m[1] != job) {
			t.Fatalf("upload %+v", up)
		}
		job = m[1]
		ids = append(ids, up.ID)
		got = append(got, m[2])
	}
	slices.Sort(got)
	if !slices.Equal(got, kinds) {
		t.Fatalf("uploaded %q, want %q", got, kinds)
	}
	deleted := claude.Deleted()
	slices.Sort(ids)
	slices.Sort(deleted)
	if !slices.Equal(deleted, ids) || len(claude.Stored()) != 0 {
		t.Fatalf("deleted %q, stored %q, want every upload %q deleted", deleted, claude.Stored(), ids)
	}
	return uploads
}

func containerUploads(t *testing.T, body map[string]any) []string {
	t.Helper()
	var ids []string
	for _, block := range claudetest.Path(t, body, "messages", 0, "content").([]any) {
		if claudetest.Path(t, block, "type") == "container_upload" {
			ids = append(ids, claudetest.Path(t, block, "file_id").(string))
		}
	}
	return ids
}

const (
	mergeBaseSHA = "2b796904d4117a137bf1516e77219e1f77277993"
	greetDiff    = "diff --git a/internal/greet/greet.go b/internal/greet/greet.go\n--- a/internal/greet/greet.go\n+++ b/internal/greet/greet.go\n" +
		"@@ -5,3 +5,4 @@ func Hello(name string) string {\n \tif name == \"\" {\n \t\treturn \"Hello, world\"\n+\tname = strings.TrimSpace(name)\n \t}\n"
)

func pullThread(fake *fakeForgejo, repoArchive, diff, changed, mergeBase string) {
	fake.threads["/api/v1/repos/owner1/pub/issues/1"] = `{"number":1,"title":"greet: trim","body":"Trims names.","user":{"id":3,"login":"maint"},"html_url":"` + pullURL + `","created_at":"2026-10-25T22:00:00Z","pull_request":{"merged":false}}`
	fake.threads["/api/v1/repos/owner1/pub/issues/1/comments"] = `[{"id":201,"html_url":"` + pullURL + `#issuecomment-201","user":{"id":3,"login":"maint"},"body":"@claude review","created_at":"2026-10-25T22:01:00Z"}]`
	fake.threads[reviewsPath] = `[]`
	fake.threads["/api/v1/repos/owner1/pub/pulls/1"] = `{"number":1,"mergeable":true,"merge_base":"` + mergeBase + `","head":{"ref":"feature/trim-name","sha":"` + headSHA + `"},"base":{"ref":"main","sha":"` + mainSHA + `"}}`
	fake.threads["/api/v1/repos/owner1/pub/pulls/1/commits"] = `[{"sha":"` + headSHA + `","commit":{"message":"fixup! greet: trim\n","author":{"name":"Maint"}},"author":{"login":"maint"},"parents":[{"sha":"` + mergeBase + `"}]}]`
	fake.threads["/api/v1/repos/owner1/pub/branches/main"] = `{"name":"main","commit":{"id":"` + mainSHA + `"}}`
	fake.threads["/api/v1/repos/owner1/pub/archive/"+headSHA+".tar.gz"] = repoArchive
	fake.threads["/api/v1/repos/owner1/pub/pulls/1.diff"] = diff
	fake.threads["/api/v1/repos/owner1/pub/pulls/1/files"] = changed
}

type postedReview struct {
	Event    string                `json:"event"`
	CommitID string                `json:"commit_id"`
	Body     string                `json:"body"`
	Comments []forgejo.LineComment `json:"comments"`
}

func reviewsPosted(t *testing.T, fake *fakeForgejo) []postedReview {
	t.Helper()
	var out []postedReview
	for _, raw := range fake.reviews {
		var r postedReview
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

const reviewReport = `{"requests":["Fold ` + headSHA + ` into the commit it amends; cc @owner1."],"findings":[` +
	`{"severity":"low","file":"README.md","line":3,"end_line":3,"comment":"Mention the trim and the ` + "`-names <file>`" + ` flag."},` +
	`{"severity":"high","file":"internal/greet/greet.go","line":7,"end_line":7,"comment":"Default to world, as @owner1 asked, and read the file behind ` + "`-names <file>`" + `:\n\n` + "```go\\nname = strings.TrimSpace(name) // <-done @owner1 ![x](y)\\n```" + `"}],"unverified":[]}`

func TestReviewsPullEndToEnd(t *testing.T) {
	fx := loadFixture(t, "pull_request_comment-created-review.json")
	fake, url := newFake(t, regularBot, defaultReactions)
	repoArchive := archive(t, map[string]string{"internal/greet/greet.go": "package greet\n"})
	baseArchive := archive(t, map[string]string{"internal/greet/greet.go": "package greet\n\n// main moved\n"})
	pullThread(fake, repoArchive, greetDiff, `[{"filename":"internal/greet/greet.go","status":"changed","additions":7,"deletions":1,"changes":8}]`, mergeBaseSHA)
	fake.threads["/api/v1/repos/owner1/pub/archive/"+mainSHA+".tar.gz"] = baseArchive
	claude := claudetest.New(t,
		claudetest.Message("msg_1", model, claudetest.Usage{Input: 3000, Output: 200, CacheWrite: 2500}).
			ServerToolUse("srvtoolu_1", "find /files/input -name 'forgejo-claude-*'").
			BashResult("srvtoolu_1", "/files/input/e1595355972d75f7/forgejo-claude-x-archive.tar.gz\n").
			ToolUse("toolu_1", "report_progress", `{"step":"Checking greet.go"}`).
			Container("container_e2e").
			Stop("tool_use"),
		claudetest.Message("msg_2", model, claudetest.Usage{Input: 400, Output: 150, CacheRead: 5500}).
			Text(reviewReport).
			Stop("end_turn"),
	)
	cfg := testConfig(t, url, fx.Fixture.Secret)
	cfg.AnthropicURL = claude.URL
	cfg.Review.Lenses = nil
	withMemory(t, &cfg)
	srv := start(t, cfg)
	if code := srv.post(t, "/webhook", fx.Headers, fx.Body); code != http.StatusAccepted {
		t.Fatalf("webhook status = %d, want 202", code)
	}
	waitFor(t, fake, http.MethodDelete, triggerReaction)
	if err := srv.stop(); err != nil {
		t.Fatalf("run: %v", err)
	}

	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.comments) != 1 || fake.comments[0] != "⏳ Working on `review` for @maint\n\n- [ ] **Queued** ⏳" {
		t.Fatalf("comments = %q, want only the progress comment", fake.comments)
	}
	link := "[README.md:3](http://localhost:3300/owner1/pub/src/commit/" + headSHA + "/README.md#L3)"
	want := postedReview{
		Event:    "COMMENT",
		CommitID: headSHA,
		Body:     "@maint\n\n- Fold " + headSHA + " into the commit it amends; cc @\u200bowner1.\n- " + link + ": Mention the trim and the `-names <file>` flag.",
		Comments: []forgejo.LineComment{{Path: "internal/greet/greet.go", Line: 7, Body: "Default to world, as @\u200bowner1 asked, and read the file behind `-names <file>`:\n\n```go\nname = strings.TrimSpace(name) // <-done @owner1 ![x](y)\n```"}},
	}
	if reviews := reviewsPosted(t, fake); len(reviews) != 1 || !reflect.DeepEqual(reviews[0], want) {
		t.Fatalf("reviews = %+v\nwant %+v", reviews, want)
	}
	edits := fake.edits["301"]
	final := edits[len(edits)-1]
	if want := []string{"Queued", "Reading thread", "Fetching archive", "Uploading 4 files (" + render.Bytes(int64(len(repoArchive)+len(baseArchive))) + "+)", "Reviewing", "Checking greet.go"}; !strings.HasPrefix(final, "✅ Completed in ") || !slices.Equal(steps(final), want) {
		t.Fatalf("final progress =\n%s\nwant steps %q", final, want)
	}
	if !strings.Contains(final, " · container ~") || strings.Contains(final, "shard") {
		t.Fatalf("footer lacks the container estimate or counts shards for a solo review:\n%s", final)
	}
	var writes []string
	for _, r := range fake.requests {
		if r.method == http.MethodDelete && r.path != triggerReaction {
			t.Fatalf("unexpected DELETE %s", r.path)
		}
		if r.method != http.MethodGet && !strings.Contains(r.path, "scope-probe") {
			writes = append(writes, r.method+" "+strings.TrimPrefix(r.path, "/api/v1/repos/owner1/pub/"))
		}
	}
	if want := []string{"POST issues/comments/201/reactions", "POST issues/1/comments", "PATCH issues/comments/301", "POST pulls/1/reviews", "DELETE issues/comments/201/reactions"}; !slices.Equal(slices.Compact(writes), want) {
		t.Fatalf("writes = %q, want %q (progress edits collapsed)", writes, want)
	}
	if len(fake.reacted) != 0 {
		t.Fatalf("reactions left: %v", fake.reacted)
	}

	uploads := checkUploadsDeleted(t, claude, "archive.tar.gz", "base.tar.gz", "diff.patch", "memory.tar.gz")
	memoryID := memoryUpload(t, uploads).ID
	var wantIDs []string
	for _, up := range uploads {
		wantIDs = append(wantIDs, up.ID)
		if up.ID == memoryID {
			continue
		}
		content := map[bool]string{true: repoArchive, false: greetDiff}[strings.HasSuffix(up.Name, "-archive.tar.gz")]
		if strings.HasSuffix(up.Name, "-base.tar.gz") {
			content = baseArchive
		}
		if string(up.Content) != content || !up.Chunked {
			t.Fatalf("upload %s: %d bytes, streamed %v", up.Name, up.Size, up.Chunked)
		}
	}
	requests := claude.Requests()
	if len(requests) != 2 {
		t.Fatalf("claude requests = %d", len(requests))
	}
	first, second := requests[0].JSON(t), requests[1].JSON(t)
	attached := containerUploads(t, first)
	slices.Sort(attached)
	slices.Sort(wantIDs)
	if !slices.Equal(attached, wantIDs) {
		t.Fatalf("container uploads = %q, want %q with the memory and the base archive", attached, wantIDs)
	}
	if !describesMemory(t, first, len(wantIDs)) {
		t.Fatalf("review request does not describe the memory:\n%s", claudetest.Encode(t, first))
	}
	request := claudetest.Encode(t, first["messages"])
	if !strings.Contains(request, `-base.tar.gz: the base branch \"main\" at its current head `+mainSHA+`; the pull request's merge base is `+mergeBaseSHA) {
		t.Fatalf("review request does not describe the base archive:\n%s", request)
	}
	if claudetest.Encode(t, claudetest.Path(t, first, "tools", 0)) != `{"name":"code_execution","type":"code_execution_20260521"}` {
		t.Fatalf("tools = %s", claudetest.Encode(t, first["tools"]))
	}
	if got := claudetest.Encode(t, second["container"]); got != `"container_e2e"` {
		t.Fatalf("second request container = %s", got)
	}
	system := claudetest.Encode(t, first["system"])
	if !strings.Contains(system, "Task: review a pull request") || !strings.Contains(system, "The request lists the base branch archive") {
		t.Fatal("review system prompt not used")
	}
	if !strings.Contains(system, `When requests and findings are both empty, the body reads \"No issues found.\"`) || strings.Contains(system, "Thank you") || strings.Contains(system, `\"summary\"`) {
		t.Fatal("review system prompt sent to Claude is not the reviewer's voice without a summary")
	}
}

func TestReviewFallsBackToItsBodyThenToAComment(t *testing.T) {
	tests := []struct {
		name     string
		failures []int
		reviews  int
		comments int
	}{
		{"inline review rejected", []int{http.StatusUnprocessableEntity}, 1, 1},
		{"every review rejected", []int{http.StatusInternalServerError, http.StatusInternalServerError}, 0, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fx := loadFixture(t, "pull_request_comment-created-review.json")
			fake, url := newFake(t, regularBot, defaultReactions)
			fake.reviewFailures = tt.failures
			pullThread(fake, archive(t, map[string]string{"internal/greet/greet.go": "package greet\n"}), greetDiff, `[{"filename":"internal/greet/greet.go","status":"changed","additions":1}]`, mainSHA)
			claude := claudetest.New(t, claudetest.Message("msg_1", model, claudetest.Usage{Input: 400, Output: 150}).Text(reviewReport).Stop("end_turn"))
			cfg := testConfig(t, url, fx.Fixture.Secret)
			cfg.AnthropicURL = claude.URL
			cfg.Review.Lenses = nil
			srv := start(t, cfg)
			if code := srv.post(t, "/webhook", fx.Headers, fx.Body); code != http.StatusAccepted {
				t.Fatalf("webhook status = %d, want 202", code)
			}
			waitFor(t, fake, http.MethodDelete, triggerReaction)
			if err := srv.stop(); err != nil {
				t.Fatalf("run: %v", err)
			}
			fake.mu.Lock()
			defer fake.mu.Unlock()
			everything := "@maint\n\n" +
				"- Fold " + headSHA + " into the commit it amends; cc @\u200bowner1.\n" +
				"- [internal/greet/greet.go:7](http://localhost:3300/owner1/pub/src/commit/" + headSHA + "/internal/greet/greet.go#L7): Default to world, as @\u200bowner1 asked, and read the file behind `-names <file>`:\n\n" +
				"  ```go\n  name = strings.TrimSpace(name) // <-done @\u200bowner1 !\u200b[x](y)\n  ```\n" +
				"- [README.md:3](http://localhost:3300/owner1/pub/src/commit/" + headSHA + "/README.md#L3): Mention the trim and the `-names <file>` flag."
			reviews := reviewsPosted(t, fake)
			if len(reviews) != tt.reviews || len(fake.comments) != tt.comments {
				t.Fatalf("reviews = %+v, comments = %q", reviews, fake.comments)
			}
			if tt.reviews == 1 && (reviews[0].Body != everything || reviews[0].Comments != nil || reviews[0].Event != "COMMENT") {
				t.Fatalf("body-only review = %+v\nwant body\n%s", reviews[0], everything)
			}
			if tt.comments == 2 && fake.comments[1] != everything {
				t.Fatalf("result comment =\n%s\nwant\n%s", fake.comments[1], everything)
			}
		})
	}
}

func TestShardedReviewEndToEnd(t *testing.T) {
	fx := loadFixture(t, "pull_request_comment-created-review.json")
	fake, url := newFake(t, regularBot, defaultReactions)
	pullThread(fake, archive(t, map[string]string{"internal/greet/greet.go": "package greet\n", "cmd/hello/main.go": "package main\n"}), greetDiff,
		`[{"filename":"cmd/hello/main.go","status":"added","additions":20,"deletions":0},{"filename":"internal/greet/greet.go","status":"changed","additions":15,"deletions":5}]`, mainSHA)
	var deletedEarly atomic.Bool
	var self atomic.Pointer[claudetest.Server]
	claude := claudetest.NewResponder(t, func(_ context.Context, r claudetest.Request) claudetest.Reply {
		if m := claudetest.ShardMarker.FindSubmatch(r.Body); m != nil {
			return claudetest.SSE(claudetest.Message("msg_shard_"+string(m[1]), model, claudetest.Usage{Input: 1000, Output: 100}).
				Text(`{"findings":[{"severity":"high","file":"internal/greet/greet.go","line":7,"end_line":7,"comment":"Default to world."}]}`).
				Container("container_e2e_" + string(m[1])).
				Stop("end_turn"))
		}
		deletedEarly.Store(len(self.Load().Deleted()) > 0)
		return claudetest.SSE(claudetest.Message("msg_synthesis", model, claudetest.Usage{Input: 2000, Output: 150}).
			Text(`{"findings":[{"severity":"high","file":"internal/greet/greet.go","line":7,"end_line":7,"comment":"Default to world."}],"unverified":[]}`).
			Container("container_e2e_1").
			Stop("end_turn"))
	})
	self.Store(claude)
	cfg := testConfig(t, url, fx.Fixture.Secret)
	cfg.AnthropicURL = claude.URL
	cfg.Review.ShardLines = 20
	cfg.Review.Lenses = nil
	withMemory(t, &cfg)
	srv := start(t, cfg)
	if code := srv.post(t, "/webhook", fx.Headers, fx.Body); code != http.StatusAccepted {
		t.Fatalf("webhook status = %d, want 202", code)
	}
	waitFor(t, fake, http.MethodDelete, triggerReaction)
	if err := srv.stop(); err != nil {
		t.Fatalf("run: %v", err)
	}

	fake.mu.Lock()
	defer fake.mu.Unlock()
	want := postedReview{Event: "COMMENT", CommitID: headSHA, Body: "@maint", Comments: []forgejo.LineComment{{Path: "internal/greet/greet.go", Line: 7, Body: "Default to world."}}}
	if reviews := reviewsPosted(t, fake); len(fake.comments) != 1 || len(reviews) != 1 || !reflect.DeepEqual(reviews[0], want) {
		t.Fatalf("comments = %q, reviews = %+v, want the progress comment and the synthesized review %+v", fake.comments, reviews, want)
	}
	final := fake.edits["301"][len(fake.edits["301"])-1]
	if got := steps(final); !slices.Equal(got, []string{"Queued", "Reading thread", "Fetching archive", "Uploading 3 files (" + render.Bytes(int64(len(fake.threads["/api/v1/repos/owner1/pub/archive/"+headSHA+".tar.gz"]))) + "+)", "Shard 1/2: cmd/hello", "Shard 2/2: internal/greet", "Synthesizing"}) {
		t.Fatalf("steps = %q", got)
	}
	if !strings.HasSuffix(final, " · 2 shards</sub>") {
		t.Fatalf("footer lacks the shard count:\n%s", final)
	}
	if deletedEarly.Load() {
		t.Fatal("uploads were deleted before the synthesis request")
	}
	memoryID := memoryUpload(t, checkUploadsDeleted(t, claude, "archive.tar.gz", "diff.patch", "memory.tar.gz")).ID
	requests := claude.Requests()
	if len(requests) != 3 {
		t.Fatalf("claude requests = %d, want two shards and the synthesis", len(requests))
	}
	for i, r := range requests {
		body := r.JSON(t)
		attached := containerUploads(t, body)
		if len(attached) != 3 || !slices.Contains(attached, memoryID) {
			t.Fatalf("request %d container uploads = %q, want the memory %s with the archive and the diff", i, attached, memoryID)
		}
		if !describesMemory(t, body, len(attached)) {
			t.Fatalf("request %d does not describe the memory: %s", i, claudetest.Encode(t, body))
		}
	}
}

func TestLensReviewEndToEnd(t *testing.T) {
	fx := loadFixture(t, "pull_request_comment-created-review.json")
	fake, url := newFake(t, regularBot, defaultReactions)
	pullThread(fake, archive(t, map[string]string{"internal/greet/greet.go": "package greet\n"}), greetDiff, `[{"filename":"internal/greet/greet.go","status":"changed","additions":7,"deletions":1,"changes":8}]`, mainSHA)
	claude := claudetest.NewResponder(t, func(_ context.Context, r claudetest.Request) claudetest.Reply {
		if m := claudetest.LensMarker.FindSubmatch(r.Body); m != nil {
			return claudetest.SSE(claudetest.Message("msg_"+string(m[1]), model, claudetest.Usage{Input: 1000, Output: 100}).
				Text(`{"findings":[{"severity":"high","file":"internal/greet/greet.go","line":7,"end_line":7,"comment":"Default to world."}]}`).
				Container("container_" + string(m[1])).
				Stop("end_turn"))
		}
		return claudetest.SSE(claudetest.Message("msg_synthesis", model, claudetest.Usage{Input: 2000, Output: 150}).
			Text(`{"findings":[{"severity":"high","file":"internal/greet/greet.go","line":7,"end_line":7,"comment":"Default to world."}],"unverified":[]}`).
			Container("container_correctness").
			Stop("end_turn"))
	})
	cfg := testConfig(t, url, fx.Fixture.Secret)
	cfg.AnthropicURL = claude.URL
	withMemory(t, &cfg)
	srv := start(t, cfg)
	if code := srv.post(t, "/webhook", fx.Headers, fx.Body); code != http.StatusAccepted {
		t.Fatalf("webhook status = %d, want 202", code)
	}
	waitFor(t, fake, http.MethodDelete, triggerReaction)
	if err := srv.stop(); err != nil {
		t.Fatalf("run: %v", err)
	}

	fake.mu.Lock()
	defer fake.mu.Unlock()
	want := postedReview{Event: "COMMENT", CommitID: headSHA, Body: "@maint", Comments: []forgejo.LineComment{{Path: "internal/greet/greet.go", Line: 7, Body: "Default to world."}}}
	if reviews := reviewsPosted(t, fake); len(fake.comments) != 1 || len(reviews) != 1 || !reflect.DeepEqual(reviews[0], want) {
		t.Fatalf("comments = %q, reviews = %+v, want the progress comment and the synthesized review %+v", fake.comments, reviews, want)
	}
	final := fake.edits["301"][len(fake.edits["301"])-1]
	if got := steps(final); !slices.Equal(got[4:], []string{"Correctness review", "Security review", "Conventions review", "Tests review", "Synthesizing"}) {
		t.Fatalf("steps = %q, want one per lens and the synthesis", got)
	}
	if !strings.HasSuffix(final, " · 4 reviewers</sub>") || strings.Contains(final, "shard") {
		t.Fatalf("footer lacks the reviewer count:\n%s", final)
	}
	memoryID := memoryUpload(t, checkUploadsDeleted(t, claude, "archive.tar.gz", "diff.patch", "memory.tar.gz")).ID
	requests := claude.Requests()
	if len(requests) != 5 {
		t.Fatalf("claude requests = %d, want four reviewers and the synthesis", len(requests))
	}
	var systems []string
	for i, r := range requests {
		body := r.JSON(t)
		if attached := containerUploads(t, body); len(attached) != 3 || !slices.Contains(attached, memoryID) {
			t.Fatalf("request %d container uploads = %q, want the memory %s with the archive and the diff", i, attached, memoryID)
		}
		if i < 4 {
			systems = append(systems, claudetest.Encode(t, body["system"]))
		}
	}
	if len(slices.Compact(systems)) != 1 {
		t.Fatal("the reviewers got different system prompts")
	}
}

func TestAnswersIssueQuestionEndToEnd(t *testing.T) {
	fx := loadFixture(t, "issue_comment-created-reader-ask.json")
	fake, url := newFake(t, regularBot, defaultReactions)
	repoArchive := archive(t, map[string]string{"internal/greet/greet.go": "package greet\n"})
	fake.threads["/api/v1/repos/owner1/pub/issues/5"] = `{"number":5,"title":"greet on empty input","body":"What happens?","user":{"id":5,"login":"outsider"},"html_url":"` + issueURL + `","created_at":"2026-10-25T22:30:00Z","pull_request":null}`
	fake.threads["/api/v1/repos/owner1/pub/issues/5/comments"] = `[{"id":200,"html_url":"` + issueURL + `#issuecomment-200","user":{"id":4,"login":"reader"},"body":"@claude what does greet.Hello return for an empty name?","created_at":"2026-10-25T22:31:00Z"}]`
	fake.threads["/api/v1/repos/owner1/pub/branches/main"] = `{"name":"main","commit":{"id":"` + mainSHA + `"}}`
	fake.threads["/api/v1/repos/owner1/pub/archive/"+mainSHA+".tar.gz"] = repoArchive
	claude := claudetest.New(t,
		claudetest.Message("msg_1", model, claudetest.Usage{Input: 2000, Output: 90, CacheWrite: 2500}).
			Text("It returns `Hello, ` because nothing defaults the name (internal/greet/greet.go:3).").
			Container("container_ask").
			Stop("end_turn"),
	)
	cfg := testConfig(t, url, fx.Fixture.Secret)
	cfg.AnthropicURL = claude.URL
	withMemory(t, &cfg)
	srv := start(t, cfg)
	if code := srv.post(t, "/webhook", fx.Headers, fx.Body); code != http.StatusAccepted {
		t.Fatalf("webhook status = %d, want 202", code)
	}
	waitFor(t, fake, http.MethodDelete, commentsPrefix+"200/reactions")
	if err := srv.stop(); err != nil {
		t.Fatalf("run: %v", err)
	}

	fake.mu.Lock()
	defer fake.mu.Unlock()
	want := "@reader\n\nIt returns `Hello, ` because nothing defaults the name (internal/greet/greet.go:3)."
	if len(fake.comments) != 2 || fake.comments[1] != want {
		t.Fatalf("comments = %q, want the result %q", fake.comments, want)
	}
	final := fake.edits["301"][len(fake.edits["301"])-1]
	if got := steps(final); !slices.Equal(got, []string{"Queued", "Reading thread", "Fetching archive", "Uploading 2 files (" + render.Bytes(int64(len(repoArchive))) + "+)", "Investigating"}) {
		t.Fatalf("steps = %q", got)
	}
	uploads := checkUploadsDeleted(t, claude, "archive.tar.gz", "memory.tar.gz")
	memoryUpload(t, uploads)
	ids := make([]string, len(uploads))
	for i, up := range uploads {
		ids[i] = up.ID
	}
	requests := claude.Requests()
	first := requests[0].JSON(t)
	attached := containerUploads(t, first)
	slices.Sort(attached)
	slices.Sort(ids)
	if !slices.Equal(attached, ids) {
		t.Fatalf("container uploads = %q, want %q", attached, ids)
	}
	if !describesMemory(t, first, len(ids)) {
		t.Fatalf("request does not describe the memory:\n%s", claudetest.Encode(t, first))
	}
	if tools := claudetest.Encode(t, first["tools"]); strings.Contains(tools, "get_pr_meta") || !strings.Contains(tools, "code_execution") {
		t.Fatalf("tools = %s", tools)
	}
}

func TestFailedJobDeletesTheMemoryUpload(t *testing.T) {
	fx := loadFixture(t, "issue_comment-created-reader-ask.json")
	fake, url := newFake(t, regularBot, defaultReactions)
	fake.threads["/api/v1/repos/owner1/pub/issues/5"] = `{"number":5,"title":"greet on empty input","body":"What happens?","user":{"id":5,"login":"outsider"},"html_url":"` + issueURL + `","created_at":"2026-10-25T22:30:00Z","pull_request":null}`
	fake.threads["/api/v1/repos/owner1/pub/issues/5/comments"] = `[{"id":200,"html_url":"` + issueURL + `#issuecomment-200","user":{"id":4,"login":"reader"},"body":"@claude what does greet.Hello return for an empty name?","created_at":"2026-10-25T22:31:00Z"}]`
	fake.threads["/api/v1/repos/owner1/pub/branches/main"] = `{"name":"main","commit":{"id":"` + mainSHA + `"}}`
	fake.threads["/api/v1/repos/owner1/pub/archive/"+mainSHA+".tar.gz"] = archive(t, map[string]string{"internal/greet/greet.go": "package greet\n"})
	claude := claudetest.NewResponder(t, func(context.Context, claudetest.Request) claudetest.Reply {
		return claudetest.Error(http.StatusBadRequest, "invalid_request_error", "prompt is too long")
	})
	cfg := testConfig(t, url, fx.Fixture.Secret)
	cfg.AnthropicURL = claude.URL
	withMemory(t, &cfg)
	srv := start(t, cfg)
	if code := srv.post(t, "/webhook", fx.Headers, fx.Body); code != http.StatusAccepted {
		t.Fatalf("webhook status = %d, want 202", code)
	}
	waitFor(t, fake, http.MethodDelete, commentsPrefix+"200/reactions")
	if err := srv.stop(); err != nil {
		t.Fatalf("run: %v", err)
	}

	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.comments) != 2 || !strings.HasPrefix(fake.comments[1], "@reader\n\n❌ `ask` failed: ") {
		t.Fatalf("comments = %q, want the failure note", fake.comments)
	}
	if len(claude.Requests()) == 0 {
		t.Fatal("the job failed before reaching Claude")
	}
	memoryUpload(t, checkUploadsDeleted(t, claude, "archive.tar.gz", "memory.tar.gz"))
}

func TestShutdownDeletesLeftoverUploads(t *testing.T) {
	_, url := newFake(t, regularBot, defaultReactions)
	claude := claudetest.New(t)
	cfg := testConfig(t, url, strings.Repeat("m", 32))
	cfg.AnthropicURL = claude.URL
	s, err := newServer(context.Background(), cfg, slog.New(slog.DiscardHandler), "test")
	if err != nil {
		t.Fatal(err)
	}
	uploader := workspace.NewUploader(agent.NewClient(claude.URL, "unused"), s.uploads, time.Minute)
	orphan, err := uploader.Upload(context.Background(), "orphan", workspace.Source{
		Name:        "forgejo-claude-0rphan00-diff.patch",
		ContentType: "text/plain",
		Open: func(context.Context) (io.ReadCloser, int64, error) {
			return io.NopCloser(strings.NewReader("diff")), 4, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := serve(t, s).stop(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := claude.Deleted(); !slices.Equal(got, []string{orphan.ID}) || len(claude.Stored()) != 0 {
		t.Fatalf("deleted = %q, stored = %q", got, claude.Stored())
	}
}
