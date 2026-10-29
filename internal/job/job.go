package job

import (
	"context"
	"crypto/rand"
	"encoding/hex"

	"git.opengrind.org/open-grind/claude-bot/internal/command"
	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
	"git.opengrind.org/open-grind/claude-bot/internal/progress"
	"git.opengrind.org/open-grind/claude-bot/internal/usage"
)

const WorkingReaction = "+1"

type Job struct {
	ID        string
	Delivery  string
	Repo      forgejo.Repository
	Issue     int64
	IsPull    bool
	CommentID int64
	Requester string
	Command   command.Command
}

type Result struct {
	Body        string
	Review      *forgejo.NewReview
	Interrupted bool
	RepoLinks   bool
}

type Handler func(ctx context.Context, j Job, p *progress.Tracker, spend *usage.Meter) (Result, error)

type Handlers map[command.Name]Handler

func NewID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (j Job) LogAttrs() []any {
	return []any{
		"job", j.ID,
		"delivery", j.Delivery,
		"repo", j.Repo.FullName,
		"issue", j.Issue,
		"comment", j.CommentID,
		"user", j.Requester,
		"command", string(j.Command.Name),
	}
}
