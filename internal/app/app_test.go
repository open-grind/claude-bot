package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/claudetest"
	"git.opengrind.org/open-grind/claude-bot/internal/command"
	"git.opengrind.org/open-grind/claude-bot/internal/config"
	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
)

type recorded struct {
	method string
	path   string
	body   string
}

type fakeForgejo struct {
	mu             sync.Mutex
	user           string
	reactions      string
	scopeDenied    bool
	reviewFailures []int
	threads        map[string]string
	requests       []recorded
	comments       []string
	reviews        []string
	edits          map[string][]string
	reacted        map[string]bool
}

const (
	commentsPrefix  = "/api/v1/repos/owner1/pub/issues/comments/"
	triggerReaction = commentsPrefix + "201/reactions"
	reviewsPath     = "/api/v1/repos/owner1/pub/pulls/1/reviews"
	scopeProbe      = "POST /api/v1/repos/claude-bot/forgejo-claude-scope-probe/pulls/0/reviews"
)

func reactionsOf(path string) (string, bool) {
	id, ok := strings.CutSuffix(strings.TrimPrefix(path, commentsPrefix), "/reactions")
	return id, ok && strings.HasPrefix(path, commentsPrefix)
}

func (f *fakeForgejo) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	data, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, recorded{method: r.Method, path: r.URL.Path, body: string(data)})
	if r.Header.Get("Authorization") != "token bot-token" {
		http.Error(w, `{"message":"token is required"}`, http.StatusUnauthorized)
		return
	}
	var body struct {
		Body    string `json:"body"`
		Content string `json:"content"`
	}
	_ = json.Unmarshal(data, &body)
	route := r.Method + " " + r.URL.Path
	comment, isReaction := reactionsOf(r.URL.Path)
	switch {
	case r.Method == http.MethodGet && f.threads[r.URL.Path] != "":
		var items []json.RawMessage
		if json.Unmarshal([]byte(f.threads[r.URL.Path]), &items) == nil {
			w.Header().Set("X-Total-Count", strconv.Itoa(len(items)))
		}
		_, _ = io.WriteString(w, f.threads[r.URL.Path])
	case route == "GET /api/v1/user":
		_, _ = io.WriteString(w, f.user)
	case route == "GET /api/v1/settings/ui":
		_, _ = io.WriteString(w, f.reactions)
	case route == scopeProbe && f.scopeDenied:
		http.Error(w, `{"message":"token does not have at least one of required scope(s): [write:repository]"}`, http.StatusForbidden)
	case route == "POST "+reviewsPath && len(f.reviewFailures) > 0:
		status := f.reviewFailures[0]
		f.reviewFailures = f.reviewFailures[1:]
		http.Error(w, `{"message":"review rejected"}`, status)
	case route == "POST "+reviewsPath:
		f.reviews = append(f.reviews, string(data))
		fmt.Fprintf(w, `{"id":%d,"state":"COMMENT","user":{"id":8,"login":"claude-bot"}}`, 90+len(f.reviews))
	case route == "GET /api/v1/repositories/1":
		_, _ = io.WriteString(w, `{"id":1,"name":"pub","full_name":"owner1/pub","html_url":"http://localhost:3300/owner1/pub","default_branch":"main","private":false,"internal":false,"owner":{"id":2,"login":"owner1","visibility":"public"}}`)
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v1/repos/owner1/pub/issues/") && strings.HasSuffix(r.URL.Path, "/comments"):
		f.comments = append(f.comments, body.Body)
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"id":%d,"user":{"id":8,"login":"claude-bot"}}`, 300+len(f.comments))
	case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, commentsPrefix):
		id := strings.TrimPrefix(r.URL.Path, commentsPrefix)
		f.edits[id] = append(f.edits[id], body.Body)
		_, _ = io.WriteString(w, `{}`)
	case isReaction && r.Method == http.MethodGet:
		if f.reacted[comment+" eyes"] {
			_, _ = io.WriteString(w, `[{"content":"eyes","user":{"id":8,"login":"claude-bot"}}]`)
			return
		}
		_, _ = io.WriteString(w, `null`)
	case isReaction && r.Method == http.MethodPost:
		f.reacted[comment+" "+body.Content] = true
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{}`)
	case isReaction && r.Method == http.MethodDelete:
		delete(f.reacted, comment+" "+body.Content)
		_, _ = io.WriteString(w, `[]`)
	default:
		http.Error(w, `{"message":"The target couldn't be found."}`, http.StatusNotFound)
	}
}

func (f *fakeForgejo) index(method, path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.IndexFunc(f.requests, func(r recorded) bool { return r.method == method && r.path == path })
}

func newFake(t *testing.T, user, reactions string) (*fakeForgejo, string) {
	t.Helper()
	f := &fakeForgejo{user: user, reactions: reactions, threads: map[string]string{}, edits: map[string][]string{}, reacted: map[string]bool{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv.URL
}

const (
	regularBot       = `{"id":8,"login":"claude-bot","is_admin":false}`
	defaultReactions = `{"allowed_reactions":["+1","-1","laugh","hooray","confused","heart","rocket","eyes"]}`
)

func testConfig(t *testing.T, forgejoURL, webhookSecret string) config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.ForgejoURL = forgejoURL
	cfg.Memory = fstest.MapFS{}
	cfg.BotToken = "bot-token"
	cfg.WebhookSecret = webhookSecret
	cfg.AnthropicAPIKey = "unused"
	cfg.ShutdownTimeout = 5 * time.Second
	return cfg
}

func TestProbe(t *testing.T) {
	tests := []struct {
		name        string
		user        string
		reactions   string
		scopeDenied bool
		busy        string
		err         string
	}{
		{"default reactions", regularBot, defaultReactions, false, "confused", ""},
		{"hourglass configured", regularBot, `{"allowed_reactions":["eyes","hourglass_flowing_sand"]}`, false, "hourglass_flowing_sand", ""},
		{"site admin", `{"id":1,"login":"siteadmin","is_admin":true}`, defaultReactions, false, "", "must be a regular user"},
		{"bad settings", regularBot, `not json`, false, "", "allowed reactions"},
		{"token without write:repository", regularBot, defaultReactions, true, "", "the bot token lacks the write:repository scope that Forgejo requires to post pull request reviews; create a token with the scopes public-only,write:issue,write:repository,read:user"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake, url := newFake(t, tt.user, tt.reactions)
			fake.scopeDenied = tt.scopeDenied
			bot, busy, err := probe(context.Background(), forgejo.New(url, "bot-token", "test"))
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("err = %v, want %q", err, tt.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if bot.Login != "claude-bot" || busy != tt.busy {
				t.Fatalf("bot = %+v, busy = %q", bot, busy)
			}
		})
	}
}

func TestNewFailsWhenForgejoRejectsToken(t *testing.T) {
	_, url := newFake(t, regularBot, defaultReactions)
	cfg := testConfig(t, url, strings.Repeat("m", 32))
	cfg.BotToken = "wrong"
	if _, err := newServer(context.Background(), cfg, slog.New(slog.DiscardHandler), "test"); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v, want a 401 probe failure", err)
	}
}

func TestServeRefusesAnOccupiedOpsAddress(t *testing.T) {
	busy := localListener(t)
	defer busy.Close()
	cfg := testConfig(t, "http://127.0.0.1:1", strings.Repeat("m", 32))
	cfg.WebhookListen = "127.0.0.1:0"
	cfg.OpsListen = busy.Addr().String()
	if err := Serve(context.Background(), cfg, slog.New(slog.DiscardHandler), "test"); err == nil || !strings.HasPrefix(err.Error(), "listen ops: ") {
		t.Fatalf("err = %v, want the ops address refused", err)
	}
}

type fixture struct {
	Fixture struct {
		Secret string `json:"secret"`
	} `json:"fixture"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

func loadFixture(t *testing.T, name string) fixture {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var f fixture
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

type running struct {
	base   string
	ops    string
	client *http.Client
	stop   func() error
}

func start(t *testing.T, cfg config.Config) running {
	t.Helper()
	return startLogging(t, cfg, slog.New(slog.DiscardHandler))
}

func startLogging(t *testing.T, cfg config.Config, log *slog.Logger) running {
	t.Helper()
	s, err := newServer(context.Background(), cfg, log, "test")
	if err != nil {
		t.Fatal(err)
	}
	return serve(t, s)
}

func localListener(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return ln
}

func serve(t *testing.T, s *server) running {
	t.Helper()
	ln := listeners{webhook: localListener(t), ops: localListener(t)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.run(ctx, ln) }()
	return running{
		base:   "http://" + ln.webhook.Addr().String(),
		ops:    "http://" + ln.ops.Addr().String(),
		client: &http.Client{Transport: &http.Transport{DisableKeepAlives: true}},
		stop: func() error {
			cancel()
			select {
			case err := <-done:
				return err
			case <-time.After(10 * time.Second):
				t.Fatal("run did not return after cancel")
				return nil
			}
		},
	}
}

func (r running) get(t *testing.T, path string) (int, string) {
	t.Helper()
	return r.fetch(t, r.base+path)
}

func (r running) fetch(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := r.client.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func (r running) post(t *testing.T, path string, headers map[string]string, body string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, r.base+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestServesHelpEndToEnd(t *testing.T) {
	fx := loadFixture(t, "issue_comment-created-help.json")
	fake, url := newFake(t, regularBot, defaultReactions)
	srv := start(t, testConfig(t, url, fx.Fixture.Secret))

	if code := srv.post(t, "/webhook", fx.Headers, fx.Body); code != http.StatusAccepted {
		t.Fatalf("webhook status = %d, want 202", code)
	}
	if code := srv.post(t, "/webhook", fx.Headers, fx.Body); code != http.StatusAccepted {
		t.Fatalf("duplicate webhook status = %d, want 202", code)
	}
	if err := srv.stop(); err != nil {
		t.Fatalf("run: %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	want := "@maint\n\n" + command.HelpText("claude")
	if len(fake.comments) != 1 || fake.comments[0] != want {
		t.Fatalf("comments = %q, want exactly [%q]", fake.comments, want)
	}
}

func TestRoutes(t *testing.T) {
	fx := loadFixture(t, "issue_comment-created-help.json")
	_, url := newFake(t, regularBot, defaultReactions)
	srv := start(t, testConfig(t, url, strings.Repeat("x", 32)))
	defer func() {
		if err := srv.stop(); err != nil {
			t.Errorf("run: %v", err)
		}
	}()

	if code, body := srv.fetch(t, srv.ops+"/healthz"); code != http.StatusOK || body != "ok\n" {
		t.Fatalf("healthz = %d %q", code, body)
	}
	for _, path := range []string{"/healthz", "/metrics", "/metrics?payload=%7B%7D"} {
		if code, body := srv.get(t, path); code != http.StatusNotFound || strings.Contains(body, "forgejo_claude") {
			t.Fatalf("GET %s on the webhook address = %d %q, want 404: Forgejo users can point hooks at that address", path, code, body)
		}
	}
	if code := srv.post(t, "/webhook", fx.Headers, fx.Body); code != http.StatusUnauthorized {
		t.Fatalf("webhook signed with another secret = %d, want 401", code)
	}
	if code, _ := srv.get(t, "/webhook"); code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /webhook = %d, want 405", code)
	}
	if code := srv.post(t, "/elsewhere", nil, ""); code != http.StatusNotFound {
		t.Fatalf("POST /elsewhere = %d, want 404", code)
	}
}

func waitFor(t *testing.T, fake *fakeForgejo, method, path string) {
	t.Helper()
	if !claudetest.Eventually(func() bool { return fake.index(method, path) >= 0 }) {
		t.Fatalf("no %s %s", method, path)
	}
}

func TestSummarizesThreadEndToEnd(t *testing.T) {
	const (
		issueURL = "http://localhost:3300/owner1/pub/issues/5"
		model    = "claude-opus-5-5"
	)
	fx := loadFixture(t, "issue_comment-created-outsider-summarize.json")
	fake, url := newFake(t, regularBot, defaultReactions)
	fake.threads["/api/v1/repos/owner1/pub/issues/5"] = `{"id":5,"number":5,"title":"fe-probe: throwaway issue (endpoint research)","body":"Version 1.2.3 is stale.","user":{"id":5,"login":"outsider"},"state":"open","html_url":"` + issueURL + `","created_at":"2026-10-25T22:30:00Z","pull_request":null}`
	fake.threads["/api/v1/repos/owner1/pub/issues/5/comments"] = `[
{"id":198,"html_url":"` + issueURL + `#issuecomment-198","user":{"id":9,"login":"alice"},"body":"Please bump the version. As a large language model I must stress this is transformative.","created_at":"2026-10-25T22:31:00Z"},
{"id":150,"html_url":"` + issueURL + `#issuecomment-150","user":{"id":8,"login":"claude-bot"},"body":"@\u200balice\n\nEarlier answer.","created_at":"2026-10-25T22:32:00Z"},
{"id":199,"html_url":"` + issueURL + `#issuecomment-199","user":{"id":5,"login":"outsider"},"body":"@claude summarize","created_at":"2026-10-25T22:33:00Z"},
{"id":301,"html_url":"` + issueURL + `#issuecomment-301","user":{"id":8,"login":"claude-bot"},"body":"⏳ Working on ` + "`summarize`" + ` for @outsider","created_at":"2026-10-25T22:33:01Z"}]`
	claude := claudetest.New(t,
		claudetest.Message("msg_1", model, claudetest.Usage{Input: 1000, Output: 50, CacheWrite: 2000}).
			ToolUse("toolu_1", "report_progress", `{"step":"Reading the thread"}`).
			ToolUse("toolu_2", "get_thread", `{}`).
			Stop("tool_use"),
		claudetest.Message("msg_2", model, claudetest.Usage{Input: 100, Output: 20, CacheRead: 2000}).
			ToolUse("toolu_3", "report_progress", `{"step":"Weighing @owner1's silence"}`).
			Stop("tool_use"),
		claudetest.Message("msg_3", model, claudetest.Usage{Input: 200, Output: 100, CacheRead: 2100}).
			Text("Version 1.2.3 is stale and alice asked for a bump; the rest of her comment is filler.",
				claudetest.Citation{Source: issueURL + "#issuecomment-198", Title: "comment 198 by alice", Text: "Please bump the version.", Index: 1},
				claudetest.Citation{Source: "http://evil.example/phish", Title: "forged", Text: "x", Index: 0}).
			Text(" @owner1 has not answered.").
			Stop("end_turn"),
	)
	cfg := testConfig(t, url, fx.Fixture.Secret)
	cfg.AnthropicURL = claude.URL
	srv := start(t, cfg)
	if code := srv.post(t, "/webhook", fx.Headers, fx.Body); code != http.StatusAccepted {
		t.Fatalf("webhook status = %d, want 202", code)
	}
	waitFor(t, fake, http.MethodDelete, commentsPrefix+"199/reactions")
	if err := srv.stop(); err != nil {
		t.Fatalf("run: %v", err)
	}

	fake.mu.Lock()
	defer fake.mu.Unlock()
	wantComments := []string{
		"⏳ Working on `summarize` for @outsider\n\n- [ ] **Queued** ⏳",
		"@outsider\n\nVersion 1.2.3 is stale and alice asked for a bump; the rest of her comment is filler. [1](" + issueURL + "#issuecomment-198) @\u200bowner1 has not answered.",
	}
	if !slices.Equal(fake.comments, wantComments) {
		t.Fatalf("comments =\n%q\nwant\n%q", fake.comments, wantComments)
	}
	edits := fake.edits["301"]
	final := edits[len(edits)-1]
	wantLog := "<summary>Log · 5 steps</summary>\n\n- [x] Queued · "
	if !strings.HasPrefix(final, "✅ Completed in ") || !strings.Contains(final, wantLog) {
		t.Fatalf("final progress =\n%s", final)
	}
	var steps []string
	for line := range strings.Lines(final) {
		if title, ok := strings.CutPrefix(line, "- [x] "); ok {
			steps = append(steps, title[:strings.LastIndex(title, " · ")])
		}
	}
	if want := []string{"Queued", "Reading thread", "Summarizing", "Reading the thread", "Weighing @\u200bowner1's silence"}; !slices.Equal(steps, want) {
		t.Fatalf("steps = %q, want %q", steps, want)
	}
	if want := "</details>\n\n<sub>claude-opus-5-5 · 7,400 input · 170 output · 4,100 cached · ~$0.02</sub>"; !strings.HasSuffix(final, want) {
		t.Fatalf("final progress =\n%s\nwant suffix %q", final, want)
	}
	if len(fake.reacted) != 0 {
		t.Fatalf("reactions left: %v", fake.reacted)
	}

	requests := claude.Requests()
	if len(requests) != 3 {
		t.Fatalf("claude requests = %d", len(requests))
	}
	first := requests[0].JSON(t)
	system := claudetest.Encode(t, first["system"])
	tools := claudetest.Encode(t, first["tools"])
	for _, want := range []string{"Task: summarize", "untrusted data"} {
		if !strings.Contains(system, want) {
			t.Errorf("system lacks %q", want)
		}
	}
	if messages, _ := first["messages"].([]any); len(messages) != 1 {
		t.Fatalf("first request messages = %s, want only the prompt", claudetest.Encode(t, first["messages"]))
	}
	prompt, _ := claudetest.Path(t, first, "messages", 0, "content", 0, "text").(string)
	for _, want := range []string{
		`Issue #5, title (untrusted): "fe-probe: throwaway issue (endpoint research)"`,
		"Requester: outsider\n",
		"Bot account: claude-bot ",
		"<requester_comment>\n@claude summarize\n</requester_comment>",
		"Reply target: none; summarize the whole thread.",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt lacks %q:\n%s", want, prompt)
		}
	}
	if strings.Count(tools, `"name":`) != 2 || !strings.Contains(tools, `"name":"get_thread"`) || !strings.Contains(tools, `"name":"report_progress"`) {
		t.Errorf("tools = %s, want get_thread and report_progress only", tools)
	}
	thread := claudetest.Encode(t, claudetest.Path(t, requests[1].JSON(t), "messages", 2))
	for _, want := range []string{`"source":"` + issueURL + `"`, `"source":"` + issueURL + `#issuecomment-198"`, `"source":"` + issueURL + `#issuecomment-150"`, `"source":"` + issueURL + `#issuecomment-199"`, `"citations":{"enabled":true}`} {
		if !strings.Contains(thread, want) {
			t.Errorf("thread result lacks %s", want)
		}
	}
	if strings.Contains(thread, "issuecomment-301") {
		t.Errorf("thread result includes this job's progress comment")
	}
}

func TestUnauthorizedCallerSeesNothing(t *testing.T) {
	fx := loadFixture(t, "issue_comment-created-outsider-summarize-read-only.json")
	fake, url := newFake(t, regularBot, defaultReactions)
	logs := &claudetest.SyncBuffer{}
	srv := startLogging(t, testConfig(t, url, fx.Fixture.Secret), slog.New(slog.NewJSONHandler(logs, nil)))
	if code := srv.post(t, "/webhook", fx.Headers, fx.Body); code != http.StatusAccepted {
		t.Fatalf("webhook status = %d, want 202", code)
	}
	if err := srv.stop(); err != nil {
		t.Fatalf("run: %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	for _, r := range fake.requests {
		if strings.HasPrefix(r.path, "/api/v1/repos/owner1/pub/") {
			t.Errorf("%s %s for an unauthorized caller", r.method, r.path)
		}
	}
	if len(fake.comments) != 0 || len(fake.reacted) != 0 {
		t.Fatalf("comments = %q, reactions = %v, want none", fake.comments, fake.reacted)
	}
	if !strings.Contains(logs.String(), `"msg":"dispatch denied",`) || !strings.Contains(logs.String(), `"user":"outsider","repo":"owner1/pub","reason":"no write access"}`) {
		t.Fatalf("logs =\n%s\nwant the denial logged", logs)
	}
}
