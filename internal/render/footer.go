package render

import (
	"fmt"
	"strings"

	"git.opengrind.org/open-grind/claude-bot/internal/usage"
)

func Footer(r usage.Report) string {
	total := r.Total()
	if total == (usage.Tokens{}) {
		return ""
	}
	parts := []string{strings.Join(r.Models(), ", "), count(total.Prompt()) + " input", count(total.Output) + " output"}
	if total.CacheRead > 0 {
		parts = append(parts, count(total.CacheRead)+" cached")
	}
	if t := r.ContainerTime(); t > 0 {
		parts = append(parts, "container ~"+Duration(t))
	}
	if r.Shards > 1 {
		parts = append(parts, Plural(r.Shards, "shard"))
	}
	if r.Reviewers > r.Shards {
		parts = append(parts, Plural(r.Reviewers, "reviewer"))
	}
	parts = append(parts, cost(r.Cost()))
	return "<sub>" + strings.Join(parts, " · ") + "</sub>"
}

func cost(c usage.Cost) string {
	amount := fmt.Sprintf("~$%.2f", c.USD)
	if c.USD < 0.005 {
		amount = "<$0.01"
	}
	if len(c.Unpriced) > 0 {
		amount += " (" + strings.Join(c.Unpriced, ", ") + " priced as " + usage.DefaultModel + ")"
	}
	return amount
}
