package agent

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2"
)

func decodeBlocks(t *testing.T, raw ...string) []anthropic.BetaContentBlockUnion {
	t.Helper()
	blocks := make([]anthropic.BetaContentBlockUnion, len(raw))
	for i, r := range raw {
		if err := json.Unmarshal([]byte(r), &blocks[i]); err != nil {
			t.Fatalf("block %d: %v", i, err)
		}
	}
	return blocks
}

func describe(blocks []anthropic.BetaContentBlockUnion) []string {
	out := make([]string, len(blocks))
	for i, b := range blocks {
		out[i] = b.Type + ":" + b.ID + b.ToolUseID + b.Text
	}
	return out
}

const (
	thinking       = `{"type":"thinking","thinking":"","signature":"sig"}`
	redacted       = `{"type":"redacted_thinking","data":"opaque"}`
	connector      = `{"type":"connector_text","text":"narration"}`
	text           = `{"type":"text","text":"partial"}`
	oldToolUse     = `{"type":"tool_use","id":"toolu_old","name":"report_progress","input":{"step":"x"}}`
	pairedServer   = `{"type":"server_tool_use","id":"srvtoolu_done","name":"bash_code_execution","input":{"command":"ls"}}`
	pairedResult   = `{"type":"bash_code_execution_tool_result","tool_use_id":"srvtoolu_done","content":{"type":"bash_code_execution_result","stdout":"","stderr":"","return_code":0,"content":[]}}`
	unpairedServer = `{"type":"server_tool_use","id":"srvtoolu_open","name":"bash_code_execution","input":{"command":"make"}}`
	firstFallback  = `{"type":"fallback","from":{"model":"claude-opus-5-5"},"to":{"model":"claude-opus-5"}}`
	secondFallback = `{"type":"fallback","from":{"model":"claude-opus-5"},"to":{"model":"claude-opus-4-8"}}`
	newToolUse     = `{"type":"tool_use","id":"toolu_new","name":"get_thread","input":{}}`
	laterUnpaired  = `{"type":"server_tool_use","id":"srvtoolu_late","name":"bash_code_execution","input":{"command":"go test"}}`
	openResult     = `{"type":"bash_code_execution_tool_result","tool_use_id":"srvtoolu_open","content":{"type":"bash_code_execution_result","stdout":"","stderr":"","return_code":0,"content":[]}}`
)

func answeredIn(t *testing.T, raw ...[]string) map[string]bool {
	t.Helper()
	exchanges := make([]exchange, len(raw))
	for i, blocks := range raw {
		exchanges[i] = exchange{reply: &anthropic.BetaMessage{Content: decodeBlocks(t, blocks...)}}
	}
	return serverResults(exchanges)
}

func TestPruneBeforeFallback(t *testing.T) {
	tests := []struct {
		name  string
		in    []string
		later []string
		want  []string
	}{
		{
			"no fallback keeps everything",
			[]string{thinking, text, oldToolUse, unpairedServer}, nil,
			[]string{"thinking:", "text:partial", "tool_use:toolu_old", "server_tool_use:srvtoolu_open"},
		},
		{
			"drops reasoning, client calls and unpaired server calls before the fallback",
			[]string{thinking, redacted, connector, text, oldToolUse, pairedServer, pairedResult, unpairedServer, firstFallback, thinking, text, newToolUse, laterUnpaired}, nil,
			[]string{"text:partial", "server_tool_use:srvtoolu_done", "bash_code_execution_tool_result:srvtoolu_done", "fallback:", "thinking:", "text:partial", "tool_use:toolu_new", "server_tool_use:srvtoolu_late"},
		},
		{
			"only blocks before the last fallback are pruned",
			[]string{thinking, firstFallback, thinking, oldToolUse, secondFallback, thinking, newToolUse}, nil,
			[]string{"fallback:", "fallback:", "thinking:", "tool_use:toolu_new"},
		},
		{
			"a server call answered after the fallback is paired",
			[]string{unpairedServer, firstFallback, openResult}, nil,
			[]string{"server_tool_use:srvtoolu_open", "fallback:", "bash_code_execution_tool_result:srvtoolu_open"},
		},
		{
			"a server call answered at the start of the next message is paired",
			[]string{unpairedServer, firstFallback, newToolUse}, []string{openResult, text},
			[]string{"server_tool_use:srvtoolu_open", "fallback:", "tool_use:toolu_new"},
		},
		{
			"a deferred result before a fallback is kept",
			[]string{openResult, thinking, firstFallback, text}, nil,
			[]string{"bash_code_execution_tool_result:srvtoolu_open", "fallback:", "text:partial"},
		},
		{"fallback first", []string{firstFallback, text}, nil, []string{"fallback:", "text:partial"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			answered := answeredIn(t, tt.in, tt.later)
			if got := describe(pruneBeforeFallback(decodeBlocks(t, tt.in...), answered)); !slices.Equal(got, tt.want) {
				t.Fatalf("pruned = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAnswerIsTheTextAfterTheLastServerTool(t *testing.T) {
	narration := `{"type":"text","text":"Let me unpack the archive."}`
	tests := []struct {
		name string
		in   []string
		want []string
	}{
		{"no server tools", []string{thinking, text, text}, []string{"partial", "partial"}},
		{"narration between executions is dropped", []string{narration, pairedServer, pairedResult, narration, unpairedServer, openResult, text}, []string{"partial"}},
		{"a deferred result at index 0 counts", []string{openResult, text}, []string{"partial"}},
		{"nothing after the last tool", []string{narration, pairedServer, pairedResult}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			for _, p := range answer(decodeBlocks(t, tt.in...)) {
				got = append(got, p.Text)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("answer = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestClientCallsAfterLastFallback(t *testing.T) {
	tests := []struct {
		name string
		in   []string
		want []string
	}{
		{"no fallback", []string{text, oldToolUse, unpairedServer, newToolUse}, []string{"tool_use:toolu_old", "tool_use:toolu_new"}},
		{"after fallback only", []string{oldToolUse, firstFallback, newToolUse}, []string{"tool_use:toolu_new"}},
		{"none after fallback", []string{oldToolUse, secondFallback, text}, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := describe(clientCalls(decodeBlocks(t, tt.in...))); !slices.Equal(got, tt.want) {
				t.Fatalf("calls = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAssistantTurnKeepsFallbackBlock(t *testing.T) {
	msg := anthropic.BetaMessage{Role: "assistant", Content: decodeBlocks(t, thinking, oldToolUse, firstFallback, text)}
	param := assistantTurn(&msg, nil)
	if param.OfAssistant == nil || len(param.OfAssistant.Content) != 2 {
		t.Fatalf("param = %+v", param)
	}
	encoded, err := json.Marshal(param)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"content":[{"from":{"model":"claude-opus-5-5"},"to":{"model":"claude-opus-5"},"type":"fallback"},{"text":"partial","type":"text"}],"role":"assistant"}`; string(encoded) != want {
		t.Fatalf("assistant turn = %s, want %s", encoded, want)
	}
	if len(msg.Content) != 4 {
		t.Fatal("assistantTurn mutated the response")
	}
}
