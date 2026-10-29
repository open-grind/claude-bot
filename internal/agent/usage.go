package agent

import (
	"cmp"
	"slices"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"

	"git.opengrind.org/open-grind/claude-bot/internal/usage"
)

func turnUsage(msg *anthropic.BetaMessage, elapsed time.Duration, container string) usage.Report {
	var r usage.Report
	if container != "" {
		r.AddContainerTime(container, elapsed)
	}
	if msg.ID == "" {
		return r
	}
	addTokens(&r, msg)
	r.CodeExecutionRequests = codeExecutionRequests(msg.Content)
	return r
}

func addTokens(r *usage.Report, msg *anthropic.BetaMessage) {
	u := msg.Usage
	if !servedByFallback(u.Iterations) {
		r.AddTokens(string(msg.Model), usage.Tokens{
			Input:      u.InputTokens,
			Output:     u.OutputTokens,
			CacheWrite: u.CacheCreationInputTokens,
			CacheRead:  u.CacheReadInputTokens,
		})
		return
	}
	for _, it := range u.Iterations {
		if it.Type == "message" || it.Type == "fallback_message" {
			r.AddTokens(cmp.Or(string(it.Model), string(msg.Model)), usage.Tokens{
				Input:      it.InputTokens,
				Output:     it.OutputTokens,
				CacheWrite: it.CacheCreationInputTokens,
				CacheRead:  it.CacheReadInputTokens,
			})
		}
	}
}

func codeExecutionRequests(blocks []anthropic.BetaContentBlockUnion) int64 {
	var n int64
	for _, b := range blocks {
		if b.Type == "server_tool_use" && runsCode(anthropic.BetaServerToolUseBlockName(b.Name)) {
			n++
		}
	}
	return n
}

func runsCode(name anthropic.BetaServerToolUseBlockName) bool {
	return name == anthropic.BetaServerToolUseBlockNameBashCodeExecution || name == anthropic.BetaServerToolUseBlockNameTextEditorCodeExecution
}

func servedByFallback(iterations anthropic.BetaIterationsUsage) bool {
	return slices.ContainsFunc(iterations, func(it anthropic.BetaIterationsUsageItemUnion) bool { return it.Type == "fallback_message" })
}

func firstDecline(blocks []anthropic.BetaContentBlockUnion) (model, category string) {
	i := slices.IndexFunc(blocks, isFallback)
	if i < 0 {
		return "", ""
	}
	return string(blocks[i].From.Model), string(blocks[i].Trigger.Category)
}
