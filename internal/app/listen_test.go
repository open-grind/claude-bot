//go:build unix

package app

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/claudetest"
	"git.opengrind.org/open-grind/claude-bot/internal/command"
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
	cfg.WebhookListen, cfg.OpsListen = filepath.Join(dir, "http.sock"), filepath.Join(dir, "metrics.sock")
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
		info, err := os.Lstat(socket)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Type() != fs.ModeSocket || info.Mode().Perm() != 0o666 {
			t.Fatalf("%s mode = %v, want a socket with mode 0666", socket, info.Mode())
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
