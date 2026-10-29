package mention

import (
	"strings"
	"unicode/utf8"

	"git.opengrind.org/open-grind/claude-bot/internal/markdown"
)

func Find(body, name string) (string, bool) {
	needle := "@" + name
	offset := 0
	for line := range markdown.Lines(body) {
		start := offset
		offset += len(line.Text)
		if line.Code || markdown.IsQuote(line.Text) {
			continue
		}
		if i, ok := findInLine(line.Text, needle); ok {
			return strings.TrimSpace(body[start+i+len(needle):]), true
		}
	}
	return "", false
}

func findInLine(line, needle string) (int, bool) {
	code := markdown.NewCodeSpans(line)
	for i := 0; i < len(line); {
		switch line[i] {
		case '`':
			i = code.Skip(i)
		case '@':
			if isMention(line, i, needle) {
				return i, true
			}
			i++
		default:
			i++
		}
	}
	return 0, false
}

func isMention(line string, i int, needle string) bool {
	end := i + len(needle)
	if end > len(line) || !strings.EqualFold(line[i:end], needle) {
		return false
	}
	if before, _ := utf8.DecodeLastRuneInString(line[:i]); i > 0 && isLeadingBoundaryBlocker(before) {
		return false
	}
	return !continuesLogin(line[end:])
}

func continuesLogin(rest string) bool {
	after, _ := utf8.DecodeRuneInString(strings.TrimPrefix(rest, "."))
	return isWordRune(after) || after == '-'
}

func isLeadingBoundaryBlocker(r rune) bool {
	return isWordRune(r) || r == '.' || r == '-' || r == '/'
}

func isWordRune(r rune) bool {
	return r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}
