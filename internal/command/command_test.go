package command

import (
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	tests := []struct {
		text string
		want Command
	}{
		{"", Command{Name: Help}},
		{"   \n", Command{Name: Help}},
		{",", Command{Name: Help}},
		{"help", Command{Name: Help, Text: "help"}},
		{"HELP!", Command{Name: Help, Text: "HELP!"}},
		{"help me understand this", Command{Name: Help, Text: "help me understand this"}},
		{"summarize", Command{Name: Summarize, Text: "summarize"}},
		{"Summarise.", Command{Name: Summarize, Text: "Summarise."}},
		{"tldr", Command{Name: Summarize, Text: "tldr"}},
		{"TLDR?", Command{Name: Summarize, Text: "TLDR?"}},
		{"review", Command{Name: Review, Text: "review"}},
		{"review, focusing on auth", Command{Name: Review, Text: "review, focusing on auth"}},
		{"check", Command{Name: Review, Text: "check"}},
		{": check", Command{Name: Review, Text: "check"}},
		{", review please", Command{Name: Review, Text: "review please"}},
		{"\tsummarize\nthe thread", Command{Name: Summarize, Text: "summarize\nthe thread"}},
		{"why does this panic?", Command{Name: Ask, Text: "why does this panic?"}},
		{"reviewer?", Command{Name: Ask, Text: "reviewer?"}},
		{"tl;dr", Command{Name: Ask, Text: "tl;dr"}},
		{"`summarize`", Command{Name: Ask, Text: "`summarize`"}},
		{"!", Command{Name: Help}},
		{".", Command{Name: Help}},
		{"?", Command{Name: Help}},
		{"... !?", Command{Name: Help}},
		{"👍", Command{Name: Help}},
		{"— summarize", Command{Name: Summarize, Text: "— summarize"}},
		{"- review", Command{Name: Review, Text: "- review"}},
		{"**review**", Command{Name: Review, Text: "**review**"}},
		{"(check)", Command{Name: Review, Text: "(check)"}},
		{". help", Command{Name: Help, Text: ". help"}},
		{". Please review", Command{Name: Ask, Text: ". Please review"}},
		{"#12 vs #13?", Command{Name: Ask, Text: "#12 vs #13?"}},
		{"42", Command{Name: Ask, Text: "42"}},
	}
	for _, tt := range tests {
		if got := Parse(tt.text); got != tt.want {
			t.Errorf("Parse(%q) = %+v, want %+v", tt.text, got, tt.want)
		}
	}
}

func TestHelpText(t *testing.T) {
	help := HelpText("claude-bot")
	for _, want := range []string{"`@claude-bot`", "`summarize`", "`tldr`", "`review`", "`check`", "`help`", "question"} {
		if !strings.Contains(help, want) {
			t.Errorf("help text lacks %q:\n%s", want, help)
		}
	}
	if strings.Contains(help, "{mention}") {
		t.Errorf("placeholder left in help text:\n%s", help)
	}
	if lines := strings.Count(strings.TrimSpace(help), "\n") + 1; lines > 8 {
		t.Errorf("help text has %d lines, keep it concise", lines)
	}
}
