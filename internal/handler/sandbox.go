package handler

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"git.opengrind.org/open-grind/claude-bot/internal/diff"
	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
	"git.opengrind.org/open-grind/claude-bot/internal/job"
	"git.opengrind.org/open-grind/claude-bot/internal/memory"
	"git.opengrind.org/open-grind/claude-bot/internal/progress"
	"git.opengrind.org/open-grind/claude-bot/internal/prompt"
	"git.opengrind.org/open-grind/claude-bot/internal/thread"
	"git.opengrind.org/open-grind/claude-bot/internal/workspace"
)

type session struct {
	log         *slog.Logger
	ref         thread.Ref
	thread      thread.Thread
	pulls       *pullLists
	commit      string
	pull        forgejo.PullRequest
	changed     []forgejo.ChangedFile
	lines       func() diff.Lines
	baseCommit  string
	baseUnmoved bool
	baseNote    string
	workspace   workspace.Workspace
	notes       []string
}

func (d Deps) openSandbox(ctx context.Context, j job.Job, p *progress.Tracker) (session, error) {
	s, err := d.inspect(ctx, j, p)
	if err != nil {
		return session{}, err
	}
	return d.attach(ctx, j, p, s)
}

func (d Deps) inspect(ctx context.Context, j job.Job, p *progress.Tracker) (session, error) {
	s, err := d.readThread(ctx, j, p)
	if err != nil {
		return session{}, err
	}
	if s.commit, s.pull, err = d.head(ctx, j); err != nil {
		return session{}, err
	}
	return s, nil
}

func (d Deps) readThread(ctx context.Context, j job.Job, p *progress.Tracker) (session, error) {
	s := session{log: d.Logger.With(j.LogAttrs()...), ref: refOf(j), pulls: &pullLists{PullForge: d.Forge}}
	p.Phase("Reading thread")
	th, err := thread.Fetch(ctx, d.Forge, s.ref, p.CommentID())
	if err != nil {
		return session{}, fmt.Errorf("fetch thread: %w", err)
	}
	s.thread = th
	return s, nil
}

func (d Deps) attach(ctx context.Context, j job.Job, p *progress.Tracker, s session) (session, error) {
	mem, err := d.memory(ctx, s)
	if err != nil {
		return session{}, err
	}
	target := workspace.Target{Owner: s.ref.Owner, Repo: s.ref.Repo, SHA: s.commit, Base: s.baseCommit, Changed: s.changed, Memory: mem.Files}
	if j.IsPull {
		target.Pull = j.Issue
	}
	if s.workspace, err = d.Workspace.Prepare(ctx, j.ID, target, p); err != nil {
		return session{}, fmt.Errorf("prepare sandbox: %w", err)
	}
	if s.workspace.Note != "" {
		s.notes = append(s.notes, s.workspace.Note)
	}
	if skipped := s.workspace.BaseSkipped; skipped != "" {
		s.log.Warn("reviewing without the base branch archive", "reason", skipped, "err", s.workspace.BaseError)
		s = s.withoutRebaseCheck(skipped)
	}
	if mem.Skipped.Count() > 0 {
		s.notes = append(s.notes, mem.Skipped.Note())
	}
	s.log.Info("sandbox ready", "items", len(s.thread.Items), "commit", s.commit, "file_ids", s.workspace.IDs(), "partial", s.workspace.Note != "", "memory_files", len(mem.Files))
	return s, nil
}

func (d Deps) memory(ctx context.Context, s session) (memory.Set, error) {
	set, err := memory.Load(ctx, d.Memory, s.ref.Owner, s.ref.Repo)
	if err != nil {
		return memory.Set{}, fmt.Errorf("load memory: %w", err)
	}
	if skipped := set.Skipped; skipped.Count() > 0 {
		s.log.Warn("memory files skipped", "oversized", skipped.Oversized, "over_total", skipped.OverTotal, "over_count", skipped.OverCount, "unwalked", skipped.Unwalked)
	}
	return set, nil
}

func (d Deps) head(ctx context.Context, j job.Job) (string, forgejo.PullRequest, error) {
	owner, repo := j.Repo.Owner.Login, j.Repo.Name
	if j.IsPull {
		pr, err := d.Forge.PullRequest(ctx, owner, repo, j.Issue)
		if err != nil {
			return "", forgejo.PullRequest{}, fmt.Errorf("pull request: %w", err)
		}
		return pr.Head.SHA, pr, nil
	}
	branch, err := d.Forge.Branch(ctx, owner, repo, j.Repo.DefaultBranch)
	if err != nil {
		return "", forgejo.PullRequest{}, fmt.Errorf("default branch %q: %w", j.Repo.DefaultBranch, err)
	}
	return branch.Commit.ID, forgejo.PullRequest{}, nil
}

func (s session) withoutRebaseCheck(why string) session {
	note := why + ", so rebase conflicts were not checked"
	s.baseNote = note
	s.notes = append(slices.Clone(s.notes), note)
	return s
}

func (s session) withoutBase() session {
	s.workspace = s.workspace.Without(workspace.Base)
	s.baseCommit, s.baseUnmoved, s.baseNote = "", false, ""
	return s
}

func (s session) sandbox() prompt.Sandbox {
	sb := prompt.Sandbox{Commit: s.commit, Note: s.workspace.Note, BaseUnmoved: s.baseUnmoved, BaseNote: s.baseNote}
	for _, f := range s.workspace.Files {
		switch f.Kind {
		case workspace.Archive, workspace.Partial:
			sb.Archive = f.Name
		case workspace.Diff:
			sb.Diff = f.Name
		case workspace.Memory:
			sb.Memory = f.Name
		case workspace.Base:
			sb.Base, sb.BaseRef, sb.BaseCommit, sb.MergeBase = f.Name, s.pull.Base.Ref, s.baseCommit, s.pull.MergeBase
		}
	}
	return sb
}

func withNotes(body string, notes []string) string {
	for _, note := range notes {
		body += "\n\nNote: " + note + "."
	}
	return strings.TrimPrefix(body, "\n\n")
}
