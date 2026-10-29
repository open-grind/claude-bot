package webhook

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"git.opengrind.org/open-grind/claude-bot/internal/dispatch"
	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
	"git.opengrind.org/open-grind/claude-bot/internal/lru"
)

const testSecret = "webhook-test-secret-0123456789abcdef"

func sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

type fixture struct {
	Fixture struct {
		Secret string `json:"secret"`
	} `json:"fixture"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

func load(t *testing.T, name string) fixture {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var f fixture
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f fixture) request(t *testing.T) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader(f.Body))
	for k, v := range f.Headers {
		req.Header.Set(k, v)
	}
	return req
}

func (f fixture) signed(t *testing.T) *http.Request {
	t.Helper()
	req := f.request(t)
	sig := sign(testSecret, []byte(f.Body))
	req.Header.Set("X-Forgejo-Signature", sig)
	req.Header.Set("X-Gitea-Signature", sig)
	return req
}

func signedBody(body, event string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader(body))
	req.Header.Set("X-Forgejo-Event", event)
	req.Header.Set("X-Forgejo-Signature", sign(testSecret, []byte(body)))
	return req
}

func withDelivery(req *http.Request, delivery string) *http.Request {
	req.Header.Set("X-Forgejo-Delivery", delivery)
	req.Header.Set("X-Gitea-Delivery", delivery)
	return req
}

func uuid(n int) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012x", n)
}

type recorder struct {
	mu       sync.Mutex
	requests []dispatch.Request
}

func (r *recorder) Dispatch(req dispatch.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, req)
}

func newHandler(mentionName string) (*Handler, *recorder) {
	rec := &recorder{}
	return New(Options{
		Secret:     testSecret,
		Bot:        forgejo.User{ID: 8, Login: "claude-bot"},
		Mention:    mentionName,
		Seen:       lru.New(64),
		Dispatcher: rec,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	}), rec
}

func serve(h http.Handler, req *http.Request) int {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w.Code
}

func TestFixturesCarryForgejoSignatures(t *testing.T) {
	entries, err := os.ReadDir("testdata")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := strings.TrimSuffix(e.Name(), ".json")
		f := load(t, name)
		want := sign(f.Fixture.Secret, []byte(f.Body))
		got := f.Headers["X-Forgejo-Signature"]
		if strings.HasPrefix(name, "nosecret-") {
			if got != "" {
				t.Errorf("%s: signature %q, want empty", name, got)
			}
			continue
		}
		if got != want || f.Headers["X-Gitea-Signature"] != want {
			t.Errorf("%s: Forgejo signed %q, we compute %q", name, got, want)
		}
	}
}

func TestVerifiesForgejoSignaturesWithTheHookSecret(t *testing.T) {
	entries, err := os.ReadDir("testdata")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := strings.TrimSuffix(e.Name(), ".json")
		if strings.HasPrefix(name, "nosecret-") {
			continue
		}
		f := load(t, name)
		h, _ := newHandler("claude")
		h.opts.Secret = f.Fixture.Secret
		if code := serve(h, f.request(t)); code != http.StatusAccepted {
			t.Errorf("%s: status = %d, want 202 for Forgejo's own signature", name, code)
		}
		h.opts.Secret = testSecret
		if code := serve(h, f.request(t)); code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d with another secret, want 401", name, code)
		}
	}
}

func TestDispatchesLiveCommands(t *testing.T) {
	live := []string{
		"issue_comment-created-help",
		"issue_comment-created-bot-help-reply",
		"issue_comment-created-outsider-summarize",
		"issue_comment-created-reader-ask",
		"pull_request_comment-created-review",
	}
	for _, name := range live {
		f := load(t, name)
		h, rec := newHandler("claude")
		h.opts.Secret = f.Fixture.Secret
		if code := serve(h, f.request(t)); code != http.StatusAccepted {
			t.Errorf("%s: status = %d, want 202", name, code)
		}
		if wantDispatch := name != "issue_comment-created-bot-help-reply"; (len(rec.requests) == 1) != wantDispatch {
			t.Errorf("%s: dispatched %d requests", name, len(rec.requests))
		}
	}
}

func TestLiveCommandsCarryText(t *testing.T) {
	tests := []struct {
		fixture string
		text    string
		login   string
		isPull  bool
	}{
		{"issue_comment-created-help", "help", "maint", false},
		{"issue_comment-created-outsider-summarize", "summarize", "outsider", false},
		{"issue_comment-created-reader-ask", "what does greet.Hello return for an empty name?", "reader", false},
		{"pull_request_comment-created-review", "review", "maint", true},
	}
	for _, tt := range tests {
		t.Run(tt.fixture, func(t *testing.T) {
			h, rec := newHandler("claude")
			serve(h, load(t, tt.fixture).signed(t))
			if len(rec.requests) != 1 {
				t.Fatalf("dispatched %d requests", len(rec.requests))
			}
			got := rec.requests[0]
			if got.Text != tt.text || got.Event.Comment.User.Login != tt.login || got.Event.IsPull != tt.isPull {
				t.Fatalf("request = %+v", got)
			}
		})
	}
}

func TestAcceptsSignedComment(t *testing.T) {
	h, rec := newHandler("claude-bot")
	f := load(t, "issue_comment-created")
	if code := serve(h, f.signed(t)); code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", code)
	}
	if len(rec.requests) != 1 {
		t.Fatalf("dispatched %d requests, want 1", len(rec.requests))
	}
	got := rec.requests[0]
	if got.Delivery != "10e11596-801e-4a89-a4d1-e19682baa5b8" || got.Text != "capture probe: new comment on issue #3 by outsider" {
		t.Fatalf("request = %+v", got)
	}
	e := got.Event
	if e.Repository.ID != 1 || e.Issue.Number != 3 || e.Comment.ID != 29 || e.Comment.User.Login != "outsider" || e.IsPull {
		t.Fatalf("event = %+v", e)
	}
	if e.Repository.Permissions == nil || e.Repository.Permissions.Push || !e.Repository.Permissions.Pull {
		t.Fatalf("permissions = %+v", e.Repository.Permissions)
	}
}

func TestAcceptsPullRequestComments(t *testing.T) {
	tests := []struct {
		fixture string
		login   string
		push    bool
	}{
		{"pull_request_comment-created-same-repo-pr", "maint", true},
		{"pull_request_comment-created-fork-pr", "outsider", false},
		{"pull_request_comment-created-code-comment-reply", "owner1", true},
	}
	for _, tt := range tests {
		t.Run(tt.fixture, func(t *testing.T) {
			h, rec := newHandler("claude-bot")
			if code := serve(h, load(t, tt.fixture).signed(t)); code != http.StatusAccepted {
				t.Fatalf("status = %d", code)
			}
			if len(rec.requests) != 1 {
				t.Fatalf("dispatched %d requests", len(rec.requests))
			}
			e := rec.requests[0].Event
			if !e.IsPull || e.Comment.User.Login != tt.login || e.Repository.Permissions.Push != tt.push {
				t.Fatalf("event = %+v perms = %+v", e, e.Repository.Permissions)
			}
		})
	}
}

func TestRejectsBadSignatures(t *testing.T) {
	f := load(t, "issue_comment-created")
	tests := []struct {
		name string
		req  func() *http.Request
	}{
		{"original fixture secret", func() *http.Request { return f.request(t) }},
		{"missing signature", func() *http.Request {
			req := f.request(t)
			req.Header.Del("X-Forgejo-Signature")
			req.Header.Del("X-Gitea-Signature")
			return req
		}},
		{"hook without secret", func() *http.Request {
			nosecret := load(t, "nosecret-issue_comment-created")
			return nosecret.request(t)
		}},
		{"another secret", func() *http.Request {
			req := f.request(t)
			req.Header.Set("X-Forgejo-Signature", sign(testSecret+"x", []byte(f.Body)))
			return req
		}},
		{"truncated signature", func() *http.Request {
			req := f.signed(t)
			req.Header.Set("X-Forgejo-Signature", req.Header.Get("X-Forgejo-Signature")[:62])
			return req
		}},
		{"tampered body", func() *http.Request {
			req := f.signed(t)
			tampered := strings.Replace(f.Body, `"push": false`, `"push": true`, 1)
			req.Body = io.NopCloser(strings.NewReader(tampered))
			return req
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, rec := newHandler("claude-bot")
			if code := serve(h, tt.req()); code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", code)
			}
			if len(rec.requests) != 0 {
				t.Fatal("dispatched an unauthenticated request")
			}
		})
	}
}

func TestRejectsEverythingWithoutASecret(t *testing.T) {
	h, rec := newHandler("claude-bot")
	h.opts.Secret = ""
	f := load(t, "issue_comment-created")
	req := f.request(t)
	req.Header.Set("X-Forgejo-Signature", sign("", []byte(f.Body)))
	if code := serve(h, req); code != http.StatusUnauthorized || len(rec.requests) != 0 {
		t.Fatalf("status = %d, dispatched = %d, want a body signed with an empty key rejected", code, len(rec.requests))
	}
}

func TestFallsBackToGiteaHeaders(t *testing.T) {
	h, rec := newHandler("claude-bot")
	f := load(t, "issue_comment-created")
	req := f.signed(t)
	for _, name := range []string{"X-Forgejo-Signature", "X-Forgejo-Event", "X-Forgejo-Delivery"} {
		req.Header.Del(name)
	}
	if code := serve(h, req); code != http.StatusAccepted || len(rec.requests) != 1 {
		t.Fatalf("status = %d, dispatched = %d", code, len(rec.requests))
	}
	if rec.requests[0].Delivery != f.Headers["X-Gitea-Delivery"] {
		t.Fatalf("delivery = %q", rec.requests[0].Delivery)
	}
}

func TestForgejoSignatureTakesPrecedence(t *testing.T) {
	h, rec := newHandler("claude-bot")
	req := load(t, "issue_comment-created").signed(t)
	req.Header.Set("X-Gitea-Signature", strings.Repeat("0", 64))
	if code := serve(h, req); code != http.StatusAccepted || len(rec.requests) != 1 {
		t.Fatalf("status = %d, dispatched = %d", code, len(rec.requests))
	}
}

func TestIgnoresNonTriggers(t *testing.T) {
	tests := []struct {
		name    string
		fixture string
		mention string
	}{
		{"private repo", "issue_comment-created-private-repo", "claude-bot"},
		{"bot's own comment", "issue_comment-created-by-bot", "claude-bot"},
		{"bot's own help reply", "issue_comment-created-bot-help-reply", "claude"},
		{"edited", "issue_comment-edited", "claude-bot"},
		{"edited by another user", "issue_comment-edited-by-other-user", "claude-bot"},
		{"deleted", "issue_comment-deleted", "claude-bot"},
		{"review event", "pull_request_review_comment-reviewed-body-only", "claude-bot"},
		{"bot's own review mentioning someone", "pull_request_review_comment-reviewed-by-bot", "maint"},
		{"push event", "push-test-delivery", "claude-bot"},
		{"different mention", "issue_comment-created", "claude"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, rec := newHandler(tt.mention)
			if code := serve(h, load(t, tt.fixture).signed(t)); code != http.StatusAccepted {
				t.Fatalf("status = %d, want 202", code)
			}
			if len(rec.requests) != 0 {
				t.Fatalf("dispatched %+v", rec.requests)
			}
		})
	}
}

func TestIgnoresCommentsWhoseSenderIsNotTheAuthor(t *testing.T) {
	f := load(t, "issue_comment-created")
	var payload map[string]any
	if err := json.Unmarshal([]byte(f.Body), &payload); err != nil {
		t.Fatal(err)
	}
	payload["sender"].(map[string]any)["id"] = 99
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	h, rec := newHandler("claude-bot")
	if code := serve(h, signedBody(string(body), "issue_comment")); code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", code)
	}
	if len(rec.requests) != 0 {
		t.Fatalf("dispatched a comment created by sender 99 on behalf of user 5: %+v", rec.requests)
	}
}

func TestSelfDetectionByIDAndLogin(t *testing.T) {
	f := load(t, "issue_comment-created")
	for _, bot := range []forgejo.User{{ID: 5, Login: "renamed"}, {ID: 99, Login: "Outsider"}} {
		h, rec := newHandler("claude-bot")
		h.opts.Bot = bot
		serve(h, f.signed(t))
		if len(rec.requests) != 0 {
			t.Fatalf("bot %+v: dispatched its own comment", bot)
		}
	}
}

func TestDeduplicatesDeliveriesAndReplays(t *testing.T) {
	h, rec := newHandler("claude-bot")
	original := load(t, "issue_comment-created")
	replay := load(t, "issue_comment-created-replay")
	if original.Headers["X-Forgejo-Delivery"] == replay.Headers["X-Forgejo-Delivery"] {
		t.Fatal("replay fixture must carry a new delivery id")
	}
	for _, req := range []*http.Request{original.signed(t), original.signed(t), replay.signed(t)} {
		if code := serve(h, req); code != http.StatusAccepted {
			t.Fatalf("status = %d", code)
		}
	}
	if len(rec.requests) != 1 {
		t.Fatalf("dispatched %d requests, want 1", len(rec.requests))
	}
}

func TestRejectsOversizedBody(t *testing.T) {
	h, rec := newHandler("claude-bot")
	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(make([]byte, maxBodyBytes+1)))
	if code := serve(h, req); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", code)
	}
	if len(rec.requests) != 0 {
		t.Fatal("dispatched an oversized request")
	}
}

func TestRejectsSignedInvalidPayload(t *testing.T) {
	for _, body := range []string{
		`{"repository":{"id":1},"comment":"not an object"}`,
		`{"action":"created","comment":{"id":29,"body":"@claude-bot help"}}`,
		"garbage",
	} {
		h, rec := newHandler("claude-bot")
		if code := serve(h, signedBody(body, "issue_comment")); code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400", body, code)
		}
		if len(rec.requests) != 0 {
			t.Fatalf("%s: dispatched an invalid payload", body)
		}
	}
}

func TestIgnoresOtherEventsBeforeDecoding(t *testing.T) {
	h, rec := newHandler("claude-bot")
	body := `{"action":"created","repository":{"id":1,"full_name":"owner1/pub"},"sender":{"id":2,"login":"owner1"},"page":"Home","comment":"@claude-bot help"}`
	if code := serve(h, signedBody(body, "wiki")); code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", code)
	}
	if len(rec.requests) != 0 {
		t.Fatalf("dispatched %+v", rec.requests)
	}
}

func TestDuplicatesDoNotChurnTheDedupeSet(t *testing.T) {
	h, rec := newHandler("claude-bot")
	h.opts.Seen = lru.New(4)
	first, second := load(t, "issue_comment-created"), load(t, "pull_request_comment-created-same-repo-pr")
	serve(h, first.signed(t))
	serve(h, second.signed(t))
	for i := range 8 {
		serve(h, withDelivery(first.signed(t), uuid(i)))
	}
	serve(h, withDelivery(second.signed(t), uuid(100)))
	if len(rec.requests) != 2 {
		t.Fatalf("dispatched %d requests, want 2", len(rec.requests))
	}
}

func TestDeliveryMustBeAUUID(t *testing.T) {
	tests := []struct {
		delivery string
		want     string
	}{
		{"10e11596-801e-4a89-a4d1-e19682baa5b8", "10e11596-801e-4a89-a4d1-e19682baa5b8"},
		{strings.Repeat("a", 60<<10), ""},
		{"10E11596-801E-4A89-A4D1-E19682BAA5B8", ""},
		{"10e11596x801e-4a89-a4d1-e19682baa5b8", ""},
		{"10e11596-801e-4a89-a4d1-e19682baa5bg", ""},
	}
	for _, tt := range tests {
		h, rec := newHandler("claude-bot")
		serve(h, withDelivery(load(t, "issue_comment-created").signed(t), tt.delivery))
		if len(rec.requests) != 1 || rec.requests[0].Delivery != tt.want {
			t.Fatalf("delivery %.40q: requests = %+v", tt.delivery, rec.requests)
		}
	}
}

func TestRejectionLogOmitsUnsignedHeaders(t *testing.T) {
	var logs bytes.Buffer
	h, _ := newHandler("claude-bot")
	h.opts.Logger = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	req := load(t, "issue_comment-created").request(t)
	marker := strings.Repeat("z", 1024)
	req.Header.Set("X-Forgejo-Delivery", marker)
	req.Header.Set("X-Forgejo-Event", marker)
	if code := serve(h, req); code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", code)
	}
	if strings.Contains(logs.String(), marker) {
		t.Fatalf("unauthenticated header values were logged: %.200s", logs.String())
	}
}
