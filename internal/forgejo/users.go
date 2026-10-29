package forgejo

import "context"

func (c *Client) CurrentUser(ctx context.Context) (User, error) {
	var u User
	err := c.get(ctx, endpoint("user"), &u)
	return u, err
}

func (c *Client) AllowedReactions(ctx context.Context) ([]string, error) {
	var settings struct {
		AllowedReactions []string `json:"allowed_reactions"`
	}
	err := c.get(ctx, endpoint("settings", "ui"), &settings)
	return settings.AllowedReactions, err
}
