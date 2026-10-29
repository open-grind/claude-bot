package handler

import (
	"context"
	"slices"
	"sync"

	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
	"git.opengrind.org/open-grind/claude-bot/internal/tools"
)

type pullLists struct {
	tools.PullForge
	files   listing[forgejo.ChangedFile]
	commits listing[forgejo.Commit]
}

func (l *pullLists) PullRequestFiles(ctx context.Context, owner, repo string, index int64, maxFiles int) ([]forgejo.ChangedFile, error) {
	files, _, err := l.files.upTo(maxFiles, func() ([]forgejo.ChangedFile, int, error) {
		files, err := l.PullForge.PullRequestFiles(ctx, owner, repo, index, maxFiles)
		return files, len(files), err
	})
	return files, err
}

func (l *pullLists) PullRequestCommits(ctx context.Context, owner, repo string, index int64, maxCommits int) ([]forgejo.Commit, int, error) {
	return l.commits.upTo(maxCommits, func() ([]forgejo.Commit, int, error) {
		return l.PullForge.PullRequestCommits(ctx, owner, repo, index, maxCommits)
	})
}

type listing[T any] struct {
	mu    sync.Mutex
	limit int
	items []T
	total int
}

func (l *listing[T]) upTo(limit int, fetch func() ([]T, int, error)) ([]T, int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.limit < limit {
		items, total, err := fetch()
		if err != nil {
			return nil, 0, err
		}
		l.limit, l.items, l.total = limit, items, total
	}
	return slices.Clip(l.items[:min(len(l.items), limit)]), l.total, nil
}
