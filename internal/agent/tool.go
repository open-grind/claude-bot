package agent

import (
	"context"
	"encoding/json"

	"github.com/anthropics/anthropic-sdk-go/v2"
)

type Tool struct {
	Name        string
	Description string
	Properties  map[string]any
	Required    []string
	Run         func(ctx context.Context, input json.RawMessage) (Output, error)
}

type Output struct {
	Text    string
	Sources []Source
}

type Source struct {
	URL   string
	Title string
	Text  string
}

func toolParams(tools []Tool, codeExecution bool) []anthropic.BetaToolUnionParam {
	var params []anthropic.BetaToolUnionParam
	if codeExecution {
		params = append(params, anthropic.BetaToolUnionParam{OfCodeExecutionTool20260521: &anthropic.BetaCodeExecutionTool20260521Param{}})
	}
	for _, t := range tools {
		properties := t.Properties
		if properties == nil {
			properties = map[string]any{}
		}
		params = append(params, anthropic.BetaToolUnionParam{OfTool: &anthropic.BetaToolParam{
			Name:        t.Name,
			Description: anthropic.String(t.Description),
			InputSchema: anthropic.BetaToolInputSchemaParam{
				Properties:  properties,
				Required:    t.Required,
				ExtraFields: map[string]any{"additionalProperties": false},
			},
			Strict: anthropic.Bool(true),
		}})
	}
	return params
}

func (c *conversation) runTools(ctx context.Context, calls []anthropic.BetaContentBlockUnion) []anthropic.BetaContentBlockParamUnion {
	results := make([]anthropic.BetaContentBlockParamUnion, 0, len(calls))
	for _, call := range calls {
		results = append(results, c.runTool(ctx, call))
	}
	return results
}

func (c *conversation) runTool(ctx context.Context, call anthropic.BetaContentBlockUnion) anthropic.BetaContentBlockParamUnion {
	tool, ok := c.tools[call.Name]
	if !ok {
		return anthropic.NewBetaToolResultBlock(call.ID, "unknown tool "+call.Name, true)
	}
	out, err := tool.Run(ctx, call.Input)
	if err != nil {
		return anthropic.NewBetaToolResultBlock(call.ID, err.Error(), true)
	}
	if len(out.Sources) == 0 {
		return anthropic.NewBetaToolResultBlock(call.ID, out.Text, false)
	}
	content := make([]anthropic.BetaToolResultBlockParamContentUnion, len(out.Sources))
	for i, s := range out.Sources {
		content[i] = anthropic.BetaToolResultBlockParamContentUnion{OfSearchResult: &anthropic.BetaSearchResultBlockParam{
			Source:    s.URL,
			Title:     s.Title,
			Content:   []anthropic.BetaTextBlockParam{{Text: s.Text}},
			Citations: anthropic.BetaCitationsConfigParam{Enabled: anthropic.Bool(c.req.Citations)},
		}}
	}
	return anthropic.BetaContentBlockParamUnion{OfToolResult: &anthropic.BetaToolResultBlockParam{ToolUseID: call.ID, Content: content}}
}
