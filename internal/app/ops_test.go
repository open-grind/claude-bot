package app

import (
	"bytes"
	"context"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/claudetest"
	"git.opengrind.org/open-grind/claude-bot/internal/dispatch"
	"git.opengrind.org/open-grind/claude-bot/internal/queue"
)

func (r running) scrape(t *testing.T) (string, string) {
	t.Helper()
	resp, err := r.client.Get(r.ops + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body bytes.Buffer
	if _, err := body.ReadFrom(resp.Body); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /metrics = %d", resp.StatusCode)
	}
	return resp.Header.Get("Content-Type"), body.String()
}

func TestMetricsAreServedApartFromTheWebhook(t *testing.T) {
	_, url := newFake(t, regularBot, defaultReactions)
	srv := start(t, testConfig(t, url, strings.Repeat("x", 32)))
	defer func() {
		if err := srv.stop(); err != nil {
			t.Errorf("run: %v", err)
		}
	}()
	contentType, body := srv.scrape(t)
	if contentType != "text/plain; version=0.0.4; charset=utf-8" {
		t.Fatalf("content type = %q", contentType)
	}
	for _, want := range []string{
		"# TYPE forgejo_claude_jobs_total counter\n",
		"\nforgejo_claude_budget_spent_today_usd 0\n",
		"\nforgejo_claude_queue_depth 0\n",
		"\nforgejo_claude_jobs_in_flight 0\n",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics =\n%s\nwant %q", body, want)
		}
	}
	ops := running{base: srv.ops, client: srv.client}
	if code := ops.post(t, "/metrics", nil, ""); code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /metrics = %d, want 405", code)
	}
	if code := ops.post(t, "/webhook", nil, ""); code != http.StatusNotFound {
		t.Fatalf("POST /webhook on the ops address = %d, want 404", code)
	}
}

func TestFullJobLogsNoSecretAndIsCounted(t *testing.T) {
	const anthropicKey = "sk-ant-api03-forgejo-claude-e2e-key-0123456789"
	fx := loadFixture(t, "pull_request_comment-created-review.json")
	fake, url := newFake(t, regularBot, defaultReactions)
	pullThread(fake, archive(t, map[string]string{"internal/greet/greet.go": "package greet\n"}), greetDiff,
		`[{"filename":"internal/greet/greet.go","status":"changed","additions":7,"deletions":1,"changes":8}]`, mainSHA)
	claude := claudetest.NewResponder(t, func(_ context.Context, r claudetest.Request) claudetest.Reply {
		if r.Header.Get("Authorization") != "Bearer "+anthropicKey {
			return claudetest.Error(http.StatusUnauthorized, "authentication_error", "invalid API key")
		}
		return claudetest.SSE(claudetest.Message("msg_1", model, claudetest.Usage{Input: 3000, Output: 200, CacheWrite: 2500, CacheRead: 500}).
			ServerToolUse("srvtoolu_1", "grep -rn TrimSpace /repo").
			BashResult("srvtoolu_1", "/repo/internal/greet/greet.go:7\n").
			Text(`{"requests":[],"findings":[],"unverified":[]}`).
			Container("container_logs").
			Stop("end_turn"))
	})
	cfg := testConfig(t, url, fx.Fixture.Secret)
	cfg.AnthropicURL = claude.URL
	cfg.AnthropicAPIKey = anthropicKey
	cfg.Review.Lenses = nil
	withMemory(t, &cfg)
	logs := &claudetest.SyncBuffer{}
	srv := startLogging(t, cfg, slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if code := srv.post(t, "/webhook", fx.Headers, fx.Body); code != http.StatusAccepted {
		t.Fatalf("webhook status = %d, want 202", code)
	}
	if code := srv.post(t, "/webhook", fx.Headers, fx.Body); code != http.StatusAccepted {
		t.Fatalf("duplicate webhook status = %d, want 202", code)
	}
	other := maps.Clone(fx.Headers)
	other["X-Forgejo-Event"], other["X-Gitea-Event"] = "push", "push"
	if code := srv.post(t, "/webhook", other, fx.Body); code != http.StatusAccepted {
		t.Fatalf("push webhook status = %d, want 202", code)
	}
	if code := srv.post(t, "/webhook", fx.Headers, fx.Body+" "); code != http.StatusUnauthorized {
		t.Fatalf("tampered webhook status = %d, want 401", code)
	}
	waitFor(t, fake, http.MethodDelete, triggerReaction)
	var body string
	if !claudetest.Eventually(func() bool {
		_, body = srv.scrape(t)
		return strings.Contains(body, `forgejo_claude_jobs_total{command="review",outcome="completed"} 1`)
	}) {
		t.Fatalf("metrics never counted the job:\n%s", body)
	}
	for _, want := range []string{
		`forgejo_claude_tokens_total{model="claude-opus-5-5",kind="input"} 3000`,
		`forgejo_claude_tokens_total{model="claude-opus-5-5",kind="cache_read"} 500`,
		"forgejo_claude_cache_hit_ratio 0.0833",
		`forgejo_claude_cost_usd_total{model="container"} 0.004166666666666667`,
		"forgejo_claude_jobs_in_flight 0\n",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics =\n%s\nwant %q", body, want)
		}
	}
	if err := srv.stop(); err != nil {
		t.Fatalf("run: %v", err)
	}
	fake.mu.Lock()
	comments, reviews := len(fake.comments), reviewsPosted(t, fake)
	fake.mu.Unlock()
	if len(reviews) != 1 || reviews[0].Body != "@maint\n\nNo issues found." || reviews[0].Comments != nil {
		t.Fatalf("reviews = %+v, want one that pings the requester and reads \"No issues found.\"", reviews)
	}
	output := logs.String()
	if comments != 1 || !strings.Contains(output, `"msg":"job finished"`) || !strings.Contains(output, `"msg":"claude turn"`) || !strings.Contains(output, `"level":"DEBUG"`) {
		t.Fatalf("comments = %d, logs =\n%s\nwant a whole job logged down to debug", comments, output)
	}
	for name, value := range map[string]string{
		"bot token":           cfg.BotToken,
		"webhook secret":      cfg.WebhookSecret,
		"webhook signature":   fx.Headers["X-Forgejo-Signature"],
		"Anthropic API key":   anthropicKey,
		"Anthropic key stem":  "sk-ant-",
		"memory file content": "Empty names must greet the world.",
		"comment body":        "@claude review",
	} {
		if value == "" {
			t.Fatalf("%s is empty", name)
		}
		if strings.Contains(output, value) {
			t.Errorf("logs leak the %s", name)
		}
	}
}

func TestStopTimeoutCoversEveryShutdownPhase(t *testing.T) {
	for _, shutdown := range []time.Duration{time.Second, 2 * time.Minute, time.Hour} {
		if stop, floor := stopTimeout(shutdown), shutdown+dispatch.CancelGrace+queue.CancelGrace+drainTimeout; stop < floor {
			t.Errorf("stopTimeout(%v) = %v, below every shutdown phase in a row (%v)", shutdown, stop, floor)
		}
	}
	if got := stopTimeout(2 * time.Minute); got != 4*time.Minute+55*time.Second {
		t.Fatalf("stopTimeout(default) = %v, the value the systemd unit's TimeoutStopSec matches", got)
	}
}
