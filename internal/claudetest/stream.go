package claudetest

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

type Usage struct {
	Input      int64
	Output     int64
	CacheWrite int64
	CacheRead  int64
}

type Citation struct {
	Source string
	Title  string
	Text   string
	Index  int
}

type Stream struct {
	b          strings.Builder
	blocks     int
	usage      Usage
	iterations []map[string]any
	container  string
}

type object = map[string]any

func Message(id, model string, u Usage) *Stream {
	s := &Stream{usage: u}
	s.event("message_start", object{"type": "message_start", "message": object{
		"id": id, "type": "message", "role": "assistant", "model": model, "content": []any{},
		"stop_reason": nil, "stop_sequence": nil, "stop_details": nil, "container": nil,
		"usage": object{"input_tokens": u.Input, "output_tokens": 1, "cache_creation_input_tokens": u.CacheWrite, "cache_read_input_tokens": u.CacheRead},
	}})
	return s
}

func (s *Stream) Thinking(text string) *Stream {
	return s.block(object{"type": "thinking", "thinking": "", "signature": ""},
		object{"type": "thinking_delta", "thinking": text},
		object{"type": "signature_delta", "signature": "EqQBCgIYAhIMclaudetest=="})
}

func (s *Stream) Text(text string, citations ...Citation) *Stream {
	start := object{"type": "text", "text": ""}
	var deltas []object
	if len(citations) > 0 {
		start["citations"] = []any{}
	}
	for _, c := range citations {
		deltas = append(deltas, object{"type": "citations_delta", "citation": object{
			"type": "search_result_location", "cited_text": c.Text, "source": c.Source, "title": c.Title,
			"search_result_index": c.Index, "start_block_index": 0, "end_block_index": 1,
		}})
	}
	first, second := halves(text)
	deltas = append(deltas, object{"type": "text_delta", "text": first}, object{"type": "text_delta", "text": second})
	return s.block(start, deltas...)
}

func (s *Stream) ToolUse(id, name, input string) *Stream {
	return s.block(object{"type": "tool_use", "id": id, "name": name, "input": object{}}, inputDeltas(input)...)
}

func (s *Stream) ServerToolUse(id, command string) *Stream {
	input, _ := json.Marshal(object{"command": command})
	return s.block(object{"type": "server_tool_use", "id": id, "name": "bash_code_execution", "input": object{}}, inputDeltas(string(input))...)
}

func (s *Stream) BashResult(toolUseID, stdout string) *Stream {
	return s.block(object{"type": "bash_code_execution_tool_result", "tool_use_id": toolUseID, "content": object{
		"type": "bash_code_execution_result", "stdout": stdout, "stderr": "", "return_code": 0, "content": []any{},
	}})
}

func (s *Stream) Fallback(from, to, category string) *Stream {
	var named any
	if category != "" {
		named = category
	}
	return s.block(object{"type": "fallback", "from": object{"model": from}, "to": object{"model": to}, "trigger": object{"type": "refusal", "category": named}})
}

func (s *Stream) Container(id string) *Stream {
	s.container = id
	return s
}

func (s *Stream) Iteration(kind, model string, u Usage) *Stream {
	s.iterations = append(s.iterations, object{
		"type": kind, "model": model, "input_tokens": u.Input, "output_tokens": u.Output,
		"cache_creation_input_tokens": u.CacheWrite, "cache_read_input_tokens": u.CacheRead,
	})
	return s
}

func (s *Stream) Stop(reason string) string {
	s.delta(reason, nil)
	s.event("message_stop", object{"type": "message_stop"})
	return s.b.String()
}

func (s *Stream) Refusal(category string) string {
	s.delta("refusal", object{"type": "refusal", "category": category, "explanation": "This request was declined.", "recommended_model": nil})
	s.event("message_stop", object{"type": "message_stop"})
	return s.b.String()
}

func (s *Stream) Truncated() string {
	s.delta("end_turn", nil)
	return s.b.String()
}

func (s *Stream) Fail(errorType string) string {
	s.event("error", object{"type": "error", "error": object{"type": errorType, "message": "claudetest " + errorType}, "request_id": "req_claudetest"})
	return s.b.String()
}

func (s *Stream) block(start object, deltas ...object) *Stream {
	index := s.blocks
	s.blocks++
	s.event("content_block_start", object{"type": "content_block_start", "index": index, "content_block": start})
	if index == 0 {
		s.event("ping", object{"type": "ping"})
	}
	for _, d := range deltas {
		s.event("content_block_delta", object{"type": "content_block_delta", "index": index, "delta": d})
	}
	s.event("content_block_stop", object{"type": "content_block_stop", "index": index})
	return s
}

func (s *Stream) delta(reason string, details object) {
	usage := object{"output_tokens": s.usage.Output}
	if len(s.iterations) > 0 {
		usage["iterations"] = s.iterations
	}
	delta := object{"stop_reason": reason, "stop_sequence": nil, "stop_details": details}
	if s.container != "" {
		delta["container"] = object{"id": s.container, "expires_at": "2026-10-26T12:00:00Z"}
	}
	s.event("message_delta", object{"type": "message_delta", "delta": delta, "usage": usage})
}

func (s *Stream) event(name string, data object) {
	encoded, _ := json.Marshal(data)
	s.b.WriteString("event: " + name + "\ndata: " + string(encoded) + "\n\n")
}

func inputDeltas(input string) []object {
	first, second := halves(input)
	return []object{
		{"type": "input_json_delta", "partial_json": first},
		{"type": "input_json_delta", "partial_json": second},
	}
}

func halves(s string) (string, string) {
	half := len(s) / 2
	for half > 0 && !utf8.RuneStart(s[half]) {
		half--
	}
	return s[:half], s[half:]
}
