package render

import (
	"net/url"
	"strconv"
	"strings"

	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
	"git.opengrind.org/open-grind/claude-bot/internal/review"
)

const (
	unverifiedLead = "Couldn't verify: "
	noIssues       = "No issues found."
)

var (
	linkText = strings.NewReplacer(`\`, `\\`, "`", "\\`", "*", `\*`, "_", `\_`, "[", `\[`, "]", `\]`, "<", `\<`, ">", `\>`)
	linkURL  = strings.NewReplacer("(", "%28", ")", "%29", "@", "%40")
)

type Commit struct {
	RepoURL string
	SHA     string
}

type Anchor func(file string, line, end int) (extra int, ok bool)

type ReviewDraft struct {
	Body     string
	Comments []forgejo.LineComment
	Overflow int
}

func Review(r review.Report, at Commit) string {
	return reviewBody(r, review.Ordered(r.Findings), at)
}

func Listing(r review.Report, at Commit) string {
	return strings.Join(listItems(r, review.Ordered(r.Findings), at), "\n")
}

func InlineReview(r review.Report, at Commit, anchor Anchor, limit int) ReviewDraft {
	var draft ReviewDraft
	var listed []review.Finding
	for _, f := range review.Ordered(r.Findings) {
		extra, ok := anchor(f.Path(), f.Line, f.EndLine)
		switch {
		case !ok:
			listed = append(listed, f)
		case len(draft.Comments) == limit:
			listed = append(listed, f)
			draft.Overflow++
		default:
			draft.Comments = append(draft.Comments, forgejo.LineComment{Path: f.Path(), Line: int64(f.Line), ExtraLines: int64(extra), Body: unixNewlines(f.Comment)})
		}
	}
	draft.Body = reviewBody(r, listed, at)
	return draft
}

func reviewBody(r review.Report, listed []review.Finding, at Commit) string {
	var parts []string
	if r.Clean() {
		parts = append(parts, noIssues)
	}
	if bullets := listItems(r, listed, at); len(bullets) > 0 {
		parts = append(parts, strings.Join(bullets, "\n"))
	}
	return strings.Join(parts, "\n\n")
}

func listItems(r review.Report, listed []review.Finding, at Commit) []string {
	var bullets []string
	gravest := 0
	for gravest < len(listed) && listed[gravest].Severity == review.Critical {
		gravest++
	}
	for _, f := range listed[:gravest] {
		bullets = append(bullets, findingBullet(f, at))
	}
	for _, request := range r.Requests {
		bullets = append(bullets, bullet(request))
	}
	for _, f := range listed[gravest:] {
		bullets = append(bullets, findingBullet(f, at))
	}
	if len(r.Unverified) > 0 {
		checks := make([]string, len(r.Unverified))
		for i, u := range r.Unverified {
			checks[i] = flatten(u)
		}
		bullets = append(bullets, "- "+unverifiedLead+strings.Join(checks, "; "))
	}
	return bullets
}

func findingBullet(f review.Finding, at Commit) string {
	if link := location(f, at); link != "" {
		return bullet(link + ": " + f.Comment)
	}
	return bullet(f.Comment)
}

func bullet(text string) string {
	lines := strings.Split(strings.Trim(unixNewlines(text), "\n"), "\n")
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) != "" {
			lines[i] = "  " + lines[i]
		}
	}
	return "- " + strings.Join(lines, "\n")
}

func location(f review.Finding, at Commit) string {
	file := f.Path()
	if file == "" {
		return ""
	}
	text, anchor := file, ""
	if f.Line > 0 {
		text += ":" + strconv.Itoa(f.Line)
		anchor = "#L" + strconv.Itoa(f.Line)
		if f.EndLine > f.Line {
			text += "-" + strconv.Itoa(f.EndLine)
			anchor += "-L" + strconv.Itoa(f.EndLine)
		}
	}
	segments := strings.Split(file, "/")
	for i, s := range segments {
		segments[i] = url.PathEscape(s)
	}
	target := strings.TrimRight(at.RepoURL, "/") + "/src/commit/" + url.PathEscape(at.SHA) + "/" + strings.Join(segments, "/") + anchor
	return "[" + linkText.Replace(text) + "](" + linkURL.Replace(target) + ")"
}
