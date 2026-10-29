package handler

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"git.opengrind.org/open-grind/claude-bot/internal/agent"
	"git.opengrind.org/open-grind/claude-bot/internal/claudetest"
	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
	"git.opengrind.org/open-grind/claude-bot/internal/thread"
)

type steps []string

func (s *steps) Step(title string) {
	*s = append(*s, title)
}

func TestToolFailuresReachClaudeAsPublicFailureLines(t *testing.T) {
	addr := claudetest.ClosedAddress(t)
	logs := &claudetest.SyncBuffer{}
	s := session{
		log:    slog.New(slog.NewJSONHandler(logs, nil)),
		ref:    thread.Ref{Owner: "owner1", Repo: "pub", Number: 1},
		thread: thread.Thread{Pull: true},
		pulls:  &pullLists{PullForge: forgejo.New("http://"+addr, "bot-token", "test")},
	}
	set := s.toolset(&steps{})
	tests := []struct {
		tool  string
		input string
		want  string
	}{
		{"get_pr_meta", `{}`, "pull request: forgejo GET /repos/owner1/pub/pulls/1: couldn't reach Forgejo"},
		{"get_thread", `{"id":1}`, "this tool takes no input; call it with an empty object"},
		{"report_progress", `{"step":" "}`, "step must be a non-empty string"},
	}
	for _, tt := range tests {
		i := slices.IndexFunc(set, func(t agent.Tool) bool { return t.Name == tt.tool })
		if i < 0 {
			t.Fatalf("toolset lacks %s", tt.tool)
		}
		_, err := set[i].Run(context.Background(), json.RawMessage(tt.input))
		if err == nil || err.Error() != tt.want {
			t.Errorf("%s(%s) error = %v, want %q", tt.tool, tt.input, err, tt.want)
		}
	}
	if got := logs.String(); !strings.Contains(got, `"msg":"client tool failed","tool":"get_pr_meta"`) || !strings.Contains(got, addr) {
		t.Fatalf("logs =\n%s\nwant the full error for the operator", got)
	}
}
