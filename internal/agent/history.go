package agent

import (
	"slices"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
)

type exchange struct {
	reply   *anthropic.BetaMessage
	results []anthropic.BetaContentBlockParamUnion
}

func (c *conversation) messages() []anthropic.BetaMessageParam {
	answered := serverResults(c.exchanges)
	messages := []anthropic.BetaMessageParam{c.first}
	for _, e := range c.exchanges {
		messages = append(messages, assistantTurn(e.reply, answered))
		if len(e.results) > 0 {
			messages = append(messages, anthropic.NewBetaUserMessage(e.results...))
		}
	}
	return messages
}

func serverResults(exchanges []exchange) map[string]bool {
	answered := map[string]bool{}
	for _, e := range exchanges {
		for _, b := range e.reply.Content {
			if b.ToolUseID != "" {
				answered[b.ToolUseID] = true
			}
		}
	}
	return answered
}

func assistantTurn(msg *anthropic.BetaMessage, answered map[string]bool) anthropic.BetaMessageParam {
	pruned := *msg
	pruned.Content = pruneBeforeFallback(msg.Content, answered)
	return pruned.ToParam()
}

func pruneBeforeFallback(blocks []anthropic.BetaContentBlockUnion, answered map[string]bool) []anthropic.BetaContentBlockUnion {
	last := lastIndex(blocks, isFallback)
	if last < 0 {
		return blocks
	}
	kept := make([]anthropic.BetaContentBlockUnion, 0, len(blocks))
	for i, b := range blocks {
		if i < last && droppedBeforeFallback(b, answered) {
			continue
		}
		kept = append(kept, b)
	}
	return kept
}

func droppedBeforeFallback(b anthropic.BetaContentBlockUnion, answered map[string]bool) bool {
	switch b.Type {
	case "thinking", "redacted_thinking", "connector_text", "tool_use":
		return true
	case "server_tool_use":
		return !answered[b.ID]
	}
	return false
}

func clientCalls(blocks []anthropic.BetaContentBlockUnion) []anthropic.BetaContentBlockUnion {
	var calls []anthropic.BetaContentBlockUnion
	for _, b := range blocks[lastIndex(blocks, isFallback)+1:] {
		if b.Type == "tool_use" {
			calls = append(calls, b)
		}
	}
	return calls
}

func answer(blocks []anthropic.BetaContentBlockUnion) []Passage {
	var out []Passage
	for _, b := range blocks[lastIndex(blocks, isServerTool)+1:] {
		if b.Type != "text" {
			continue
		}
		p := Passage{Text: b.Text}
		for _, c := range b.Citations {
			if c.Type == "search_result_location" {
				p.Sources = append(p.Sources, c.Source)
			}
		}
		out = append(out, p)
	}
	return out
}

func lastIndex(blocks []anthropic.BetaContentBlockUnion, match func(anthropic.BetaContentBlockUnion) bool) int {
	for i, b := range slices.Backward(blocks) {
		if match(b) {
			return i
		}
	}
	return -1
}

func isFallback(b anthropic.BetaContentBlockUnion) bool {
	return b.Type == "fallback"
}

func isServerTool(b anthropic.BetaContentBlockUnion) bool {
	return b.Type == "server_tool_use" || strings.HasSuffix(b.Type, "_tool_result")
}
