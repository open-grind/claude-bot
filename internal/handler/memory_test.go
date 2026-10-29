package handler

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"git.opengrind.org/open-grind/claude-bot/internal/agent"
	"git.opengrind.org/open-grind/claude-bot/internal/claudetest"
	"git.opengrind.org/open-grind/claude-bot/internal/command"
	"git.opengrind.org/open-grind/claude-bot/internal/memory"
)

func notes(files map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for name, content := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(content)}
	}
	return fsys
}

type askRun struct {
	body   string
	memory []memory.File
	logs   string
}

func askWithMemory(t *testing.T, fsys fstest.MapFS) askRun {
	t.Helper()
	f, ws, logs := pullForge(), pullWorkspace(), &claudetest.SyncBuffer{}
	claude := &fakeClaude{run: func(context.Context, agent.Request) (agent.Result, error) {
		return agent.Result{Passages: []agent.Passage{{Text: "Hello trims the name."}}}, nil
	}}
	d := deps(f, claude, ws)
	d.Memory = fsys
	d.Logger = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	result, err := execute(t, f, Ask(d), commandJob(command.Ask, "does Hello trim?", true))
	if err != nil {
		t.Fatal(err)
	}
	if len(ws.targets) != 1 || len(claude.requests) != 1 {
		t.Fatalf("uploads = %d, claude requests = %d, want the job to run", len(ws.targets), len(claude.requests))
	}
	return askRun{body: result.Body, memory: ws.targets[0].Memory, logs: logs.String()}
}

func TestSandboxUploadsTheRepositorysMemory(t *testing.T) {
	run := askWithMemory(t, notes(map[string]string{
		"style.md":             "Global.\n",
		"owner1/team.md":       "Owner.\n",
		"owner1/pub/review.md": "Repository.\n",
		"owner1/other/x.md":    "Another repository.\n",
		"owner2/pub/x.md":      "Another owner.\n",
	}))
	want := []memory.File{
		{Name: "memory/global/style.md", Content: []byte("Global.\n")},
		{Name: "memory/owner/team.md", Content: []byte("Owner.\n")},
		{Name: "memory/repo/review.md", Content: []byte("Repository.\n")},
	}
	if !slices.EqualFunc(run.memory, want, func(a, b memory.File) bool { return a.Name == b.Name && string(a.Content) == string(b.Content) }) {
		t.Fatalf("memory = %+v, want %+v", run.memory, want)
	}
	if run.body != "Hello trims the name." || !strings.Contains(run.logs, `"memory_files":3`) || strings.Contains(run.logs, `"level":"WARN"`) {
		t.Fatalf("body = %q, logs =\n%s", run.body, run.logs)
	}
	if strings.Contains(run.logs, "Repository.") {
		t.Fatalf("logs carry memory content:\n%s", run.logs)
	}
}

func TestSandboxAttachesNoMemoryWhenNoneApplies(t *testing.T) {
	run := askWithMemory(t, notes(map[string]string{
		"owner1/other/x.md": "Another repository.\n",
		"owner2/pub/x.md":   "Another owner.\n",
		"pub/x.md":          "The repository name as an owner.\n",
	}))
	if len(run.memory) != 0 || run.body != "Hello trims the name." || !strings.Contains(run.logs, `"memory_files":0`) || strings.Contains(run.logs, `"level":"WARN"`) {
		t.Fatalf("memory = %+v, body = %q, logs =\n%s", run.memory, run.body, run.logs)
	}
}

func TestSandboxNotesSkippedMemoryFiles(t *testing.T) {
	run := askWithMemory(t, notes(map[string]string{
		"owner1/pub/review.md": "Repository.\n",
		"owner1/pub/huge.md":   strings.Repeat("x", 1<<20+1),
	}))
	if len(run.memory) != 1 || run.memory[0].Name != "memory/repo/review.md" {
		t.Fatalf("memory = %+v", run.memory)
	}
	if want := "Hello trims the name.\n\nNote: left out 1 memory file (1 over 1 MiB)."; run.body != want {
		t.Fatalf("body = %q, want %q", run.body, want)
	}
	if !strings.Contains(run.logs, `"level":"WARN","msg":"memory files skipped"`) || !strings.Contains(run.logs, `"oversized":1,"over_total":0,"over_count":0,"unwalked":false}`) {
		t.Fatalf("logs =\n%s", run.logs)
	}
}
