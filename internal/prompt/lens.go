package prompt

import (
	"fmt"
	"strings"

	"git.opengrind.org/open-grind/claude-bot/internal/review"
)

func lensItems(l review.Lens) string {
	switch l {
	case review.Correctness:
		return "Bugs, Regressions, and Referenced symbols that don't exist in the tree"
	case review.Security:
		return "Security vulnerabilities, Malicious code, and the dependency changes in the shard's manifests and lockfiles (every added or upgraded dependency, whether it is needed and pinned)"
	case review.Conventions:
		return "Consistency with the rest of the codebase, Conventions, Overengineering, Comments in code, Idiomatic code, and DRY"
	case review.Tests:
		return "Tests, and tests that would pass without the change or never reach the changed code"
	}
	return ""
}

func lensAssignment(l review.Lens) string {
	comments := "The earlier inline comments are not part of your lens: skip step 3.\n"
	if l == review.Correctness {
		comments = "The earlier inline comments on your shard's files are yours: do step 3.\n"
	}
	return fmt.Sprintf("Your lens: %s. Check each file of your shard for these per-file items only: %s.\n", l, lensItems(l)) + comments
}

func lensCatalog(lenses []review.Lens) string {
	var b strings.Builder
	b.WriteString("The lenses, each a subset of the per-file checks:\n")
	for _, l := range lenses {
		fmt.Fprintf(&b, "- %s: %s\n", l, lensItems(l))
	}
	return b.String()
}
