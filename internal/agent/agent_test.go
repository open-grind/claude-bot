package agent

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/claudetest"
	"git.opengrind.org/open-grind/claude-bot/internal/usage"
)

const (
	model    = "claude-opus-5-5"
	issueURL = "http://localhost:3300/owner1/pub/issues/5"
)

func testConfig() Config {
	cfg := DefaultConfig()
	cfg.MaxTurns = 10
	return cfg
}

func newAgent(srv *claudetest.Server, cfg Config) *Agent {
	a := New(NewClient(srv.URL, "sk-ant-test"), cfg)
	a.retryDelay = time.Millisecond
	return a
}

type recorder struct {
	mu    sync.Mutex
	turns []Turn
	steps []string
}

func (r *recorder) observe(t Turn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.turns = append(r.turns, t)
}

func (r *recorder) total() usage.Report {
	r.mu.Lock()
	defer r.mu.Unlock()
	var total usage.Report
	for _, t := range r.turns {
		total.Merge(t.Usage)
	}
	return total
}

func (r *recorder) tools() []Tool {
	return []Tool{
		{
			Name:        "get_thread",
			Description: "Return the thread.",
			Run: func(context.Context, json.RawMessage) (Output, error) {
				return Output{Sources: []Source{
					{URL: issueURL, Title: "issue #5 by outsider", Text: "The version is stale."},
					{URL: issueURL + "#issuecomment-42", Title: "comment 42 by alice", Text: "Please bump the version."},
				}}, nil
			},
		},
		{
			Name:        "report_progress",
			Description: "Report a step.",
			Properties:  map[string]any{"step": map[string]any{"type": "string"}},
			Required:    []string{"step"},
			Run: func(_ context.Context, input json.RawMessage) (Output, error) {
				var in struct {
					Step string `json:"step"`
				}
				if err := json.Unmarshal(input, &in); err != nil || in.Step == "" {
					return Output{}, errors.New("step is required")
				}
				r.mu.Lock()
				defer r.mu.Unlock()
				r.steps = append(r.steps, in.Step)
				return Output{Text: "ok"}, nil
			},
		},
	}
}

func (r *recorder) request(prompt string) Request {
	return Request{System: "You summarize threads.", Prompt: prompt, Tools: r.tools(), Citations: true, OnTurn: r.observe}
}

func body(t *testing.T, srv *claudetest.Server, i int) map[string]any {
	t.Helper()
	requests := srv.Requests()
	if len(requests) <= i {
		t.Fatalf("only %d requests were made", len(requests))
	}
	return requests[i].JSON(t)
}

func toolTurn() string {
	return claudetest.Message("msg_1", model, claudetest.Usage{Input: 900, Output: 120, CacheWrite: 1500}).
		Thinking("").
		Text("Reading the thread.").
		ToolUse("toolu_progress", "report_progress", `{"step": "Reading thread"}`).
		ToolUse("toolu_thread", "get_thread", `{}`).
		Stop("tool_use")
}

func answerTurn() string {
	return claudetest.Message("msg_2", model, claudetest.Usage{Input: 300, Output: 80, CacheRead: 2000}).
		Text("Alice asked for a version bump.", claudetest.Citation{Source: issueURL + "#issuecomment-42", Title: "comment 42 by alice", Text: "Please bump the version.", Index: 1}).
		Text(" Nobody objected.").
		Stop("end_turn")
}

func TestClientToolLoop(t *testing.T) {
	srv := claudetest.New(t, toolTurn(), answerTurn())
	rec := &recorder{}
	result, err := newAgent(srv, testConfig()).Run(context.Background(), rec.request("Summarize issue #5."))
	if err != nil {
		t.Fatal(err)
	}
	want := []Passage{{Text: "Alice asked for a version bump.", Sources: []string{issueURL + "#issuecomment-42"}}, {Text: " Nobody objected."}}
	if !reflect.DeepEqual(result.Passages, want) {
		t.Fatalf("result = %+v", result)
	}
	if !slices.Equal(rec.steps, []string{"Reading thread"}) {
		t.Fatalf("steps = %q", rec.steps)
	}
	if len(rec.turns) != 2 || rec.turns[0].StopReason != "tool_use" || rec.turns[1].StopReason != "end_turn" || rec.turns[0].Model != model || rec.turns[1].Attempt != 1 {
		t.Fatalf("turns = %+v", rec.turns)
	}
	total := rec.total()
	if got := total.Tokens[model]; got != (usage.Tokens{Input: 1200, Output: 200, CacheWrite: 1500, CacheRead: 2000}) {
		t.Fatalf("usage = %+v", got)
	}

	follow := body(t, srv, 1)
	messages := claudetest.Path(t, follow, "messages").([]any)
	if len(messages) != 3 || claudetest.Path(t, messages, 1, "role") != "assistant" || claudetest.Path(t, messages, 2, "role") != "user" {
		t.Fatalf("messages = %s", claudetest.Encode(t, messages))
	}
	assistant := claudetest.Encode(t, claudetest.Path(t, messages, 1, "content"))
	for _, want := range []string{`"type":"thinking"`, `"signature":"EqQBCgIYAhIMclaudetest=="`, `"id":"toolu_progress"`, `"input":{"step":"Reading thread"}`, `"name":"get_thread"`} {
		if !strings.Contains(assistant, want) {
			t.Errorf("assistant turn lacks %s: %s", want, assistant)
		}
	}
	results := claudetest.Path(t, messages, 2, "content").([]any)
	if len(results) != 2 {
		t.Fatalf("tool results = %s", claudetest.Encode(t, results))
	}
	for _, r := range results {
		if claudetest.Path(t, r, "type") != "tool_result" {
			t.Fatalf("follow-up user message must hold only tool_result blocks: %s", claudetest.Encode(t, results))
		}
	}
	if got := claudetest.Encode(t, results[0]); got != `{"content":[{"text":"ok","type":"text"}],"is_error":false,"tool_use_id":"toolu_progress","type":"tool_result"}` {
		t.Fatalf("progress result = %s", got)
	}
	thread := claudetest.Path(t, results[1], "content").([]any)
	if len(thread) != 2 || claudetest.Path(t, results[1], "tool_use_id") != "toolu_thread" {
		t.Fatalf("thread result = %s", claudetest.Encode(t, results[1]))
	}
	wantResult := `{"citations":{"enabled":true},"content":[{"text":"Please bump the version.","type":"text"}],"source":"` + issueURL + `#issuecomment-42","title":"comment 42 by alice","type":"search_result"}`
	if got := claudetest.Encode(t, thread[1]); got != wantResult {
		t.Fatalf("search result = %s, want %s", got, wantResult)
	}
}

func TestRequestShape(t *testing.T) {
	srv := claudetest.New(t, answerTurn())
	rec := &recorder{}
	if _, err := newAgent(srv, testConfig()).Run(context.Background(), rec.request("Summarize issue #5.")); err != nil {
		t.Fatal(err)
	}
	req := srv.Requests()[0]
	for header, want := range map[string]string{
		"Anthropic-Beta":    "server-side-fallback-2026-07-01",
		"Anthropic-Version": "2026-10-21",
		"Authorization":     "Bearer sk-ant-test",
		"X-Api-Key":         "",
	} {
		if got := req.Header.Get(header); got != want {
			t.Errorf("header %s = %q, want %q", header, got, want)
		}
	}
	sent := req.JSON(t)
	for key, want := range map[string]string{
		"model":         `"claude-opus-5-5"`,
		"max_tokens":    `64000`,
		"stream":        `true`,
		"thinking":      `{"type":"adaptive"}`,
		"output_config": `{"effort":"xhigh"}`,
		"fallbacks":     `"default"`,
		"cache_control": `{"type":"ephemeral"}`,
		"system":        `[{"cache_control":{"type":"ephemeral"},"text":"You summarize threads.","type":"text"}]`,
		"messages":      `[{"content":[{"text":"Summarize issue #5.","type":"text"}],"role":"user"}]`,
	} {
		if got := claudetest.Encode(t, sent[key]); got != want {
			t.Errorf("%s = %s, want %s", key, got, want)
		}
	}
	for _, forbidden := range []string{"temperature", "top_p", "top_k", "tool_choice", "container", "output_format", "stop_sequences"} {
		if _, ok := sent[forbidden]; ok {
			t.Errorf("request sets %s", forbidden)
		}
	}
	tools := sent["tools"].([]any)
	wantTools := []string{
		`{"description":"Return the thread.","input_schema":{"additionalProperties":false,"properties":{},"type":"object"},"name":"get_thread","strict":true}`,
		`{"description":"Report a step.","input_schema":{"additionalProperties":false,"properties":{"step":{"type":"string"}},"required":["step"],"type":"object"},"name":"report_progress","strict":true}`,
	}
	if len(tools) != len(wantTools) {
		t.Fatalf("tools = %s", claudetest.Encode(t, tools))
	}
	for i, want := range wantTools {
		if got := claudetest.Encode(t, tools[i]); got != want {
			t.Errorf("tool %d = %s, want %s", i, got, want)
		}
	}
}

func TestCodeExecutionTool(t *testing.T) {
	srv := claudetest.New(t, answerTurn())
	rec := &recorder{}
	req := rec.request("Run the tests.")
	req.CodeExecution = true
	if _, err := newAgent(srv, testConfig()).Run(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	tools := claudetest.Path(t, body(t, srv, 0), "tools").([]any)
	if len(tools) != 3 {
		t.Fatalf("tools = %s", claudetest.Encode(t, tools))
	}
	if got := claudetest.Encode(t, tools[0]); got != `{"name":"code_execution","type":"code_execution_20260521"}` {
		t.Fatalf("code execution tool = %s", got)
	}
	if claudetest.Path(t, tools[1], "name") != "get_thread" || claudetest.Path(t, tools[2], "name") != "report_progress" {
		t.Fatalf("client tools = %s", claudetest.Encode(t, tools[1:]))
	}
	if beta := srv.Requests()[0].Header.Get("Anthropic-Beta"); beta != "server-side-fallback-2026-07-01" {
		t.Fatalf("code execution must not add a beta header: %q", beta)
	}
}

func TestContainerReusedOnLaterRequests(t *testing.T) {
	ran := claudetest.Message("msg_1", model, claudetest.Usage{Input: 900, Output: 120}).
		ServerToolUse("srvtoolu_ls", "ls").
		BashResult("srvtoolu_ls", "VERSION\n").
		ToolUse("toolu_thread", "get_thread", `{}`).
		Container("container_A").
		Stop("tool_use")
	plain := claudetest.Message("msg_2", model, claudetest.Usage{Input: 300, Output: 20}).
		ToolUse("toolu_progress", "report_progress", `{"step":"Writing"}`).
		Stop("tool_use")
	srv := claudetest.New(t, ran, plain, answerTurn())
	rec := &recorder{}
	req := rec.request("Summarize issue #5.")
	req.CodeExecution = true
	if _, err := newAgent(srv, testConfig()).Run(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if _, ok := body(t, srv, 0)["container"]; ok {
		t.Fatal("first request names a container")
	}
	for i := 1; i <= 2; i++ {
		if got := claudetest.Encode(t, body(t, srv, i)["container"]); got != `"container_A"` {
			t.Fatalf("request %d container = %s, want the id from the first response", i, got)
		}
	}
	total := rec.total()
	if total.CodeExecutionRequests != 1 {
		t.Fatalf("code execution requests = %d", total.CodeExecutionRequests)
	}
	var want time.Duration
	for _, turn := range rec.turns {
		want += turn.Duration
	}
	if got := total.ContainerTime(); got != want || got <= rec.turns[0].Duration {
		t.Fatalf("container time = %v, want every turn that sent or reported the container (%v)", got, want)
	}
}

func blockTypes(t *testing.T, message any) []string {
	t.Helper()
	var kinds []string
	for _, b := range claudetest.Path(t, message, "content").([]any) {
		kinds = append(kinds, claudetest.Path(t, b, "type").(string))
	}
	return kinds
}

const (
	recordedContainer  = "container_01MCZVQjoNFbVrYaEHobLyPu"
	recordedServerTool = "srvtoolu_01RXwGk9tLP2Ufixxy1qMDjP"
)

func sandboxRequest(rec *recorder) Request {
	req := rec.request("Probe the sandbox.")
	req.CodeExecution = true
	req.Files = []string{"file_repo", "file_diff"}
	return req
}

func TestRecordedCodeExecutionMixedTurn(t *testing.T) {
	srv := claudetest.New(t, claudetest.Recorded(t, "recorded_code_execution.sse")...)
	rec := &recorder{}
	result, err := newAgent(srv, testConfig()).Run(context.Background(), sandboxRequest(rec))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Passages) != 1 || !strings.HasPrefix(result.Passages[0].Text, `{"files":[{"path":"/files/input/e1595355972d75f7/forgejo-claude-probe-diff.patch"`) {
		t.Fatalf("result = %+v", result)
	}
	if !slices.Equal(rec.steps, []string{"Probed sandbox, unpacked repo"}) {
		t.Fatalf("steps = %q", rec.steps)
	}
	first, second := body(t, srv, 0), body(t, srv, 1)
	wantFirst := `{"content":[{"file_id":"file_repo","type":"container_upload"},{"file_id":"file_diff","type":"container_upload"},{"text":"Probe the sandbox.","type":"text"}],"role":"user"}`
	if got := claudetest.Encode(t, claudetest.Path(t, first, "messages", 0)); got != wantFirst {
		t.Fatalf("first message = %s, want %s", got, wantFirst)
	}
	if _, ok := first["container"]; ok {
		t.Fatal("first request names a container")
	}
	if got := claudetest.Encode(t, claudetest.Path(t, first, "tools", 0)); got != `{"name":"code_execution","type":"code_execution_20260521"}` {
		t.Fatalf("first tool = %s", got)
	}
	if got := claudetest.Encode(t, second["container"]); got != `"`+recordedContainer+`"` {
		t.Fatalf("second request container = %s, want the id from message_delta", got)
	}
	messages := claudetest.Path(t, second, "messages").([]any)
	if len(messages) != 3 || claudetest.Encode(t, messages[0]) != wantFirst {
		t.Fatalf("history = %s", claudetest.Encode(t, messages))
	}
	if got, want := blockTypes(t, messages[1]), []string{"server_tool_use", "tool_use", "tool_use"}; !slices.Equal(got, want) {
		t.Fatalf("assistant blocks = %q, want %q", got, want)
	}
	if got := claudetest.Path(t, messages[1], "content", 0, "id"); got != recordedServerTool {
		t.Fatalf("replayed server tool use = %v, want the call whose result is still pending", got)
	}
	results := claudetest.Path(t, messages[2], "content").([]any)
	if got := blockTypes(t, messages[2]); !slices.Equal(got, []string{"tool_result", "tool_result"}) {
		t.Fatalf("follow-up user message must hold only tool_result blocks: %q", got)
	}
	if claudetest.Path(t, results, 0, "tool_use_id") != "toolu_016Svyn26BepdS8J57ozu9MQ" || claudetest.Path(t, results, 1, "tool_use_id") != "toolu_01G76beUaRnzMRutZVXe4ioi" {
		t.Fatalf("results = %s", claudetest.Encode(t, results))
	}
	wantTokens := []usage.Tokens{{Input: 4, Output: 392, CacheWrite: 4077}, {Input: 2, Output: 657, CacheWrite: 6012}}
	for i, want := range wantTokens {
		if got := rec.turns[i].Usage.Tokens[model]; got != want {
			t.Fatalf("turn %d usage = %+v, want %+v", i+1, got, want)
		}
	}
	if got, want := rec.total().ContainerTime(), rec.turns[0].Duration+rec.turns[1].Duration; got != want {
		t.Fatalf("container time = %v, want both turns (%v)", got, want)
	}
}

func TestDeferredCodeExecutionResultIsKeptInHistory(t *testing.T) {
	replies := claudetest.Recorded(t, "recorded_code_execution.sse")
	paused := strings.Replace(replies[1], `"stop_reason":"end_turn"`, `"stop_reason":"pause_turn"`, 1)
	srv := claudetest.New(t, replies[0], paused, answerTurn())
	if _, err := newAgent(srv, testConfig()).Run(context.Background(), sandboxRequest(&recorder{})); err != nil {
		t.Fatal(err)
	}
	messages := claudetest.Path(t, body(t, srv, 2), "messages").([]any)
	if len(messages) != 4 {
		t.Fatalf("history = %s", claudetest.Encode(t, messages))
	}
	if got, want := blockTypes(t, messages[3]), []string{"bash_code_execution_tool_result", "text"}; !slices.Equal(got, want) {
		t.Fatalf("continued assistant blocks = %q, want %q", got, want)
	}
	if got := claudetest.Path(t, messages[3], "content", 0, "tool_use_id"); got != recordedServerTool || claudetest.Path(t, messages[1], "content", 0, "id") != recordedServerTool {
		t.Fatalf("deferred result answers %v, want %s from the previous assistant message", got, recordedServerTool)
	}
}

func withFallbackAfterServerCall(t *testing.T, reply string) string {
	t.Helper()
	const firstToolUse = "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":2,"
	fallback := "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"fallback\",\"from\":{\"model\":\"" + model + "\"},\"to\":{\"model\":\"claude-opus-5\"}}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n"
	shifted := strings.ReplaceAll(strings.ReplaceAll(reply, `"index":2`, `"index":3`), `"index":1`, `"index":2`)
	if !strings.Contains(shifted, firstToolUse) {
		t.Fatal("recorded reply changed shape")
	}
	return strings.Replace(shifted, firstToolUse, fallback+firstToolUse, 1)
}

func TestDeferredResultPairsServerCallBeforeFallback(t *testing.T) {
	replies := claudetest.Recorded(t, "recorded_code_execution.sse")
	paused := strings.Replace(replies[1], `"stop_reason":"end_turn"`, `"stop_reason":"pause_turn"`, 1)
	srv := claudetest.New(t, withFallbackAfterServerCall(t, replies[0]), paused, answerTurn())
	rec := &recorder{}
	result, err := newAgent(srv, testConfig()).Run(context.Background(), sandboxRequest(rec))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rec.steps, []string{"Probed sandbox, unpacked repo"}) || len(result.Passages) != 2 {
		t.Fatalf("steps = %q, passages = %+v", rec.steps, result.Passages)
	}
	second := claudetest.Path(t, body(t, srv, 1), "messages").([]any)
	if got, want := blockTypes(t, second[1]), []string{"fallback", "tool_use", "tool_use"}; !slices.Equal(got, want) {
		t.Fatalf("assistant blocks before the result arrived = %q, want %q: an unpaired server call before a fallback is dropped", got, want)
	}
	third := claudetest.Path(t, body(t, srv, 2), "messages").([]any)
	if len(third) != 4 {
		t.Fatalf("history = %s", claudetest.Encode(t, third))
	}
	if got, want := blockTypes(t, third[1]), []string{"server_tool_use", "fallback", "tool_use", "tool_use"}; !slices.Equal(got, want) {
		t.Fatalf("assistant blocks after the deferred result = %q, want %q", got, want)
	}
	if got, want := blockTypes(t, third[3]), []string{"bash_code_execution_tool_result", "text"}; !slices.Equal(got, want) {
		t.Fatalf("continued assistant blocks = %q, want %q", got, want)
	}
	if claudetest.Path(t, third[1], "content", 0, "id") != recordedServerTool || claudetest.Path(t, third[3], "content", 0, "tool_use_id") != recordedServerTool {
		t.Fatalf("the deferred result must answer the replayed call %s: %s", recordedServerTool, claudetest.Encode(t, third))
	}
}

func TestSandboxAnswerSkipsNarrationBetweenExecutions(t *testing.T) {
	srv := claudetest.New(t, claudetest.Message("msg_1", model, claudetest.Usage{Input: 500, Output: 90}).
		Text("Let me unpack the archive.").
		ServerToolUse("srvtoolu_1", "tar -xzf repo.tar.gz").
		BashResult("srvtoolu_1", "").
		Text("Now let me grep for the call.").
		ServerToolUse("srvtoolu_2", "grep -rn Hello repo").
		BashResult("srvtoolu_2", "repo/greet.go:7: Hello\n").
		Text("Hello trims the name (greet.go:7).").
		Text(" Nothing else calls it.").
		Stop("end_turn"))
	req := sandboxRequest(&recorder{})
	result, err := newAgent(srv, testConfig()).Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if want := []Passage{{Text: "Hello trims the name (greet.go:7)."}, {Text: " Nothing else calls it."}}; !reflect.DeepEqual(result.Passages, want) {
		t.Fatalf("passages = %+v, want %+v", result.Passages, want)
	}
}

func TestCodeExecutionRequestsCountServerToolBlocks(t *testing.T) {
	tests := []struct {
		fixture string
		want    []int64
	}{
		{"recorded_code_execution.sse", []int64{1, 0}},
		{"recorded_server_iterations.sse", []int64{13}},
		{"recorded_text_editor_thinking.sse", []int64{4}},
	}
	for _, tt := range tests {
		t.Run(tt.fixture, func(t *testing.T) {
			srv := claudetest.New(t, claudetest.Recorded(t, tt.fixture)...)
			rec := &recorder{}
			if _, err := newAgent(srv, testConfig()).Run(context.Background(), sandboxRequest(rec)); err != nil {
				t.Fatal(err)
			}
			var got []int64
			for _, turn := range rec.turns {
				got = append(got, turn.Usage.CodeExecutionRequests)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("code execution requests per turn = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFailedFirstAttemptWithUploadsCountsContainerTime(t *testing.T) {
	srv := claudetest.New(t, claudetest.Message("msg_bad", model, claudetest.Usage{Input: 900}).Fail("overloaded_error"), answerTurn())
	rec := &recorder{}
	req := rec.request("hi")
	req.Files = []string{"file_archive"}
	if _, err := newAgent(srv, testConfig()).Run(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if got, want := rec.total().ContainerTime(), rec.turns[0].Duration+rec.turns[1].Duration; got != want || got <= 0 {
		t.Fatalf("container time = %v, want %v: files preload a container on every attempt", got, want)
	}
}

func TestFallbacksCanBeDisabled(t *testing.T) {
	srv := claudetest.New(t, answerTurn())
	cfg := testConfig()
	cfg.Fallbacks = false
	cfg.Effort = "high"
	if _, err := newAgent(srv, cfg).Run(context.Background(), Request{Prompt: "hi"}); err != nil {
		t.Fatal(err)
	}
	req := srv.Requests()[0]
	sent := req.JSON(t)
	if _, ok := sent["fallbacks"]; ok || req.Header.Get("Anthropic-Beta") != "" {
		t.Fatalf("fallbacks sent: %v / %q", sent["fallbacks"], req.Header.Get("Anthropic-Beta"))
	}
	if _, ok := sent["tools"]; ok {
		t.Fatalf("tools sent without any tool: %v", sent["tools"])
	}
	if got := claudetest.Encode(t, sent["output_config"]); got != `{"effort":"high"}` {
		t.Fatalf("output_config = %s", got)
	}
}

func TestPauseTurnContinues(t *testing.T) {
	paused := claudetest.Message("msg_1", model, claudetest.Usage{Input: 500, Output: 50}).
		Text("Working on it.").
		ServerToolUse("srvtoolu_slow", "make test").
		Container("container_slow").
		Stop("pause_turn")
	done := claudetest.Message("msg_2", model, claudetest.Usage{Input: 600, Output: 40}).
		BashResult("srvtoolu_slow", "ok\n").
		Text(" Tests pass.").
		Container("container_slow").
		Stop("end_turn")
	srv := claudetest.New(t, paused, done)
	rec := &recorder{}
	req := rec.request("Run tests.")
	req.CodeExecution = true
	result, err := newAgent(srv, testConfig()).Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if want := []Passage{{Text: " Tests pass."}}; !reflect.DeepEqual(result.Passages, want) {
		t.Fatalf("passages = %+v, want only the text after the last server tool block", result.Passages)
	}
	second := body(t, srv, 1)
	if got := claudetest.Encode(t, second["container"]); got != `"container_slow"` {
		t.Fatalf("continuation container = %s, want the paused turn's container", got)
	}
	messages := claudetest.Path(t, second, "messages").([]any)
	if len(messages) != 2 || claudetest.Path(t, messages, 1, "role") != "assistant" {
		t.Fatalf("continuation must end with the paused assistant turn: %s", claudetest.Encode(t, messages))
	}
	total := rec.total()
	if total.CodeExecutionRequests != 1 || total.ContainerTime() != rec.turns[0].Duration+rec.turns[1].Duration {
		t.Fatalf("code execution requests = %d, container time = %v", total.CodeExecutionRequests, total.ContainerTime())
	}
	if got := claudetest.Encode(t, claudetest.Path(t, messages, 1, "content", 1)); got != `{"id":"srvtoolu_slow","input":{"command":"make test"},"name":"bash_code_execution","type":"server_tool_use"}` {
		t.Fatalf("paused server tool use = %s", got)
	}
}

func TestPauseTurnIsCapped(t *testing.T) {
	var replies []string
	for range maxPauses + 1 {
		replies = append(replies, claudetest.Message("msg", model, claudetest.Usage{Input: 1, Output: 1}).Text("...").Stop("pause_turn"))
	}
	srv := claudetest.New(t, replies...)
	cfg := testConfig()
	cfg.MaxTurns = 60
	_, err := newAgent(srv, cfg).Run(context.Background(), Request{Prompt: "hi"})
	if err == nil || !strings.Contains(err.Error(), "paused 10 times") || len(srv.Requests()) != maxPauses+1 {
		t.Fatalf("err = %v after %d requests", err, len(srv.Requests()))
	}
}

func TestPauseCapCountsOnlyConsecutivePauses(t *testing.T) {
	pause := claudetest.Message("msg", model, claudetest.Usage{Input: 1, Output: 1}).Text("...").Stop("pause_turn")
	progress := claudetest.Message("msg", model, claudetest.Usage{Input: 1, Output: 1}).ToolUse("toolu_p", "report_progress", `{"step":"Still testing"}`).Stop("tool_use")
	var replies []string
	for range 2 {
		for range maxPauses {
			replies = append(replies, pause)
		}
		replies = append(replies, progress)
	}
	replies = append(replies, answerTurn())
	srv := claudetest.New(t, replies...)
	cfg := testConfig()
	cfg.MaxTurns = len(replies)
	rec := &recorder{}
	if _, err := newAgent(srv, cfg).Run(context.Background(), rec.request("hi")); err != nil {
		t.Fatalf("err = %v after %d requests, want %d pauses split by a tool call accepted", err, len(srv.Requests()), 2*maxPauses)
	}
	if len(srv.Requests()) != len(replies) {
		t.Fatalf("requests = %d, want %d", len(srv.Requests()), len(replies))
	}
}

func TestStopReasonsThatFail(t *testing.T) {
	tests := []struct {
		name  string
		reply string
		want  string
	}{
		{"refusal", claudetest.Message("m", model, claudetest.Usage{Input: 412}).Refusal("cyber"), "claude declined the request (cyber)"},
		{"max tokens", claudetest.Message("m", model, claudetest.Usage{Input: 1, Output: 64000}).Text("long").Stop("max_tokens"), "claude hit max_tokens (64000)"},
		{"context window", claudetest.Message("m", model, claudetest.Usage{Input: 1}).Stop("model_context_window_exceeded"), "claude ran out of context window"},
		{"unknown", claudetest.Message("m", model, claudetest.Usage{Input: 1}).Stop("compaction"), `claude stopped with unexpected reason "compaction"`},
		{"tool use without client tools", claudetest.Message("m", model, claudetest.Usage{Input: 1}).ServerToolUse("srvtoolu_x", "ls").Stop("tool_use"), "claude stopped for tool use without calling a client tool"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := claudetest.New(t, tt.reply)
			rec := &recorder{}
			_, err := newAgent(srv, testConfig()).Run(context.Background(), rec.request("hi"))
			if err == nil || err.Error() != tt.want {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
			if len(srv.Requests()) != 1 || len(rec.turns) != 1 {
				t.Fatalf("requests = %d, turns = %d", len(srv.Requests()), len(rec.turns))
			}
		})
	}
}

func TestRefusalErrorCarriesCategory(t *testing.T) {
	srv := claudetest.New(t, claudetest.Message("m", model, claudetest.Usage{Input: 412}).Refusal("bio"))
	_, err := newAgent(srv, testConfig()).Run(context.Background(), Request{Prompt: "hi"})
	var refusal *RefusalError
	if !errors.As(err, &refusal) || refusal.Category != "bio" {
		t.Fatalf("err = %#v", err)
	}
	if (&RefusalError{}).Error() != "claude declined the request" {
		t.Fatal("refusal without category")
	}
}

func TestTransientStreamFailuresAreRetried(t *testing.T) {
	tests := []struct {
		name   string
		broken string
	}{
		{"overloaded mid-stream", claudetest.Message("msg_bad", model, claudetest.Usage{Input: 900}).Text("Partial").Fail("overloaded_error")},
		{"api error mid-stream", claudetest.Message("msg_bad", model, claudetest.Usage{Input: 900}).Fail("api_error")},
		{"truncated after message_delta", claudetest.Message("msg_bad", model, claudetest.Usage{Input: 900}).Text("Partial").Truncated()},
		{"empty body", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := claudetest.New(t, tt.broken, answerTurn())
			rec := &recorder{}
			result, err := newAgent(srv, testConfig()).Run(context.Background(), rec.request("Summarize issue #5."))
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Passages) == 0 || result.Passages[0].Text != "Alice asked for a version bump." {
				t.Fatalf("result = %+v", result)
			}
			requests := srv.Requests()
			if len(requests) != 2 || string(requests[0].Body) != string(requests[1].Body) {
				t.Fatalf("want the same turn resent once, got %d requests", len(requests))
			}
			if len(rec.turns) != 2 || rec.turns[0].Err == nil || rec.turns[1].Attempt != 2 || rec.turns[1].Number != 1 {
				t.Fatalf("turns = %+v", rec.turns)
			}
		})
	}
}

func failingThen(t *testing.T, failures int, failure claudetest.Reply, then ...string) *claudetest.Server {
	t.Helper()
	var mu sync.Mutex
	return claudetest.NewResponder(t, func(context.Context, claudetest.Request) claudetest.Reply {
		mu.Lock()
		defer mu.Unlock()
		if failures > 0 {
			failures--
			return failure
		}
		if len(then) == 0 {
			return claudetest.Unscripted()
		}
		reply := then[0]
		then = then[1:]
		return claudetest.SSE(reply)
	})
}

func TestTransientHTTPErrorsAreRetried(t *testing.T) {
	tests := []struct {
		name  string
		reply claudetest.Reply
	}{
		{"overloaded", claudetest.Error(529, "overloaded_error", "Overloaded")},
		{"internal error", claudetest.Error(http.StatusInternalServerError, "api_error", "Internal server error")},
		{"unavailable", claudetest.Error(http.StatusServiceUnavailable, "api_error", "Service unavailable")},
		{"request timeout", claudetest.Error(http.StatusRequestTimeout, "timeout_error", "Request timeout")},
		{"conflict", claudetest.Error(http.StatusConflict, "conflict_error", "Conflict")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := failingThen(t, maxAttempts-1, tt.reply, answerTurn())
			rec := &recorder{}
			result, err := newAgent(srv, testConfig()).Run(context.Background(), rec.request("Summarize issue #5."))
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Passages) == 0 || result.Passages[0].Text != "Alice asked for a version bump." {
				t.Fatalf("result = %+v", result)
			}
			requests := srv.Requests()
			if len(requests) != maxAttempts || string(requests[0].Body) != string(requests[maxAttempts-1].Body) {
				t.Fatalf("want the same turn resent until it succeeds, got %d requests", len(requests))
			}
			if len(rec.turns) != maxAttempts || rec.turns[0].Err == nil || rec.turns[maxAttempts-1].Attempt != maxAttempts {
				t.Fatalf("turns = %+v", rec.turns)
			}
		})
	}
}

func TestTransientHTTPRetriesAreBounded(t *testing.T) {
	srv := failingThen(t, maxAttempts, claudetest.Error(529, "overloaded_error", "Overloaded"), answerTurn())
	_, err := newAgent(srv, testConfig()).Run(context.Background(), Request{Prompt: "hi"})
	if err == nil || !strings.Contains(err.Error(), "claude turn 1: ") || !strings.Contains(err.Error(), "529") || len(srv.Requests()) != maxAttempts {
		t.Fatalf("err = %v after %d requests", err, len(srv.Requests()))
	}
}

func TestFailedAttemptUsageIsCounted(t *testing.T) {
	srv := claudetest.New(t, claudetest.Message("msg_bad", model, claudetest.Usage{Input: 900}).Fail("overloaded_error"), answerTurn())
	rec := &recorder{}
	if _, err := newAgent(srv, testConfig()).Run(context.Background(), rec.request("hi")); err != nil {
		t.Fatal(err)
	}
	if got := rec.total().Tokens[model].Input; got != 1200 {
		t.Fatalf("input tokens = %d, want the failed attempt's 900 plus 300", got)
	}
}

func TestRetriesAreBounded(t *testing.T) {
	overloaded := claudetest.Message("m", model, claudetest.Usage{Input: 1}).Fail("overloaded_error")
	srv := claudetest.New(t, overloaded, overloaded, overloaded, answerTurn())
	_, err := newAgent(srv, testConfig()).Run(context.Background(), Request{Prompt: "hi"})
	if err == nil || !strings.Contains(err.Error(), "claude turn 1: stream error: ") || !strings.Contains(err.Error(), `"type":"overloaded_error"`) || len(srv.Requests()) != maxAttempts {
		t.Fatalf("err = %v after %d requests", err, len(srv.Requests()))
	}
}

func TestPermanentErrorsAreNotRetried(t *testing.T) {
	tests := []struct {
		name    string
		replies []string
		want    string
	}{
		{"invalid request mid-stream", []string{claudetest.Message("m", model, claudetest.Usage{Input: 1}).Fail("invalid_request_error")}, "stream error: POST "},
		{"http 400", nil, "400 Bad Request"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := claudetest.New(t, tt.replies...)
			_, err := newAgent(srv, testConfig()).Run(context.Background(), Request{Prompt: "hi"})
			if err == nil || !strings.Contains(err.Error(), tt.want) || len(srv.Requests()) != 1 {
				t.Fatalf("err = %v after %d requests", err, len(srv.Requests()))
			}
		})
	}
	for status, kind := range map[int]string{
		http.StatusUnauthorized:    "authentication_error",
		http.StatusNotFound:        "not_found_error",
		http.StatusTooManyRequests: "rate_limit_error",
	} {
		srv := failingThen(t, maxAttempts, claudetest.Error(status, kind, "no"), answerTurn())
		_, err := newAgent(srv, testConfig()).Run(context.Background(), Request{Prompt: "hi"})
		if err == nil || len(srv.Requests()) != 1 {
			t.Errorf("http %d: err = %v after %d requests, want no turn-level retry", status, err, len(srv.Requests()))
		}
	}
}

func TestCancelledContextIsNotRetried(t *testing.T) {
	srv := claudetest.New(t, claudetest.Message("m", model, claudetest.Usage{Input: 1}).Fail("overloaded_error"), answerTurn())
	ctx, cancel := context.WithCancel(context.Background())
	_, err := newAgent(srv, testConfig()).Run(ctx, Request{Prompt: "hi", OnTurn: func(Turn) { cancel() }})
	if err == nil || len(srv.Requests()) != 1 {
		t.Fatalf("err = %v after %d requests", err, len(srv.Requests()))
	}
}

func TestStopsBeforeRunningToolsOnceTheContextIsCancelled(t *testing.T) {
	srv := claudetest.New(t, toolTurn(), answerTurn())
	cause := errors.New("job budget of $0.02 reached")
	ctx, cancel := context.WithCancelCause(context.Background())
	rec := &recorder{}
	req := rec.request("hi")
	req.OnTurn = func(Turn) { cancel(cause) }
	_, err := newAgent(srv, testConfig()).Run(ctx, req)
	if !errors.Is(err, cause) || len(srv.Requests()) != 1 || len(rec.steps) != 0 {
		t.Fatalf("err = %v after %d requests, steps = %q", err, len(srv.Requests()), rec.steps)
	}
}

func TestMaxTurns(t *testing.T) {
	loop := claudetest.Message("m", model, claudetest.Usage{Input: 1}).ToolUse("toolu_p", "report_progress", `{"step":"again"}`).Stop("tool_use")
	srv := claudetest.New(t, loop, loop, loop)
	cfg := testConfig()
	cfg.MaxTurns = 2
	rec := &recorder{}
	_, err := newAgent(srv, cfg).Run(context.Background(), rec.request("hi"))
	if err == nil || err.Error() != "claude did not finish within 2 turns" || len(srv.Requests()) != 2 {
		t.Fatalf("err = %v after %d requests", err, len(srv.Requests()))
	}
}

func TestToolFailuresBecomeErrorResults(t *testing.T) {
	calls := claudetest.Message("m", model, claudetest.Usage{Input: 1}).
		ToolUse("toolu_unknown", "delete_repo", `{}`).
		ToolUse("toolu_bad", "report_progress", `{"step":""}`).
		ToolUse("toolu_good", "report_progress", `{"step":"Fine"}`).
		Stop("tool_use")
	srv := claudetest.New(t, calls, answerTurn())
	rec := &recorder{}
	if _, err := newAgent(srv, testConfig()).Run(context.Background(), rec.request("hi")); err != nil {
		t.Fatal(err)
	}
	results := claudetest.Path(t, body(t, srv, 1), "messages", 2, "content").([]any)
	want := []string{
		`{"content":[{"text":"unknown tool delete_repo","type":"text"}],"is_error":true,"tool_use_id":"toolu_unknown","type":"tool_result"}`,
		`{"content":[{"text":"step is required","type":"text"}],"is_error":true,"tool_use_id":"toolu_bad","type":"tool_result"}`,
		`{"content":[{"text":"ok","type":"text"}],"is_error":false,"tool_use_id":"toolu_good","type":"tool_result"}`,
	}
	if len(results) != len(want) {
		t.Fatalf("results = %s", claudetest.Encode(t, results))
	}
	for i := range want {
		if got := claudetest.Encode(t, results[i]); got != want[i] {
			t.Errorf("result %d = %s, want %s", i, got, want[i])
		}
	}
}

func TestCitationsCanBeDisabled(t *testing.T) {
	srv := claudetest.New(t, toolTurn(), answerTurn())
	rec := &recorder{}
	req := rec.request("hi")
	req.Citations = false
	if _, err := newAgent(srv, testConfig()).Run(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	thread := claudetest.Encode(t, claudetest.Path(t, body(t, srv, 1), "messages", 2, "content", 1))
	if strings.Contains(thread, `"enabled":true`) || strings.Count(thread, `"citations":{"enabled":false}`) != 2 {
		t.Fatalf("thread result = %s", thread)
	}
}

func TestServerSideFallbackTurn(t *testing.T) {
	declined := claudetest.Message("msg_1", model, claudetest.Usage{Input: 400, Output: 30}).
		Thinking("").
		ToolUse("toolu_old", "report_progress", `{"step":"declined model step"}`).
		Fallback(model, "claude-opus-5", "cyber").
		Thinking("").
		Text("Continuing.").
		ToolUse("toolu_new", "report_progress", `{"step":"fallback step"}`).
		Iteration("message", model, claudetest.Usage{Input: 535, Output: 20}).
		Iteration("fallback_message", "claude-opus-5", claudetest.Usage{Input: 400, Output: 30}).
		Stop("tool_use")
	done := claudetest.Message("msg_2", "claude-opus-5", claudetest.Usage{Input: 50, Output: 10}).
		Text("Done.").
		Iteration("fallback_message", "claude-opus-5", claudetest.Usage{Input: 50, Output: 10}).
		Stop("end_turn")
	srv := claudetest.New(t, declined, done)
	rec := &recorder{}
	if _, err := newAgent(srv, testConfig()).Run(context.Background(), rec.request("hi")); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rec.steps, []string{"fallback step"}) {
		t.Fatalf("steps = %q, want only the tool call after the fallback block", rec.steps)
	}
	messages := claudetest.Path(t, body(t, srv, 1), "messages").([]any)
	var kinds []string
	for _, b := range claudetest.Path(t, messages, 1, "content").([]any) {
		kinds = append(kinds, claudetest.Path(t, b, "type").(string))
	}
	if want := []string{"fallback", "thinking", "text", "tool_use"}; !slices.Equal(kinds, want) {
		t.Fatalf("assistant blocks = %q, want %q", kinds, want)
	}
	if results := claudetest.Path(t, messages, 2, "content").([]any); len(results) != 1 || claudetest.Path(t, results, 0, "tool_use_id") != "toolu_new" {
		t.Fatalf("results = %s", claudetest.Encode(t, results))
	}
	if rec.turns[0].Model != "claude-opus-5" {
		t.Fatalf("turn model = %q", rec.turns[0].Model)
	}
	total := rec.total()
	want := map[string]usage.Tokens{model: {Input: 535, Output: 20}, "claude-opus-5": {Input: 450, Output: 40}}
	if !reflect.DeepEqual(total.Tokens, want) {
		t.Fatalf("usage = %+v, want %+v", total.Tokens, want)
	}
}

func TestTurnsReportTheFallback(t *testing.T) {
	declinedAt := func(category string) string {
		return claudetest.Message("msg_2", model, claudetest.Usage{Input: 300, Output: 156, CacheWrite: 3879}).
			Fallback(model, "claude-opus-4-8", category).
			Thinking("").
			Text("Continuing.").
			ToolUse("toolu_progress", "report_progress", `{"step":"Checking the fix"}`).
			Iteration("message", model, claudetest.Usage{Input: 2, Output: 126, CacheWrite: 3879}).
			Iteration("fallback_message", "claude-opus-4-8", claudetest.Usage{Input: 4, Output: 30, CacheWrite: 5295}).
			Stop("tool_use")
	}
	stayed := claudetest.Message("msg_3", "claude-opus-4-8", claudetest.Usage{Input: 2, Output: 10}).
		Text("Done.").
		Iteration("fallback_message", "claude-opus-4-8", claudetest.Usage{Input: 2, Output: 10}).
		Stop("end_turn")
	type report struct {
		fallback bool
		model    string
		category string
	}
	tests := []struct {
		name     string
		category string
		want     []report
	}{
		{"named category", "cyber", []report{{}, {true, model, "cyber"}, {true, "", ""}}},
		{"unnamed category", "", []report{{}, {true, model, ""}, {true, "", ""}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := claudetest.New(t, toolTurn(), declinedAt(tt.category), stayed)
			rec := &recorder{}
			if _, err := newAgent(srv, testConfig()).Run(context.Background(), rec.request("hi")); err != nil {
				t.Fatal(err)
			}
			var got []report
			for _, turn := range rec.turns {
				got = append(got, report{turn.Fallback, turn.DeclinedModel, turn.DeclineCategory})
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("turns = %+v, want %+v", got, tt.want)
			}
			if tokens := rec.total().Tokens; tokens[model].Output != 120+126 || tokens["claude-opus-4-8"].Output != 30+10 {
				t.Fatalf("usage = %+v, want the declined iteration on %s and the rest on the fallback", tokens, model)
			}
		})
	}
}

func TestRecordedWireTurn(t *testing.T) {
	fixture, err := os.ReadFile("testdata/stream_tool_turn.sse")
	if err != nil {
		t.Fatal(err)
	}
	srv := claudetest.New(t, string(fixture), answerTurn())
	rec := &recorder{}
	req := rec.request("Review this PR.")
	req.CodeExecution = true
	if _, err := newAgent(srv, testConfig()).Run(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rec.steps, []string{"Reading VERSION"}) {
		t.Fatalf("steps = %q", rec.steps)
	}
	second := body(t, srv, 1)
	var kinds []string
	for _, b := range claudetest.Path(t, second, "messages", 1, "content").([]any) {
		kinds = append(kinds, claudetest.Path(t, b, "type").(string))
	}
	want := []string{"thinking", "text", "server_tool_use", "bash_code_execution_tool_result", "server_tool_use", "text_editor_code_execution_tool_result", "server_tool_use", "bash_code_execution_tool_result", "text", "tool_use", "tool_use"}
	if !slices.Equal(kinds, want) {
		t.Fatalf("assistant blocks = %q", kinds)
	}
	results := claudetest.Path(t, second, "messages", 2, "content").([]any)
	if len(results) != 2 || claudetest.Path(t, results, 0, "tool_use_id") != "toolu_01Progress" || claudetest.Path(t, results, 1, "tool_use_id") != "toolu_01Thread" {
		t.Fatalf("results = %s", claudetest.Encode(t, results))
	}
	if got := claudetest.Encode(t, second["container"]); got != `"container_011CProbe"` {
		t.Fatalf("container = %s, want the recorded container id", got)
	}
	recorded := rec.turns[0].Usage
	if got := recorded.Tokens[model]; got != (usage.Tokens{Input: 1834, Output: 412, CacheWrite: 1500}) {
		t.Fatalf("usage = %+v", got)
	}
	if recorded.CodeExecutionRequests != 3 || recorded.ContainerTime() != rec.turns[0].Duration {
		t.Fatalf("code execution requests = %d, container time = %v", recorded.CodeExecutionRequests, recorded.ContainerTime())
	}
	wantCost := (1834*4.0+412*20.0+1500*5.0)/1_000_000 + (5.0/60)*0.05
	if got := recorded.Cost().USD; math.Abs(got-wantCost) > 1e-9 {
		t.Fatalf("cost = %v, want %v: cache writes at the 5-minute rate plus one 5-minute container", got, wantCost)
	}
}
