package agent

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"git.opengrind.org/open-grind/claude-bot/internal/claudetest"
	"git.opengrind.org/open-grind/claude-bot/internal/reach"
)

func TestRefusedConnectionIsUnreachable(t *testing.T) {
	client := NewClient("http://"+claudetest.ClosedAddress(t), "sk-ant-test")
	var out map[string]any
	err := client.Post(context.Background(), "v1/files", nil, &out, option.WithMaxRetries(0))
	var unreachable *reach.Error
	if !errors.As(err, &unreachable) || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("err = %v, want the refused dial marked unreachable", err)
	}
}

func resetMidStream(t *testing.T) string {
	t.Helper()
	partial := events(claudetest.Message("msg_reset", model, claudetest.Usage{Input: 900}).Text("Partial").Stop("end_turn"))[:3]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = io.WriteString(buf, "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nConnection: close\r\n\r\n"+strings.Join(partial, ""))
		_ = buf.Flush()
		_ = conn.(*net.TCPConn).SetLinger(0)
		_ = conn.Close()
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestConnectionLostMidStreamIsUnreachable(t *testing.T) {
	a := New(NewClient(resetMidStream(t), "sk-ant-test"), testConfig())
	a.retryDelay = time.Millisecond
	rec := &recorder{}
	_, err := a.Run(context.Background(), Request{Prompt: "hi", OnTurn: rec.observe})
	var unreachable *reach.Error
	if !errors.As(err, &unreachable) || !strings.HasPrefix(err.Error(), "claude turn 1: ") || len(rec.turns) != maxAttempts {
		t.Fatalf("err = %v after %d attempts, want the reset marked unreachable after every retry", err, len(rec.turns))
	}
}

func TestAnsweredFailuresAreNotUnreachable(t *testing.T) {
	tests := []struct {
		name  string
		reply claudetest.Reply
	}{
		{"http error", claudetest.Error(http.StatusBadRequest, "invalid_request_error", "bad")},
		{"error event", claudetest.SSE(claudetest.Message("m", model, claudetest.Usage{Input: 1}).Fail("invalid_request_error"))},
		{"truncated stream", claudetest.SSE(claudetest.Message("m", model, claudetest.Usage{Input: 1}).Truncated())},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := claudetest.NewResponder(t, func(context.Context, claudetest.Request) claudetest.Reply { return tt.reply })
			_, err := newAgent(srv, testConfig()).Run(context.Background(), Request{Prompt: "hi"})
			var unreachable *reach.Error
			if err == nil || errors.As(err, &unreachable) {
				t.Fatalf("err = %v, want a failure the API answered", err)
			}
		})
	}
}

func TestCancelledRequestIsNotUnreachable(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	client := NewClient("http://"+claudetest.ClosedAddress(t), "sk-ant-test")
	var out map[string]any
	err := client.Post(ctx, "v1/files", nil, &out, option.WithMaxRetries(0))
	var unreachable *reach.Error
	if !errors.Is(err, context.Canceled) || errors.As(err, &unreachable) {
		t.Fatalf("err = %v, want the cancellation", err)
	}
}
