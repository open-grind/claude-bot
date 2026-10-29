package agent

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"git.opengrind.org/open-grind/claude-bot/internal/claudetest"
)

const ping = "event: ping\ndata: {\"type\": \"ping\"}\n\n"

type attempt func(ctx context.Context, w *io.PipeWriter)

type scriptedTransport struct {
	mu       sync.Mutex
	attempts []attempt
	sent     int
}

func (s *scriptedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	s.mu.Lock()
	next := s.attempts[min(s.sent, len(s.attempts)-1)]
	s.sent++
	s.mu.Unlock()
	if next == nil {
		<-req.Context().Done()
		return nil, req.Context().Err()
	}
	pr, pw := io.Pipe()
	go next(req.Context(), pw)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       pr,
		Request:    req,
	}, nil
}

func (s *scriptedTransport) requests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sent
}

func scriptedAgent(attempts ...attempt) (*Agent, *scriptedTransport) {
	transport := &scriptedTransport{attempts: attempts}
	client := anthropic.NewClient(
		option.WithoutEnvironmentDefaults(),
		option.WithBaseURL("http://claude.test"),
		option.WithAPIKey("sk-ant-test"),
		option.WithHTTPClient(&http.Client{Transport: transport}),
		option.WithMaxRetries(0),
		option.WithoutOpenTelemetry(),
	)
	a := New(&client, testConfig())
	a.retryDelay = time.Second
	return a, transport
}

func events(sse string) []string {
	parts := strings.SplitAfter(sse, "\n\n")
	return parts[:len(parts)-1]
}

func stallAfter(sent ...string) attempt {
	return func(ctx context.Context, w *io.PipeWriter) {
		for _, e := range sent {
			_, _ = io.WriteString(w, e)
		}
		<-ctx.Done()
		w.CloseWithError(ctx.Err())
	}
}

func paced(gap time.Duration, sent ...string) attempt {
	return func(ctx context.Context, w *io.PipeWriter) {
		for _, e := range sent {
			select {
			case <-time.After(gap):
			case <-ctx.Done():
				w.CloseWithError(ctx.Err())
				return
			}
			_, _ = io.WriteString(w, e)
		}
		w.Close()
	}
}

func liveAnswer() string {
	return claudetest.Message("msg_ok", model, claudetest.Usage{Input: 300, Output: 80}).Text("Alice asked for a version bump.").Stop("end_turn")
}

func TestSilentStreamIsRetried(t *testing.T) {
	stalled := events(claudetest.Message("msg_stalled", model, claudetest.Usage{Input: 900}).Text("Partial").Stop("end_turn"))[:3]
	tests := []struct {
		name  string
		first attempt
	}{
		{"before the response headers", nil},
		{"before the first event", stallAfter()},
		{"after a ping", stallAfter(stalled[0], ping)},
		{"in the middle of a block", stallAfter(stalled...)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a, transport := scriptedAgent(tt.first, paced(0, events(liveAnswer())...))
				rec := &recorder{}
				started := time.Now()
				result, err := a.Run(context.Background(), Request{Prompt: "hi", OnTurn: rec.observe})
				if err != nil {
					t.Fatal(err)
				}
				if elapsed := time.Since(started); elapsed != streamIdleTimeout+a.retryDelay {
					t.Fatalf("Run took %v, want the %v idle timeout and one backoff", elapsed, streamIdleTimeout)
				}
				if len(result.Passages) != 1 || result.Passages[0].Text != "Alice asked for a version bump." || transport.requests() != 2 {
					t.Fatalf("result = %+v after %d requests, want the retried turn's answer", result, transport.requests())
				}
				if len(rec.turns) != 2 || !errors.Is(rec.turns[0].Err, errIdle) || rec.turns[0].Duration != streamIdleTimeout || rec.turns[1].Attempt != 2 {
					t.Fatalf("turns = %+v, want the silent attempt failed after %v and retried", rec.turns, streamIdleTimeout)
				}
			})
		})
	}
}

func TestPingsKeepAStreamAlive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sent := events(liveAnswer())
		slow := append([]string{sent[0], ping, ping, ping}, sent[1:]...)
		a, transport := scriptedAgent(paced(streamIdleTimeout-time.Second, slow...))
		started := time.Now()
		result, err := a.Run(context.Background(), Request{Prompt: "hi"})
		if err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(started); elapsed != time.Duration(len(slow))*(streamIdleTimeout-time.Second) {
			t.Fatalf("Run took %v", elapsed)
		}
		if transport.requests() != 1 || len(result.Passages) != 1 {
			t.Fatalf("result = %+v after %d requests, want one slow but live stream", result, transport.requests())
		}
	})
}

func TestSilentStreamRetriesAreBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, transport := scriptedAgent(stallAfter())
		_, err := a.Run(context.Background(), Request{Prompt: "hi"})
		if !errors.Is(err, errIdle) || err.Error() != "claude turn 1: stream sent no event for 5m0s" || transport.requests() != maxAttempts {
			t.Fatalf("err = %v after %d requests", err, transport.requests())
		}
	})
}

func TestCancelledSilentStreamIsNotRetried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, transport := scriptedAgent(stallAfter())
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_, err := a.Run(ctx, Request{Prompt: "hi"})
		if errors.Is(err, errIdle) || !errors.Is(err, context.DeadlineExceeded) || transport.requests() != 1 {
			t.Fatalf("err = %v after %d requests, want the caller's deadline and no retry", err, transport.requests())
		}
	})
}

func TestOnStartFiresWhenAResponseBeginsStreaming(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, transport := scriptedAgent(stallAfter(ping), paced(time.Minute, events(liveAnswer())...))
		began := time.Now()
		var starts []time.Duration
		_, err := a.Run(context.Background(), Request{Prompt: "hi", OnStart: func() { starts = append(starts, time.Since(began)) }})
		if err != nil {
			t.Fatal(err)
		}
		finished := time.Since(began)
		want := streamIdleTimeout + a.retryDelay + time.Minute
		if !slices.Equal(starts, []time.Duration{want}) || finished <= want || transport.requests() != 2 {
			t.Fatalf("OnStart at %v, Run finished at %v after %d requests, want one call at %v when the retried attempt's message_start arrived", starts, finished, transport.requests(), want)
		}
	})
}
