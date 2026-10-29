package forgejo

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
)

const scopeProbeRepo = "forgejo-claude-scope-probe"

func (c *Client) PullRequest(ctx context.Context, owner, repo string, index int64) (PullRequest, error) {
	var pr PullRequest
	err := c.get(ctx, endpoint("repos", owner, repo, "pulls", id(index)), &pr)
	return pr, err
}

func (c *Client) PullRequestFiles(ctx context.Context, owner, repo string, index int64, maxFiles int) ([]ChangedFile, error) {
	return list[ChangedFile](ctx, c, endpoint("repos", owner, repo, "pulls", id(index), "files"), maxFiles)
}

func (c *Client) PullRequestCommits(ctx context.Context, owner, repo string, index int64, maxCommits int) ([]Commit, int, error) {
	return listCounted[Commit](ctx, c, endpoint("repos", owner, repo, "pulls", id(index), "commits"),
		url.Values{"files": {"false"}, "verification": {"false"}}, maxCommits)
}

func (c *Client) PullReviews(ctx context.Context, owner, repo string, index int64) ([]Review, error) {
	return list[Review](ctx, c, reviewsPath(owner, repo, index), math.MaxInt)
}

func (c *Client) PullReviewComments(ctx context.Context, owner, repo string, index, reviewID int64) ([]ReviewComment, error) {
	var comments []ReviewComment
	err := c.get(ctx, endpoint("repos", owner, repo, "pulls", id(index), "reviews", id(reviewID), "comments"), &comments)
	return comments, err
}

func (c *Client) CreateCommentReview(ctx context.Context, owner, repo string, index int64, reviewer User, r NewReview) (posted Review, newestBefore int64, err error) {
	path := reviewsPath(owner, repo, index)
	unlock, err := c.reviewing.lock(ctx, path)
	if err != nil {
		return Review{}, 0, fmt.Errorf("wait for the previous review post on this pull request: %w", err)
	}
	defer unlock()
	earlier, err := c.PullReviews(ctx, owner, repo, index)
	if err != nil {
		return Review{}, 0, fmt.Errorf("list reviews: %w", err)
	}
	if err := c.discardDrafts(ctx, path, reviewer, earlier); err != nil {
		return Review{}, 0, fmt.Errorf("discard pending review: %w", err)
	}
	err = c.send(ctx, request{
		method: http.MethodPost,
		path:   path,
		body: struct {
			Event    string        `json:"event"`
			CommitID string        `json:"commit_id"`
			Body     string        `json:"body"`
			Comments []LineComment `json:"comments,omitempty"`
		}{commentReview, r.CommitID, r.Body, r.Comments},
	}, &posted)
	return posted, newestID(earlier), err
}

func (c *Client) discardDrafts(ctx context.Context, path string, reviewer User, reviews []Review) error {
	for _, r := range reviews {
		if !r.pending() || !r.By(reviewer) {
			continue
		}
		if err := c.send(ctx, request{method: http.MethodDelete, path: path + endpoint(id(r.ID))}, nil); err != nil {
			return err
		}
	}
	return nil
}

func newestID(reviews []Review) int64 {
	var newest int64
	for _, r := range reviews {
		newest = max(newest, r.ID)
	}
	return newest
}

func (c *Client) CanReview(ctx context.Context, login string) (bool, error) {
	err := c.send(ctx, request{
		method: http.MethodPost,
		path:   endpoint("repos", login, scopeProbeRepo, "pulls", "0", "reviews"),
		body:   struct{}{},
	}, nil)
	var apiErr *Error
	switch {
	case err == nil, IsNotFound(err):
		return true, nil
	case errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden:
		return false, nil
	}
	return false, err
}

func reviewsPath(owner, repo string, index int64) string {
	return endpoint("repos", owner, repo, "pulls", id(index), "reviews")
}
