package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"git.opengrind.org/open-grind/claude-bot/internal/agent"
)

type Stepper interface {
	Step(title string)
}

func Progress(s Stepper) agent.Tool {
	return agent.Tool{
		Name: "report_progress",
		Description: "Show the requester a one-line status for the step you are starting, in under 10 words, " +
			`for example "Reading the review comments". Call it before each long step. It returns nothing useful.`,
		Properties: map[string]any{
			"step": map[string]any{"type": "string", "description": "Short description of the step you are starting."},
		},
		Required: []string{"step"},
		Run: func(_ context.Context, input json.RawMessage) (agent.Output, error) {
			var in struct {
				Step *string `json:"step"`
			}
			if err := decodeInput(input, &in); err != nil {
				return agent.Output{}, err
			}
			if in.Step == nil || strings.TrimSpace(*in.Step) == "" {
				return agent.Output{}, errors.New("step must be a non-empty string")
			}
			s.Step(*in.Step)
			return agent.Output{Text: "ok"}, nil
		},
	}
}
