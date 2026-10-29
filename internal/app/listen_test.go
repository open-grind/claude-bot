//go:build unix

package app

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/claudetest"
	"git.opengrind.org/open-grind/claude-bot/internal/command"
	"git.opengrind.org/open-grind/claude-bot/internal/config"
)

func socketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "fcsock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func leaveStaleSocket(t *testing.T, path string) {
	t.Helper()
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := net.Dial("unix", path); err == nil {
		t.Fatalf("%s still accepts connections", path)
	}
}

func unixClient(path string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		},
	}}
}

func TestServesOverUnixSockets(t *testing.T) {
	fx := loadFixture(t, "issue_comment-created-help.json")
	fake, url := newFake(t, regularBot, defaultReactions)
	dir := socketDir(t)
	cfg := testConfig(t, url, fx.Fixture.Secret)
	cfg.OpsListen = filepath.Join(dir, "app.sock")
	cfg.WebhookListen = cfg.OpsListen + ".webhook"
	leaveStaleSocket(t, cfg.WebhookListen)
	leaveStaleSocket(t, cfg.OpsListen)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, cfg, slog.New(slog.DiscardHandler), "test") }()

	ops := running{base: "http://forgejo-claude", client: unixClient(cfg.OpsListen)}
	healthy := claudetest.Eventually(func() bool {
		select {
		case err := <-done:
			t.Fatalf("Serve returned at startup: %v", err)
		default:
		}
		resp, err := ops.client.Get(ops.base + "/healthz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	if !healthy {
		t.Fatal("no /healthz over the ops socket")
	}
	for _, socket := range []string{cfg.WebhookListen, cfg.OpsListen} {
		if info, err := os.Lstat(socket); err != nil || info.Mode().Type() != fs.ModeSocket {
			t.Fatalf("%s = %v, %v; want a socket", socket, info, err)
		}
	}
	if code, body := ops.get(t, "/metrics"); code != http.StatusOK || !strings.Contains(body, "forgejo_claude_queue_depth 0\n") {
		t.Fatalf("GET /metrics over the ops socket = %d %q", code, body)
	}
	hooks := running{base: "http://forgejo-claude", client: unixClient(cfg.WebhookListen)}
	if code, _ := hooks.get(t, "/healthz"); code != http.StatusNotFound {
		t.Fatalf("GET /healthz over the webhook socket = %d, want 404", code)
	}
	if code := hooks.post(t, "/webhook", fx.Headers, fx.Body); code != http.StatusAccepted {
		t.Fatalf("webhook over the socket = %d, want 202", code)
	}
	waitFor(t, fake, http.MethodPost, "/api/v1/repos/owner1/pub/issues/5/comments")

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return after cancel")
	}
	for _, socket := range []string{cfg.WebhookListen, cfg.OpsListen} {
		if _, err := os.Lstat(socket); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s after shutdown: %v, want it removed", socket, err)
		}
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if want := "@maint\n\n" + command.HelpText("claude"); len(fake.comments) != 1 || fake.comments[0] != want {
		t.Fatalf("comments = %q, want the help reply", fake.comments)
	}
}

func activatedSocket(t *testing.T, path string) *os.File {
	t.Helper()
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	unix := ln.(*net.UnixListener)
	unix.SetUnlinkOnClose(false)
	f, err := unix.File()
	if err != nil {
		t.Fatal(err)
	}
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestServesSocketActivatedListeners(t *testing.T) {
	fx := loadFixture(t, "issue_comment-created-help.json")
	fake, url := newFake(t, regularBot, defaultReactions)
	dir := socketDir(t)
	webhookPath, opsPath := filepath.Join(dir, "forgejo-claude.sock"), filepath.Join(dir, "forgejo-claude-ops.sock")
	files := []*os.File{activatedSocket(t, opsPath), activatedSocket(t, webhookPath)}
	ln, err := inherit([]string{opsFD, webhookFD}, files)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err := f.Close(); !errors.Is(err, os.ErrClosed) {
			t.Errorf("inherited %s still open: %v", f.Name(), err)
		}
	}
	s, err := newServer(context.Background(), testConfig(t, url, fx.Fixture.Secret), slog.New(slog.DiscardHandler), "test")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.run(ctx, ln) }()

	ops := running{base: "http://forgejo-claude", client: unixClient(opsPath)}
	if code, body := ops.get(t, "/healthz"); code != http.StatusOK || body != "ok\n" {
		t.Fatalf("GET /healthz over the ops socket = %d %q", code, body)
	}
	hooks := running{base: "http://forgejo-claude", client: unixClient(webhookPath)}
	if code, _ := hooks.get(t, "/healthz"); code != http.StatusNotFound {
		t.Fatalf("GET /healthz over the webhook socket = %d, want 404: the names, not the order, pick the listeners", code)
	}
	if code := hooks.post(t, "/webhook", fx.Headers, fx.Body); code != http.StatusAccepted {
		t.Fatalf("webhook over the activated socket = %d, want 202", code)
	}
	waitFor(t, fake, http.MethodPost, "/api/v1/repos/owner1/pub/issues/5/comments")
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("run did not return after cancel")
	}
	for _, socket := range []string{webhookPath, opsPath} {
		if info, err := os.Lstat(socket); err != nil || info.Mode().Type() != fs.ModeSocket {
			t.Errorf("%s after shutdown = %v, %v; want it left to systemd", socket, info, err)
		}
	}
}

func TestInheritRefusesWrongSocketNames(t *testing.T) {
	tests := []struct {
		name  string
		names []string
		files int
		want  string
	}{
		{"missing ops", []string{"webhook"}, 1, `LISTEN_FDNAMES="webhook" for 1 sockets, want two sockets named webhook and ops`},
		{"unknown name", []string{"webhook", "metrics"}, 2, `LISTEN_FDNAMES="webhook:metrics" for 2 sockets`},
		{"duplicate name", []string{"webhook", "webhook"}, 2, `LISTEN_FDNAMES="webhook:webhook" for 2 sockets`},
		{"extra socket", []string{"webhook", "ops", "admin"}, 3, `LISTEN_FDNAMES="webhook:ops:admin" for 3 sockets`},
		{"no names", []string{""}, 2, `LISTEN_FDNAMES="" for 2 sockets`},
		{"fewer sockets than names", []string{"webhook", "ops"}, 1, `LISTEN_FDNAMES="webhook:ops" for 1 sockets`},
		{"not a socket", []string{"ops", "webhook"}, 2, "socket activation: webhook socket: "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := make([]*os.File, tt.files)
			for i := range files {
				f, err := os.Open(os.DevNull)
				if err != nil {
					t.Fatal(err)
				}
				files[i] = f
			}
			ln, err := inherit(tt.names, files)
			if err == nil {
				ln.webhook.Close()
				ln.ops.Close()
				t.Fatal("inherit accepted the sockets")
			}
			if !strings.HasPrefix(err.Error(), "socket activation: ") || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
			for _, f := range files {
				if err := f.Close(); !errors.Is(err, os.ErrClosed) {
					t.Errorf("a refused fd is still open: %v", err)
				}
			}
		})
	}
}

func TestActivatedNeedsThisProcessID(t *testing.T) {
	self, other := strconv.Itoa(os.Getpid()), strconv.Itoa(os.Getpid()+1)
	tests := []struct {
		name string
		env  map[string]string
		want int
	}{
		{"not activated", nil, 0},
		{"for this process", map[string]string{"LISTEN_PID": self, "LISTEN_FDS": "2"}, 2},
		{"for another process", map[string]string{"LISTEN_PID": other, "LISTEN_FDS": "2"}, 0},
		{"without a process", map[string]string{"LISTEN_FDS": "2"}, 0},
		{"no sockets", map[string]string{"LISTEN_PID": self, "LISTEN_FDS": "0"}, 0},
		{"malformed count", map[string]string{"LISTEN_PID": self, "LISTEN_FDS": "two"}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := activated(func(name string) string { return tt.env[name] }); got != tt.want {
				t.Fatalf("activated = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestListenKeepsAFileThatIsNotASocket(t *testing.T) {
	path := filepath.Join(socketDir(t), "http.sock")
	if err := os.WriteFile(path, []byte("keep me\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := listen(path)
	if err == nil {
		ln.Close()
		t.Fatal("listen replaced a regular file")
	}
	if !strings.Contains(err.Error(), path+" exists and is not a socket") {
		t.Fatalf("err = %v", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "keep me\n" {
		t.Fatalf("file = %q, %v; want it untouched", data, err)
	}
}

func TestListenOverTCP(t *testing.T) {
	ln, err := listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if ln.Addr().Network() != "tcp" {
		t.Fatalf("network = %s, want tcp for a host:port address", ln.Addr().Network())
	}
}

func refusingServer(t *testing.T, name string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("%s received %s %s from a smoke run", name, r.Method, r.URL)
		http.Error(w, "a smoke run sends nothing", http.StatusTeapot)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestSmokeRunSendsNothing(t *testing.T) {
	cfg, err := config.Smoke(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	cfg.ForgejoURL, cfg.AnthropicURL = refusingServer(t, "Forgejo"), refusingServer(t, "Anthropic")
	cfg.ShutdownTimeout = 5 * time.Second
	logs := &claudetest.SyncBuffer{}
	srv := startLogging(t, cfg, slog.New(slog.NewJSONHandler(logs, nil)))
	if code, body := srv.fetch(t, srv.ops+"/healthz"); code != http.StatusOK || body != "ok\n" {
		t.Fatalf("healthz = %d %q", code, body)
	}
	fx := loadFixture(t, "issue_comment-created-help.json")
	unsigned := maps.Clone(fx.Headers)
	delete(unsigned, "X-Forgejo-Signature")
	delete(unsigned, "X-Gitea-Signature")
	for name, headers := range map[string]map[string]string{"unsigned": unsigned, "signed with another secret": fx.Headers} {
		if code := srv.post(t, "/webhook", headers, fx.Body); code != http.StatusUnauthorized {
			t.Errorf("%s webhook = %d, want 401", name, code)
		}
	}
	if err := srv.stop(); err != nil {
		t.Fatalf("run: %v", err)
	}
	output := logs.String()
	if !strings.Contains(output, `"level":"WARN","msg":"startup probe skipped for a smoke run`) || strings.Contains(output, `"msg":"startup probe",`) {
		t.Fatalf("logs =\n%s\nwant the skipped probe warned about", output)
	}
	for _, secret := range []string{cfg.BotToken, cfg.AnthropicAPIKey, cfg.WebhookSecret} {
		if strings.Contains(output, secret) {
			t.Errorf("logs leak a smoke credential")
		}
	}
}
