package mention

import (
	"strings"
	"testing"
	"time"
)

func TestFind(t *testing.T) {
	tests := []struct {
		name   string
		body   string
		found  bool
		action string
	}{
		{"plain", "@claude summarize", true, "summarize"},
		{"no text", "@claude", true, ""},
		{"case-insensitive", "@Claude review", true, "review"},
		{"mid sentence", "hey @claude, review this please", true, ", review this please"},
		{"after newline", "first line\n@claude help\nmore", true, "help\nmore"},
		{"trailing period", "thanks @claude.", true, "."},
		{"period then space", "@claude. help", true, ". help"},
		{"period then newline", "thanks @claude.\nbye", true, ".\nbye"},
		{"ellipsis", "@claude... review", true, "... review"},
		{"file name", "Please follow @CLAUDE.md conventions", false, ""},
		{"dotted login", "cc @claude.bot for this", false, ""},
		{"dot then hyphen", "@claude.-x help", false, ""},
		{"dot then digit", "@claude.2 help", false, ""},
		{"trailing colon", "@claude: why?", true, ": why?"},
		{"in parentheses", "(@claude review)", true, "review)"},
		{"after punctuation", "ping,@claude ask", true, "ask"},
		{"after emoji", "👋@claude hi", true, "hi"},
		{"crlf", "x\r\n@claude check\r\n", true, "check"},
		{"first of two", "@claude one @claude two", true, "one @claude two"},
		{"longer login", "@claude-bot help", false, ""},
		{"longer word", "@claudette help", false, ""},
		{"underscore suffix", "@claude_x help", false, ""},
		{"digit suffix", "@claude2 help", false, ""},
		{"email", "mail me at me@claude.ai", false, ""},
		{"word prefix", "x@claude help", false, ""},
		{"dot prefix", ".@claude help", false, ""},
		{"hyphen prefix", "-@claude help", false, ""},
		{"slash prefix", "https://host/@claude", false, ""},
		{"no at", "claude help", false, ""},
		{"inline code", "use `@claude help` to see commands", false, ""},
		{"double backtick code", "``x `@claude` y``", false, ""},
		{"after inline code", "`code` then @claude review", true, "review"},
		{"unclosed backtick", "a ` @claude help", true, "help"},
		{"mismatched backticks", "`` @claude ` help", true, "` help"},
		{"span after an unmatched run", "`` x `@claude` y ``", false, ""},
		{"unmatched run between spans", "`a` `` `b` @claude help", true, "help"},
		{"blockquote", "> @claude review\nthanks", false, ""},
		{"indented blockquote", "   > @claude review", false, ""},
		{"blockquote then real", "> @claude review\n\n@claude summarize", true, "summarize"},
		{"fenced code", "```\n@claude help\n```", false, ""},
		{"fenced code with info", "```go\n// @claude help\n```\n", false, ""},
		{"tilde fence", "~~~\n@claude help\n~~~", false, ""},
		{"longer closing fence", "```\n@claude a\n`````\n@claude b", true, "b"},
		{"shorter fence does not close", "````\n```\n@claude a\n````\nok", false, ""},
		{"fence char must match", "```\n~~~\n@claude a\n```\n@claude b", true, "b"},
		{"unclosed fence", "```\n@claude help", false, ""},
		{"indented four spaces is not a fence", "    ```\n@claude help", true, "help"},
		{"backtick info string with backtick is not a fence", "``` a`b\n@claude help", true, "help"},
		{"text after fence includes code", "@claude explain\n```go\nx := 1\n```", true, "explain\n```go\nx := 1\n```"},
		{"empty body", "", false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			text, found := Find(tt.body, "claude")
			if found != tt.found || text != tt.action {
				t.Fatalf("Find(%q) = %q, %v; want %q, %v", tt.body, text, found, tt.action, tt.found)
			}
		})
	}
}

func TestFindCustomName(t *testing.T) {
	text, found := Find("@claude-bot capture probe", "claude-bot")
	if !found || text != "capture probe" {
		t.Fatalf("Find = %q, %v", text, found)
	}
	if _, found := Find("@claude-bots x", "claude-bot"); found {
		t.Fatal("matched a longer login")
	}
	if _, found := Find("@claude help", "claude-bot"); found {
		t.Fatal("matched a shorter login")
	}
	if _, found := Find("@claude.bot.md", "claude.bot"); found {
		t.Fatal("matched a dotted continuation of a dotted login")
	}
	if text, found := Find("thanks @claude.bot.", "claude.bot"); !found || text != "." {
		t.Fatalf("dotted login = %q, %v", text, found)
	}
}

func TestFindIsLinearInBacktickRuns(t *testing.T) {
	var b strings.Builder
	for n := 1; b.Len() < 9<<20; n++ {
		b.WriteString(strings.Repeat("`", n) + " ")
	}
	body := b.String() + "@claude review"
	started := time.Now()
	text, found := Find(body, "claude")
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("Find on %d bytes of backtick runs with distinct lengths took %v, want linear time", len(body), elapsed)
	}
	if !found || text != "review" {
		t.Fatalf("Find = %q, %v; want the mention after the unmatched runs", text, found)
	}
}
