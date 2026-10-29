//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/app"
	"git.opengrind.org/open-grind/claude-bot/internal/claudetest"
	"git.opengrind.org/open-grind/claude-bot/internal/config"
)

const (
	model        = "claude-opus-5-5"
	botLogin     = "claude-bot"
	organization = "grind"
	requester    = "alice"
	outsider     = "bob"
	reader       = "carol"
	anthropicKey = "sk-ant-integration-0123456789abcdef"
	turnTime     = 400 * time.Millisecond
	firstComment = 5 * time.Second
	jobDeadline  = 2 * time.Minute
	pollInterval = 100 * time.Millisecond
	filesPerDir  = 5
	linesPerFile = 250
)

var lensTitles = []string{"Correctness", "Security", "Conventions", "Tests"}

func reviewer(body []byte) (string, bool) {
	shard, lens := claudetest.ShardMarker.FindSubmatch(body), claudetest.LensMarker.FindSubmatch(body)
	if shard == nil || lens == nil {
		return "", false
	}
	return string(shard[1]) + "_of_" + string(shard[2]) + "_" + string(lens[1]), true
}

func findLine(logs *claudetest.SyncBuffer, fragments ...string) string {
	for line := range strings.Lines(logs.String()) {
		if containsAll(line, fragments...) {
			return line
		}
	}
	return ""
}

func containsAll(s string, fragments ...string) bool {
	for _, f := range fragments {
		if !strings.Contains(s, f) {
			return false
		}
	}
	return true
}

type bot struct {
	addr string
	logs *claudetest.SyncBuffer
	stop func()
}

func listenAddress(t *testing.T) string {
	t.Helper()
	host := "0.0.0.0"
	if dockerDesktop(t) {
		host = "127.0.0.1"
	}
	return freeAddress(t, host)
}

func freeAddress(t *testing.T, host string) string {
	t.Helper()
	ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

func startBot(t *testing.T, cfg config.Config) bot {
	t.Helper()
	logs := &claudetest.SyncBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ctx, cancel := context.WithCancel(context.Background())
	exited := make(chan struct{})
	var serveErr error
	go func() {
		defer close(exited)
		serveErr = app.Serve(ctx, cfg, log, "forgejo-claude/integration")
	}()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			select {
			case <-exited:
			case <-time.After(time.Minute):
				t.Error("the bot did not stop within a minute of the shutdown signal")
				return
			}
			if serveErr != nil {
				t.Errorf("serve: %v", serveErr)
			}
		})
	}
	t.Cleanup(stop)
	healthz := "http://" + cfg.OpsListen + "/healthz"
	deadline := time.Now().Add(20 * time.Second)
	for {
		select {
		case <-exited:
			t.Fatalf("the bot exited at startup; its logs:\n%s", logs)
		default:
		}
		if resp, err := http.Get(healthz); err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return bot{addr: cfg.WebhookListen, logs: logs, stop: stop}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the bot did not serve /healthz within 20s:\n%s", logs)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func pause(ctx context.Context, d time.Duration) {
	select {
	case <-time.After(d):
	case <-ctx.Done():
	}
}

func turns(t testing.TB, body []byte) int {
	var request struct {
		Messages []json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		t.Errorf("request is not JSON: %v", err)
	}
	return (len(request.Messages) + 1) / 2
}

func fakeClaude(t *testing.T) *claudetest.Server {
	t.Helper()
	return claudetest.NewResponder(t, func(ctx context.Context, r claudetest.Request) claudetest.Reply {
		pause(ctx, turnTime)
		turn := turns(t, r.Body)
		if unit, ok := reviewer(r.Body); ok {
			return claudetest.SSE(reviewerTurn(unit, turn))
		}
		return claudetest.SSE(synthesisTurn(turn))
	})
}

const (
	inlineText = "Every generated file repeats this value; generate the helpers once with `go generate -run <pkg> @latest` instead of committing 40 copies, cc @alice."
	finding    = `{"severity":"medium","file":"internal/alpha/alpha1.go","line":7,"end_line":120,"comment":"` + inlineText + `"}`
	request    = "Drop the 40 generated files from the commit and generate them in the build; see #1."
)

func reviewerTurn(unit string, turn int) string {
	container := "container_it_" + unit
	if turn == 1 {
		return claudetest.Message("msg_"+unit+"_1", model, claudetest.Usage{Input: 4000, Output: 300, CacheWrite: 3000}).
			ServerToolUse("srvtoolu_unpack_"+unit, "mkdir -p /repo && tar -xzf /files/input/*/forgejo-claude-*-archive.tar.gz -C /repo --strip-components=1").
			BashResult("srvtoolu_unpack_"+unit, "").
			ToolUse("toolu_progress_"+unit, "report_progress", `{"step":"Checking `+unit+`"}`).
			Container(container).
			Stop("tool_use")
	}
	return claudetest.Message("msg_"+unit+"_2", model, claudetest.Usage{Input: 500, Output: 400, CacheRead: 7000}).
		ServerToolUse("srvtoolu_grep_"+unit, "grep -n 'value7 ' /repo/internal/alpha/alpha1.go").
		BashResult("srvtoolu_grep_"+unit, "7:var value7 = 7\n").
		Text(`{"findings":[` + finding + `]}`).
		Container(container).
		Stop("end_turn")
}

func synthesisTurn(turn int) string {
	if turn == 1 {
		return claudetest.Message("msg_synthesis_1", model, claudetest.Usage{Input: 6000, Output: 500, CacheWrite: 5000}).
			ServerToolUse("srvtoolu_verify", "grep -c '^var ' /repo/internal/alpha/alpha1.go").
			BashResult("srvtoolu_verify", "249\n").
			ToolUse("toolu_progress_synthesis", "report_progress", `{"step":"Re-verifying the reviewers' findings"}`).
			Container("container_it_1_of_3_correctness").
			Stop("tool_use")
	}
	return claudetest.Message("msg_synthesis_2", model, claudetest.Usage{Input: 800, Output: 600, CacheRead: 11000}).
		Text(`{"requests":["` + request + `"],"findings":[` + finding + `],"unverified":[]}`).
		Container("container_it_1_of_3_correctness").
		Stop("end_turn")
}

func generatedFiles() (map[string]string, int) {
	files := map[string]string{}
	lines := 0
	for _, dir := range []string{"cmd/tool", "internal/alpha", "internal/beta", "internal/gamma", "internal/delta", "pkg/epsilon", "pkg/zeta", "web/eta"} {
		name := path.Base(dir)
		for i := 1; i <= filesPerDir; i++ {
			var b strings.Builder
			fmt.Fprintf(&b, "package %s\n", name)
			for n := 2; n <= linesPerFile; n++ {
				fmt.Fprintf(&b, "var value%d = %d\n", n, n*i)
			}
			files[fmt.Sprintf("%s/%s%d.go", dir, name, i)] = b.String()
			lines += linesPerFile
		}
	}
	return files, lines
}

type version struct {
	at   time.Duration
	body string
}

type outcome struct {
	firstSeen time.Duration
	versions  []version
	thread    []comment
	reviews   []review
}

func commentIDs(comments []comment) []int64 {
	ids := make([]int64, len(comments))
	for i, c := range comments {
		ids[i] = c.ID
	}
	return ids
}

func finished(body string) bool {
	return strings.HasPrefix(body, "✅ ") || strings.HasPrefix(body, "❌ ")
}

func watchJob(t *testing.T, alice api, repo repository, issue int64, started time.Time) outcome {
	t.Helper()
	var o outcome
	var posted []int64
	for {
		thread, err := alice.comments(repo, issue)
		if err != nil {
			t.Fatal(err)
		}
		var mine []comment
		for _, c := range thread {
			if c.User.Login == botLogin {
				mine = append(mine, c)
			}
		}
		ids := commentIDs(mine)
		if len(ids) > 1 || len(ids) < len(posted) || !slices.Equal(ids[:len(posted)], posted) {
			t.Fatalf("the bot's comments went from %v to %v, want only the progress comment, never removed or replaced", posted, ids)
		}
		posted = ids
		if len(mine) > 0 {
			if o.versions == nil {
				o.firstSeen = time.Since(started)
			}
			if body := mine[0].Body; len(o.versions) == 0 || o.versions[len(o.versions)-1].body != body {
				o.versions = append(o.versions, version{at: time.Since(started), body: body})
			}
			reviews, err := alice.reviews(repo, issue)
			if err != nil {
				t.Fatal(err)
			}
			if finished(mine[0].Body) && len(reviews) > 0 {
				o.thread, o.reviews = thread, reviews
				return o
			}
		}
		if time.Since(started) > jobDeadline {
			t.Fatalf("the job did not finish within %v; progress versions: %+v", jobDeadline, o.versions)
		}
		time.Sleep(pollInterval)
	}
}

func waitForLog(t *testing.T, logs *claudetest.SyncBuffer, fragments ...string) string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if line := findLine(logs, fragments...); line != "" {
			return line
		}
		if time.Now().After(deadline) {
			t.Fatalf("no log line with %q:\n%s", fragments, logs)
		}
		time.Sleep(pollInterval)
	}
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

func TestReviewsALargePullRequestOnAnOrganizationWebhook(t *testing.T) {
	requireDocker(t)
	forge := startForgejo(t)
	admin := forge.createAdmin(t)
	for _, login := range []string{botLogin, requester, outsider, reader} {
		admin.createUser(login)
	}
	botToken := forge.createToken(t, botLogin, "public-only", "write:issue", "write:repository", "read:user")
	alice := forge.withToken(t, forge.createToken(t, requester, "all"))
	bob := forge.withToken(t, forge.createToken(t, outsider, "all"))
	carol := forge.withToken(t, forge.createToken(t, reader, "all"))

	alice.createOrganization(organization)
	public := alice.createRepository(organization, "pub", false)
	private := alice.createRepository(organization, "secret", true)
	personal := alice.createRepository("", "personal", false)
	alice.addCollaborator(public, reader, "read")
	files, lines := generatedFiles()
	alice.commitFiles(public, "generated-helpers", files)
	pr := alice.openPull(public, "generated-helpers", "Add generated helpers")
	alice.commitOnMain(public, "NOTICE.md", "Main moved on after the pull request was opened.\n")
	if status := alice.status(http.MethodGet, "/repos/"+public.FullName+"/collaborators/"+botLogin); status != http.StatusNotFound {
		t.Fatalf("collaborator check for the bot = %d, want 404: the bot must not be a collaborator", status)
	}
	if status := forge.withToken(t, botToken).status(http.MethodGet, "/repos/"+private.FullName); status != http.StatusNotFound {
		t.Fatalf("the bot's token reads the private repository: status %d", status)
	}

	claude := fakeClaude(t)
	cfg := config.Default()
	cfg.ForgejoURL = forge.url
	cfg.BotToken = botToken
	cfg.WebhookSecret = randomHex(t, 32)
	cfg.AnthropicAPIKey = anthropicKey
	cfg.AnthropicURL = claude.URL
	cfg.WebhookListen = listenAddress(t)
	cfg.OpsListen = freeAddress(t, "127.0.0.1")
	cfg.ProgressInterval = time.Second
	cfg.ShutdownTimeout = 10 * time.Second
	cfg.Memory = fstest.MapFS{"review.md": {Data: []byte("Generated code belongs in the build, not in commits.\n")}}
	running := startBot(t, cfg)
	_, port, _ := net.SplitHostPort(running.addr)
	hook := "http://host.docker.internal:" + port + "/webhook"
	alice.addWebhook("/orgs/"+organization+"/hooks", hook, cfg.WebhookSecret)
	alice.addWebhook("/repos/"+personal.FullName+"/hooks", hook, randomHex(t, 32))

	personalIssue := alice.openIssue(personal, "Personal question")
	personalTrigger := alice.postComment(personal, personalIssue, "@claude help")
	waitForLog(t, running.logs, `"msg":"webhook rejected"`, `"reason":"invalid signature"`)

	privateIssue := alice.openIssue(private, "Private question")
	privateTrigger := alice.postComment(private, privateIssue, "@claude review")
	waitForLog(t, running.logs, `"msg":"webhook ignored"`, `"reason":"private"`, `"repo":"`+private.FullName+`"`, fmt.Sprintf(`"comment":%d`, privateTrigger.ID))

	question := alice.openIssue(public, "Who may ask the bot?")
	deniedOutsider := bob.postComment(public, question, "@claude help")
	waitForLog(t, running.logs, `"msg":"dispatch denied"`, `"user":"`+outsider+`"`, `"reason":"no write access"`)
	deniedReader := carol.postComment(public, question, "@claude help")
	waitForLog(t, running.logs, `"msg":"dispatch denied"`, `"user":"`+reader+`"`, `"reason":"no write access"`)
	helped := alice.postComment(public, question, "@claude help")
	waitForLog(t, running.logs, `"msg":"help replied"`, `"user":"`+requester+`"`)

	started := time.Now()
	trigger := alice.postComment(public, pr.Number, "@claude review")
	job := watchJob(t, alice, public, pr.Number, started)
	waitForLog(t, running.logs, `"msg":"job finished"`, `"outcome":"completed"`)
	waitForLog(t, running.logs, `"msg":"dispatch queued"`, `"user":"`+requester+`"`)
	running.stop()

	if job.firstSeen > firstComment {
		t.Errorf("the progress comment appeared after %v, want within %v", job.firstSeen, firstComment)
	}
	t.Logf("the progress comment appeared %v after the trigger", job.firstSeen)
	checkProgress(t, job.versions, lines)
	checkThread(t, alice, public, pr.Number, trigger, job)
	checkReview(t, alice, public, alice.pullRequest(public, pr.Number), job)
	checkUploadsDeleted(t, claude)
	checkIgnored(t, alice, private, privateIssue, privateTrigger, claude, "Private question")
	checkIgnored(t, alice, personal, personalIssue, personalTrigger, claude, "Personal question")
	checkAuthorization(t, alice, public, question, deniedOutsider, deniedReader, helped)
	for name, value := range map[string]string{"bot token": botToken, "webhook secret": cfg.WebhookSecret, "Anthropic API key": anthropicKey, "comment body": "@claude review"} {
		if strings.Contains(running.logs.String(), value) {
			t.Errorf("the logs leak the %s", name)
		}
	}
}

func checkAuthorization(t *testing.T, alice api, repo repository, issue int64, deniedOutsider, deniedReader, helped comment) {
	t.Helper()
	thread, err := alice.comments(repo, issue)
	if err != nil {
		t.Fatal(err)
	}
	if len(thread) != 4 || thread[0].ID != deniedOutsider.ID || thread[1].ID != deniedReader.ID || thread[2].ID != helped.ID || thread[3].User.Login != botLogin || !strings.HasPrefix(thread[3].Body, "@"+requester+"\n\n") {
		t.Fatalf("thread = %+v, want the outsider's, the read collaborator's and the requester's comments and one help reply to the requester", thread)
	}
	for _, c := range []comment{deniedOutsider, deniedReader, helped} {
		if reactions := alice.reactions(repo, c.ID); len(reactions) != 0 {
			t.Fatalf("reactions on comment %d by %s: %+v, want none", c.ID, c.User.Login, reactions)
		}
	}
}

func checkProgress(t *testing.T, versions []version, lines int) {
	t.Helper()
	if len(versions) < 3 {
		t.Fatalf("observed %d versions of the progress comment, want at least 3 (posted, edited with steps, final): %+v", len(versions), versions)
	}
	if first := versions[0].body; !strings.HasPrefix(first, "⏳ Working on `review` for @"+requester+"\n\n") {
		t.Fatalf("first progress version = %q", first)
	}
	running := slices.IndexFunc(versions[1:len(versions)-1], func(v version) bool {
		return strings.HasPrefix(v.body, "⏳ Working on `review`") && strings.Contains(v.body, " review of shard ")
	})
	if running < 0 {
		t.Fatalf("no intermediate progress version shows a running reviewer: %+v", versions)
	}
	final := versions[len(versions)-1].body
	if !strings.HasPrefix(final, "✅ Completed in ") || !strings.Contains(final, "\n\n<details><summary>Log · ") || !strings.Contains(final, "\n</details>\n\n<sub>"+model+" · ") {
		t.Fatalf("final progress comment =\n%s\nwant ✅ with a collapsed log and the usage footer", final)
	}
	if !strings.HasSuffix(final, " · 3 shards · 12 reviewers</sub>") || !strings.Contains(final, " · container ~") {
		t.Fatalf("final footer lacks the shard and reviewer counts or the container estimate:\n%s", final)
	}
	got := steps(final)
	want := []string{"Queued", "Reading thread", "Fetching archive"}
	if len(got) != 3+1+12+1 || !slices.Equal(got[:3], want) || !strings.HasPrefix(got[3], "Uploading 4 files (") || got[len(got)-1] != "Synthesizing" {
		t.Fatalf("final steps = %q, want %q, the upload, 3 shards x 4 lenses and the synthesis (%d changed lines)", got, want, lines)
	}
	for i, step := range got[4:16] {
		if prefix := fmt.Sprintf("%s review of shard %d/3: ", lensTitles[i%4], i/4+1); !strings.HasPrefix(step, prefix) {
			t.Fatalf("step %q, want %q", step, prefix)
		}
	}
	t.Logf("progress comment: %d versions over %v; final:\n%s", len(versions), versions[len(versions)-1].at, final)
}

func checkThread(t *testing.T, alice api, repo repository, number int64, trigger comment, job outcome) {
	t.Helper()
	thread := job.thread
	if len(thread) != 2 || thread[0].ID != trigger.ID || thread[1].User.Login != botLogin {
		t.Fatalf("thread = %+v, want exactly the trigger and the bot's progress comment", thread)
	}
	if thread[1].ID != trigger.ID+1 {
		t.Fatalf("the progress comment has id %d after the trigger's %d: Forgejo stored another comment in between, so the bot posted and removed one", thread[1].ID, trigger.ID)
	}
	var progress comment
	alice.must(http.MethodGet, fmt.Sprintf("/repos/%s/issues/comments/%d", repo.FullName, thread[1].ID), nil, &progress)
	if progress.Body != job.versions[len(job.versions)-1].body {
		t.Fatalf("the progress comment changed after it was finalized: %q", progress.Body)
	}
	after, err := alice.comments(repo, number)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(commentIDs(after), commentIDs(thread)) {
		t.Fatalf("thread after shutdown = %+v, want the same two comments: none deleted, none added", after)
	}
	if reactions := alice.reactions(repo, trigger.ID); len(reactions) != 0 {
		t.Fatalf("reactions left on the trigger comment: %+v", reactions)
	}
}

func checkReview(t *testing.T, alice api, repo repository, pr pullRequest, job outcome) {
	t.Helper()
	if pr.MergeBase == pr.Base.SHA {
		t.Fatalf("pull request %+v: main did not move past the merge base, so no base archive was due", pr)
	}
	reviews, err := alice.reviews(repo, pr.Number)
	if err != nil {
		t.Fatal(err)
	}
	if len(reviews) != 1 || len(job.reviews) != 1 || job.reviews[0].ID != reviews[0].ID {
		t.Fatalf("reviews = %+v, want exactly the bot's review, never removed or replaced", reviews)
	}
	got := reviews[0]
	wantBody := "@" + requester + "\n\n- Drop the 40 generated files from the commit and generate them in the build; see #\u200b1."
	if got.User.Login != botLogin || got.State != "COMMENT" || got.CommitID != pr.Head.SHA || got.Body != wantBody || got.CommentsCount != 1 {
		t.Fatalf("review = %+v, want a COMMENT review by %s of %s with body %q and one inline comment", got, botLogin, pr.Head.SHA, wantBody)
	}
	inline := alice.reviewComments(repo, pr.Number, got.ID)
	wantInline := strings.Replace(inlineText, ", cc @alice", ", cc @\u200balice", 1)
	if len(inline) != 1 || inline[0].Path != "internal/alpha/alpha1.go" || inline[0].Position != 7 || inline[0].ExtraLines != 49 || inline[0].Body != wantInline || inline[0].User.Login != botLogin {
		t.Fatalf("inline comments = %+v, want one on internal/alpha/alpha1.go lines 7-56, the most Forgejo takes, reading %q", inline, wantInline)
	}
}

func checkUploadsDeleted(t *testing.T, claude *claudetest.Server) {
	t.Helper()
	uploads := claude.Uploads()
	var kinds, ids []string
	for _, up := range uploads {
		m := claudetest.UploadName.FindStringSubmatch(up.Name)
		if up.Status != http.StatusOK || !up.Chunked || m == nil {
			t.Fatalf("upload %q: status %d, streamed %v", up.Name, up.Status, up.Chunked)
		}
		kinds = append(kinds, m[2])
		ids = append(ids, up.ID)
	}
	slices.Sort(kinds)
	if !slices.Equal(kinds, []string{"archive.tar.gz", "base.tar.gz", "diff.patch", "memory.tar.gz"}) {
		t.Fatalf("uploaded %q, want the archive, the base branch archive, the diff and the memory", kinds)
	}
	deleted := claude.Deleted()
	for _, id := range ids {
		if !slices.Contains(deleted, id) {
			t.Fatalf("upload %s was never deleted (deleted %q)", id, deleted)
		}
	}
	if stored := claude.Stored(); len(stored) != 0 {
		t.Fatalf("files left in the Files API: %q", stored)
	}
	reviewers := map[string]bool{}
	for _, r := range claude.Requests() {
		if unit, ok := reviewer(r.Body); ok {
			reviewers[unit] = true
		}
	}
	if len(reviewers) != 12 || !reviewers["3_of_3_tests"] {
		t.Fatalf("reviewer conversations = %v, want 3 shards x 4 lenses", reviewers)
	}
}

func checkIgnored(t *testing.T, alice api, repo repository, issue int64, trigger comment, claude *claudetest.Server, title string) {
	t.Helper()
	thread, err := alice.comments(repo, issue)
	if err != nil {
		t.Fatal(err)
	}
	if len(thread) != 1 || thread[0].ID != trigger.ID {
		t.Fatalf("%s thread = %+v, want only the trigger", repo.FullName, thread)
	}
	if reactions := alice.reactions(repo, trigger.ID); len(reactions) != 0 {
		t.Fatalf("the bot reacted in %s: %+v", repo.FullName, reactions)
	}
	for _, r := range claude.Requests() {
		if bytes.Contains(r.Body, []byte(title)) {
			t.Fatalf("the issue %q of %s reached Claude", title, repo.FullName)
		}
	}
}
