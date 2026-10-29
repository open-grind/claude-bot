package agent

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/claudetest"
	"git.opengrind.org/open-grind/claude-bot/internal/usage"
)

func TestRequestContainerIsReusedWithoutUploads(t *testing.T) {
	first := claudetest.Message("msg_1", model, claudetest.Usage{Input: 900, Output: 120}).
		ServerToolUse("srvtoolu_ls", "ls repo").
		BashResult("srvtoolu_ls", "go.mod\n").
		ToolUse("toolu_progress", "report_progress", `{"step":"Re-verifying"}`).
		Container("container_shard_1").
		Stop("tool_use")
	second := claudetest.Message("msg_2", model, claudetest.Usage{Input: 300, Output: 40}).
		Text("Verified.").
		Container("container_shard_1").
		Stop("end_turn")
	srv := claudetest.New(t, first, second)
	rec := &recorder{}
	req := rec.request("Synthesize.")
	req.CodeExecution = true
	req.Container = "container_shard_1"
	result, err := newAgent(srv, testConfig()).Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Container != "container_shard_1" {
		t.Fatalf("result container = %q", result.Container)
	}
	for i := range 2 {
		sent := body(t, srv, i)
		if got := claudetest.Encode(t, sent["container"]); got != `"container_shard_1"` {
			t.Fatalf("request %d container = %s, want the given container from the first request on", i, got)
		}
	}
	if got := claudetest.Encode(t, claudetest.Path(t, body(t, srv, 0), "messages", 0)); got != `{"content":[{"text":"Synthesize.","type":"text"}],"role":"user"}` {
		t.Fatalf("first message = %s, want no container_upload blocks", got)
	}
	for _, turn := range rec.turns {
		if turn.Container != "container_shard_1" {
			t.Fatalf("turn container = %q", turn.Container)
		}
	}
	if got, want := rec.total().ContainerTime(), rec.turns[0].Duration+rec.turns[1].Duration; got != want {
		t.Fatalf("container time = %v, want both turns in the reused container (%v)", got, want)
	}
}

func TestResultReportsTheResponseContainer(t *testing.T) {
	srv := claudetest.New(t, claudetest.Message("msg_1", model, claudetest.Usage{Input: 100, Output: 10}).
		Text(`{"findings":[]}`).
		Container("container_fresh").
		Stop("end_turn"))
	rec := &recorder{}
	req := sandboxRequest(rec)
	result, err := newAgent(srv, testConfig()).Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Container != "container_fresh" || rec.turns[0].Container != "container_fresh" {
		t.Fatalf("result container = %q, turn container = %q", result.Container, rec.turns[0].Container)
	}
	if _, ok := body(t, srv, 0)["container"]; ok {
		t.Fatal("a conversation with uploads and no given container named one")
	}
}

func TestPrefixIsCachedApartFromThePrompt(t *testing.T) {
	srv := claudetest.New(t, answerTurn())
	rec := &recorder{}
	req := sandboxRequest(rec)
	req.Prefix = "Shared pull request context."
	req.Prompt = "Your shard: shard 2 of 3."
	if _, err := newAgent(srv, testConfig()).Run(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	want := `{"content":[{"file_id":"file_repo","type":"container_upload"},{"file_id":"file_diff","type":"container_upload"},` +
		`{"cache_control":{"type":"ephemeral"},"text":"Shared pull request context.","type":"text"},` +
		`{"text":"Your shard: shard 2 of 3.","type":"text"}],"role":"user"}`
	if got := claudetest.Encode(t, claudetest.Path(t, body(t, srv, 0), "messages", 0)); got != want {
		t.Fatalf("first message = %s, want %s", got, want)
	}
}

func TestGoneContainer(t *testing.T) {
	tests := []struct {
		name      string
		container string
		reply     claudetest.Reply
		gone      bool
	}{
		{"not found", "container_old", claudetest.Error(http.StatusNotFound, "not_found_error", "Container not found"), true},
		{"expired", "container_old", claudetest.Error(http.StatusBadRequest, "invalid_request_error", "Container container_old has expired"), true},
		{"unrelated bad request", "container_old", claudetest.Error(http.StatusBadRequest, "invalid_request_error", "max_tokens: too large"), false},
		{"server error", "container_old", claudetest.Error(http.StatusInternalServerError, "api_error", "container backend failed"), false},
		{"no container given", "", claudetest.Error(http.StatusNotFound, "not_found_error", "File not found"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := claudetest.NewResponder(t, func(context.Context, claudetest.Request) claudetest.Reply { return tt.reply })
			rec := &recorder{}
			req := rec.request("Synthesize.")
			req.CodeExecution = true
			req.Container = tt.container
			_, err := newAgent(srv, testConfig()).Run(context.Background(), req)
			if err == nil || errors.Is(err, ErrContainerGone) != tt.gone {
				t.Fatalf("err = %v, want gone = %v", err, tt.gone)
			}
			if !strings.Contains(err.Error(), "claude turn 1: ") {
				t.Fatalf("err = %v lacks the turn error", err)
			}
		})
	}
}

func TestContainerGoneOnlyCountsForTheFirstRequest(t *testing.T) {
	replies := []claudetest.Reply{
		claudetest.SSE(claudetest.Message("msg_1", model, claudetest.Usage{Input: 1}).
			ToolUse("toolu_progress", "report_progress", `{"step":"Checking"}`).
			Container("container_old").
			Stop("tool_use")),
		claudetest.Error(http.StatusNotFound, "not_found_error", "Container not found"),
	}
	srv := claudetest.NewResponder(t, func(context.Context, claudetest.Request) claudetest.Reply {
		reply := replies[0]
		replies = replies[1:]
		return reply
	})
	rec := &recorder{}
	req := rec.request("Synthesize.")
	req.Container = "container_old"
	_, err := newAgent(srv, testConfig()).Run(context.Background(), req)
	if err == nil || errors.Is(err, ErrContainerGone) || !strings.Contains(err.Error(), "claude turn 2: ") {
		t.Fatalf("err = %v, want a plain turn 2 error", err)
	}
}

func TestUnnamedContainersAreDistinctPerConversation(t *testing.T) {
	broken := claudetest.Message("msg_bad", model, claudetest.Usage{Input: 900}).Fail("overloaded_error")
	srv := claudetest.New(t, broken, answerTurn(), broken, answerTurn())
	a := newAgent(srv, testConfig())
	var total usage.Report
	var containers []string
	for range 2 {
		req := sandboxRequest(&recorder{})
		req.OnTurn = func(turn Turn) {
			total.Merge(turn.Usage)
			containers = append(containers, turn.Container)
		}
		if _, err := a.Run(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}
	if len(containers) != 4 || containers[0] != containers[1] || containers[2] != containers[3] || containers[0] == containers[2] || !strings.HasPrefix(containers[0], "unnamed-") {
		t.Fatalf("containers = %q, want one placeholder per conversation", containers)
	}
	if got := total.Cost().USD; got < 2*(5*time.Minute).Hours()*0.05 {
		t.Fatalf("cost = %v, want two containers billed at their 5-minute minimum", got)
	}
}
