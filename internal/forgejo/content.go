package forgejo

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const (
	treePageSize = 1000
	maxTreePages = 500
)

func (c *Client) Archive(ctx context.Context, owner, repo, sha string) (io.ReadCloser, int64, error) {
	return c.stream(ctx, request{method: http.MethodGet, path: endpoint("repos", owner, repo, "archive", sha+".tar.gz")})
}

func (c *Client) PullDiff(ctx context.Context, owner, repo string, index int64) (io.ReadCloser, int64, error) {
	return c.stream(ctx, request{method: http.MethodGet, path: endpoint("repos", owner, repo, "pulls", id(index)+".diff")})
}

func (c *Client) Raw(ctx context.Context, owner, repo, path, ref string) (io.ReadCloser, int64, error) {
	return c.stream(ctx, request{
		method: http.MethodGet,
		path:   endpoint("repos", owner, repo, "raw") + endpoint(strings.Split(path, "/")...),
		query:  url.Values{"ref": {ref}},
	})
}

func (c *Client) GitTree(ctx context.Context, owner, repo, sha string) ([]TreeEntry, error) {
	path := endpoint("repos", owner, repo, "git", "trees", sha)
	var entries []TreeEntry
	for page := 1; page <= maxTreePages; page++ {
		var batch struct {
			Tree       []TreeEntry `json:"tree"`
			TotalCount int         `json:"total_count"`
		}
		err := c.send(ctx, request{
			method: http.MethodGet,
			path:   path,
			query:  url.Values{"recursive": {"true"}, "per_page": {strconv.Itoa(treePageSize)}, "page": {strconv.Itoa(page)}},
		}, &batch)
		if err != nil {
			return nil, err
		}
		entries = append(entries, batch.Tree...)
		if len(batch.Tree) == 0 || len(entries) >= batch.TotalCount {
			return entries, nil
		}
	}
	return nil, fmt.Errorf("forgejo GET %s: more than %d pages", path, maxTreePages)
}

func (c *Client) Branch(ctx context.Context, owner, repo, name string) (RepoBranch, error) {
	var b RepoBranch
	err := c.get(ctx, endpoint("repos", owner, repo, "branches", name), &b)
	return b, err
}
