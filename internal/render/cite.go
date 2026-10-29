package render

import (
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

var linkURL = strings.NewReplacer("(", "%28", ")", "%29", "@", "%40")

type Passage struct {
	Text    string
	Sources []string
}

func Cited(passages []Passage) string {
	var b strings.Builder
	numbers := map[string]int{}
	for _, p := range passages {
		text := strings.TrimRightFunc(p.Text, unicode.IsSpace)
		b.WriteString(text)
		for _, link := range citationLinks(p.Sources, numbers) {
			b.WriteString(" " + link)
		}
		b.WriteString(p.Text[len(text):])
	}
	return strings.TrimSpace(b.String())
}

func citationLinks(sources []string, numbers map[string]int) []string {
	var links []string
	seen := map[string]bool{}
	for _, source := range sources {
		target, ok := linkTarget(source)
		if !ok || seen[target] {
			continue
		}
		seen[target] = true
		n, known := numbers[target]
		if !known {
			n = len(numbers) + 1
			numbers[target] = n
		}
		links = append(links, "["+strconv.Itoa(n)+"]("+target+")")
	}
	return links
}

func linkTarget(source string) (string, bool) {
	u, err := url.Parse(source)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", false
	}
	return linkURL.Replace(u.String()), true
}
