package thread

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"git.opengrind.org/open-grind/claude-bot/internal/markdown"
)

const minQuoteRunes = 20

var commentAnchor = regexp.MustCompile(`#issuecomment-(\d+)`)

func (t Thread) Comment(id int64) (Item, bool) {
	if i := t.commentIndex(id); i >= 0 {
		return t.Items[i], true
	}
	return Item{}, false
}

func (t Thread) commentIndex(id int64) int {
	return slices.IndexFunc(t.Items, func(it Item) bool {
		return (it.Kind == Comment || it.Kind == ReviewComment) && it.ID == id
	})
}

func ReplyTarget(t Thread, trigger int64) (Item, bool) {
	at := t.commentIndex(trigger)
	if at < 0 {
		return Item{}, false
	}
	text := t.Items[at].Body
	others := slices.Delete(slices.Clone(t.Items), at, at+1)
	if it, ok := linked(others, text); ok {
		return it, true
	}
	if it, ok := quoted(others, text); ok {
		return it, true
	}
	return answered(t.Items[:at], t.Items[at])
}

func answered(earlier []Item, reply Item) (Item, bool) {
	if reply.Kind != ReviewComment {
		return Item{}, false
	}
	var otherReview Item
	found := false
	for _, it := range slices.Backward(earlier) {
		switch {
		case it.Kind != ReviewComment || !it.sameLine(reply):
		case it.Review == reply.Review:
			return it, true
		case !found:
			otherReview, found = it, true
		}
	}
	return otherReview, found
}

func (it Item) sameLine(other Item) bool {
	return it.Path == other.Path && it.Line == other.Line && it.OldLine == other.OldLine
}

func (it Item) anchor() int64 {
	return anchorOf(it.URL)
}

func anchorOf(s string) int64 {
	m := commentAnchor.FindStringSubmatch(s)
	if m == nil {
		return 0
	}
	n, _ := strconv.ParseInt(m[1], 10, 64)
	return n
}

func linked(items []Item, text string) (Item, bool) {
	for _, m := range commentAnchor.FindAllString(text, -1) {
		want := anchorOf(m)
		if want == 0 {
			continue
		}
		if i := slices.IndexFunc(items, func(it Item) bool { return it.anchor() == want }); i >= 0 {
			return items[i], true
		}
	}
	return Item{}, false
}

func quoted(items []Item, text string) (Item, bool) {
	for _, quote := range quotes(text) {
		if utf8.RuneCountInString(quote) < minQuoteRunes {
			continue
		}
		if i := slices.IndexFunc(items, func(it Item) bool { return strings.Contains(normalize(it.Body), quote) }); i >= 0 {
			return items[i], true
		}
	}
	return Item{}, false
}

func quotes(text string) []string {
	var blocks []string
	var current []string
	flush := func() {
		if q := normalize(strings.Join(current, "\n")); q != "" {
			blocks = append(blocks, q)
		}
		current = nil
	}
	for line := range markdown.Lines(text) {
		if line.Code || !markdown.IsQuote(line.Text) {
			flush()
			continue
		}
		current = append(current, quoteContent(line.Text))
	}
	flush()
	return blocks
}

func quoteContent(line string) string {
	content := strings.TrimLeft(line, " ")
	for strings.HasPrefix(content, ">") {
		content = strings.TrimPrefix(strings.TrimPrefix(content, ">"), " ")
	}
	return content
}

func normalize(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
