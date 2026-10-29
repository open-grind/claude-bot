package forgejo

import (
	"context"
	"net/http"
	"strings"
)

func (c *Client) Issue(ctx context.Context, owner, repo string, index int64) (Issue, error) {
	var issue Issue
	err := c.get(ctx, endpoint("repos", owner, repo, "issues", id(index)), &issue)
	return issue, err
}

func (c *Client) IssueComments(ctx context.Context, owner, repo string, index int64) ([]Comment, error) {
	var comments []Comment
	err := c.get(ctx, endpoint("repos", owner, repo, "issues", id(index), "comments"), &comments)
	return comments, err
}

func (c *Client) CreateIssueComment(ctx context.Context, owner, repo string, index int64, body string) (Comment, error) {
	var comment Comment
	err := c.send(ctx, request{
		method: http.MethodPost,
		path:   endpoint("repos", owner, repo, "issues", id(index), "comments"),
		body:   map[string]string{"body": body},
	}, &comment)
	return comment, err
}

func (c *Client) EditIssueComment(ctx context.Context, owner, repo string, commentID int64, body string) error {
	return c.send(ctx, request{
		method: http.MethodPatch,
		path:   endpoint("repos", owner, repo, "issues", "comments", id(commentID)),
		body:   map[string]string{"body": body},
	}, nil)
}

func (c *Client) commentReactions(ctx context.Context, owner, repo string, commentID int64) ([]Reaction, error) {
	var reactions []Reaction
	err := c.get(ctx, commentReactionsPath(owner, repo, commentID), &reactions)
	return reactions, err
}

func (c *Client) AddCommentReaction(ctx context.Context, owner, repo string, commentID int64, login, content string) error {
	existing, err := c.commentReactions(ctx, owner, repo, commentID)
	if err != nil {
		return err
	}
	for _, r := range existing {
		if r.Content == content && strings.EqualFold(r.User.Login, login) {
			return nil
		}
	}
	return c.send(ctx, request{
		method: http.MethodPost,
		path:   commentReactionsPath(owner, repo, commentID),
		body:   map[string]string{"content": content},
	}, nil)
}

func (c *Client) RemoveCommentReaction(ctx context.Context, owner, repo string, commentID int64, content string) error {
	return c.send(ctx, request{
		method: http.MethodDelete,
		path:   commentReactionsPath(owner, repo, commentID),
		body:   map[string]string{"content": content},
	}, nil)
}

func commentReactionsPath(owner, repo string, commentID int64) string {
	return endpoint("repos", owner, repo, "issues", "comments", id(commentID), "reactions")
}
