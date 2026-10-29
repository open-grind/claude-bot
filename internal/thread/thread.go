package thread

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
)

const (
	maxBodyRunes    = 20_000
	maxContextRunes = 4_000
)

type Kind string

const (
	IssueBody     Kind = "issue"
	PullBody      Kind = "pull request"
	Comment       Kind = "comment"
	Review        Kind = "review"
	ReviewComment Kind = "review comment"
)

type Item struct {
	Kind     Kind
	ID       int64
	Author   string
	Created  time.Time
	URL      string
	Body     string
	State    string
	Official bool
	Commit   string
	Inline   int64
	Review   int64
	Path     string
	Line     int64
	OldLine  int64
	ReplyTo  int64
	Resolver string
	Context  string
}

type Thread struct {
	Number int64
	Title  string
	Pull   bool
	Items  []Item
}

type Ref struct {
	Owner  string
	Repo   string
	Number int64
}

type Forge interface {
	Issue(ctx context.Context, owner, repo string, index int64) (forgejo.Issue, error)
	IssueComments(ctx context.Context, owner, repo string, index int64) ([]forgejo.Comment, error)
	PullReviews(ctx context.Context, owner, repo string, index int64) ([]forgejo.Review, error)
	PullReviewComments(ctx context.Context, owner, repo string, index, reviewID int64) ([]forgejo.ReviewComment, error)
}

func Fetch(ctx context.Context, f Forge, ref Ref, progressComment int64) (Thread, error) {
	issue, err := f.Issue(ctx, ref.Owner, ref.Repo, ref.Number)
	if err != nil {
		return Thread{}, fmt.Errorf("issue: %w", err)
	}
	comments, err := f.IssueComments(ctx, ref.Owner, ref.Repo, ref.Number)
	if err != nil {
		return Thread{}, fmt.Errorf("comments: %w", err)
	}
	items := make([]Item, 0, len(comments))
	for _, c := range comments {
		if c.ID == progressComment {
			continue
		}
		items = append(items, Item{Kind: Comment, ID: c.ID, Author: c.User.Login, Created: c.CreatedAt, URL: c.HTMLURL, Body: truncate(c.Body)})
	}
	if issue.IsPull() {
		reviews, err := fetchReviews(ctx, f, ref)
		if err != nil {
			return Thread{}, err
		}
		items = append(items, reviews...)
	}
	slices.SortStableFunc(items, func(a, b Item) int { return a.Created.Compare(b.Created) })
	return Thread{
		Number: issue.Number,
		Title:  issue.Title,
		Pull:   issue.IsPull(),
		Items:  append([]Item{body(issue)}, items...),
	}, nil
}

func body(issue forgejo.Issue) Item {
	kind := IssueBody
	if issue.IsPull() {
		kind = PullBody
	}
	return Item{
		Kind:    kind,
		ID:      issue.Number,
		Author:  issue.User.Login,
		Created: issue.CreatedAt,
		URL:     issue.HTMLURL,
		Body:    truncate(issue.Body),
	}
}

func fetchReviews(ctx context.Context, f Forge, ref Ref) ([]Item, error) {
	reviews, err := f.PullReviews(ctx, ref.Owner, ref.Repo, ref.Number)
	if err != nil {
		return nil, fmt.Errorf("reviews: %w", err)
	}
	official := officialReviews(reviews)
	var items []Item
	for _, r := range reviews {
		if !r.Submitted() {
			continue
		}
		r.Official = official[r.ID]
		items = append(items, Item{Kind: Review, ID: r.ID, Author: r.User.Login, Created: r.SubmittedAt, URL: r.HTMLURL, Body: truncate(r.Body), State: reviewState(r), Official: r.Official, Commit: r.CommitID, Inline: r.CommentsCount})
		if r.CommentsCount == 0 {
			continue
		}
		comments, err := f.PullReviewComments(ctx, ref.Owner, ref.Repo, ref.Number, r.ID)
		if err != nil {
			return nil, fmt.Errorf("review %d comments: %w", r.ID, err)
		}
		items = append(items, conversations(r, comments)...)
	}
	return items, nil
}

func officialReviews(reviews []forgejo.Review) map[int64]bool {
	official := make(map[int64]bool, len(reviews))
	latest := map[int64]int64{}
	var awaiting []int64
	for _, r := range reviews {
		official[r.ID] = r.Official
		switch {
		case r.User.ID == 0:
		case r.Decisive() && r.ID > latest[r.User.ID]:
			latest[r.User.ID] = r.ID
		case r.Requested() && r.Official:
			awaiting = append(awaiting, r.User.ID)
		}
	}
	for _, user := range awaiting {
		if id, ok := latest[user]; ok {
			official[id] = true
		}
	}
	return official
}

type lineKey struct {
	path    string
	line    int64
	oldLine int64
}

func conversations(review forgejo.Review, comments []forgejo.ReviewComment) []Item {
	comments = slices.Clone(comments)
	slices.SortStableFunc(comments, func(a, b forgejo.ReviewComment) int { return a.CreatedAt.Compare(b.CreatedAt) })
	roots := map[lineKey]int64{}
	items := make([]Item, 0, len(comments))
	for _, c := range comments {
		it := Item{
			Kind:     ReviewComment,
			ID:       c.ID,
			Author:   c.User.Login,
			Created:  c.CreatedAt,
			URL:      c.HTMLURL,
			Body:     truncate(c.Body),
			Commit:   c.CommitID,
			Review:   review.ID,
			Official: review.Official && !review.Dismissed && review.By(c.User),
			Path:     c.Path,
			Line:     c.Position,
			OldLine:  c.OriginalPosition,
		}
		key := lineKey{path: c.Path, line: c.Position, oldLine: c.OriginalPosition}
		if root, ok := roots[key]; ok {
			it.ReplyTo = root
		} else {
			roots[key] = c.ID
			it.Context = truncateTo(strings.TrimSpace(c.DiffHunk), maxContextRunes)
		}
		if c.Resolver != nil {
			it.Resolver = c.Resolver.Login
		}
		items = append(items, it)
	}
	return items
}

func reviewState(r forgejo.Review) string {
	if r.Dismissed {
		return r.State + ", dismissed"
	}
	return r.State
}

func truncate(s string) string {
	return truncateTo(s, maxBodyRunes)
}

func truncateTo(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:limit]) + "\n\n[truncated by forgejo-claude]"
}
