package forgejo

import "context"

func (c *Client) RepositoryByID(ctx context.Context, repoID int64) (Repository, error) {
	var r Repository
	err := c.get(ctx, endpoint("repositories", id(repoID)), &r)
	return r, err
}
