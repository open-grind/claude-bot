package render

import (
	"html"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"git.opengrind.org/open-grind/claude-bot/internal/markdown"
)

const (
	zeroWidthSpace    = "\u200b"
	asciiPunctuation  = "!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~"
	emailLocalSymbols = "!#$%&'*+-./=?^_`{|}~"
)

var (
	characterReference = regexp.MustCompile(`^&(?:#[0-9]{1,7}|#[xX][0-9a-fA-F]{1,6}|[A-Za-z][A-Za-z0-9]{1,31});`)
	listItem           = regexp.MustCompile(`^ {0,3}[-*+][ \t]+\S`)
	plainDestination   = regexp.MustCompile("^[^\\x00-\\x20()<>`\\\\\\x7f]*\\)")
)

type unit struct {
	char    rune
	size    int
	literal bool
}

type codeFences struct {
	fence     markdown.Fence
	open      bool
	protected bool
	boundary  bool
	ambiguous bool
}

type paragraph struct {
	open  bool
	allow func(string) bool
}

type codeSpans struct {
	trusted bool
	open    bool
	urlish  bool
	link    linkPart
	local   localPart
	allow   func(string) bool
	kept    int
}

type linkPart int

const (
	outsideLink linkPart = iota
	linkLabel
	labelEnd
	linkDestination
)

type localPart struct {
	earliestStart int
	end           int
	beforeDomain  bool
}

type frontMatter struct {
	started bool
	open    bool
	allow   func(string) bool
}

func Neutralize(body string) string {
	return neutralize(body, nil)
}

func neutralize(body string, allow func(string) bool) string {
	var b strings.Builder
	fences := codeFences{boundary: true}
	p := paragraph{allow: allow}
	front := frontMatter{allow: allow}
	for line := range strings.Lines(unixNewlines(body)) {
		defused := line
		if fences.protects(line) {
			p.open = false
		} else {
			defused = p.defuse(line)
		}
		b.WriteString(front.neutralize(line, defused))
	}
	return b.String()
}

func (f *frontMatter) neutralize(line, defused string) string {
	opening := !f.started && opensFrontMatter(line)
	f.started = true
	switch {
	case opening:
		f.open = true
		return zeroWidthSpace + defuseLinks(line, f.allow)
	case f.open:
		f.open = !closesFrontMatter(line)
		return defuseLinks(line, f.allow)
	}
	return defused
}

func opensFrontMatter(line string) bool {
	content := strings.TrimSuffix(line, "\n")
	first, _ := utf8.DecodeRuneInString(content)
	if !strings.Contains(content, "---") || (first != '-' && !unicode.IsSpace(first)) {
		return false
	}
	return strings.IndexFunc(content, isNeitherDashNorSpace) < 0 || strings.IndexFunc(content, isWideSpace) >= 0
}

func closesFrontMatter(line string) bool {
	dashes := strings.Trim(line, " \n")
	return len(dashes) >= 3 && strings.Trim(dashes, "-") == ""
}

func isNeitherDashNorSpace(r rune) bool {
	return r != '-' && !unicode.IsSpace(r)
}

func isWideSpace(r rune) bool {
	return r >= utf8.RuneSelf && unicode.IsSpace(r)
}

func (c *codeFences) protects(line string) bool {
	if c.ambiguous {
		return false
	}
	if c.open {
		if c.fence.Closes(line) {
			c.open, c.boundary = false, c.protected
		}
		return c.protected
	}
	fence, ok := markdown.OpeningFence(line)
	switch {
	case ok && fence.Indent == 0:
		c.fence, c.open, c.protected = fence, true, c.boundary
	case ok:
		c.ambiguous = true
	default:
		c.boundary = isBlank(line)
	}
	return false
}

func (p *paragraph) defuse(line string) string {
	if isBlank(line) || listItem.MatchString(line) {
		p.open = false
	}
	spans := codeSpans{trusted: !p.open && !fenceLike(line) && !endsWithAttributes(line), open: p.open, allow: p.allow}
	defused := spans.defuse(line)
	p.open = spans.open
	return defused
}

func defuse(line string) string {
	return defuseLinks(line, nil)
}

func defuseLinks(line string, allow func(string) bool) string {
	spans := codeSpans{open: true, allow: allow}
	return spans.defuse(line)
}

func (c *codeSpans) defuse(line string) string {
	var b []byte
	var prev unit
	var labels []int
	label := -1
	content := strings.TrimRight(line, " \t\n")
	for at := 0; at < len(line); {
		u := nextUnit(line[at:])
		c.link = c.link.next(line, at, u)
		if u.is('`') {
			end := c.skip(line, at, prev)
			b = append(b, line[at:end]...)
			prev, at = u, end
			continue
		}
		if end, foreign := c.destination(line, at, prev, u); foreign {
			b = unlink(b, label)
			c.link, prev, at = outsideLink, unit{}, end
			continue
		}
		c.observe(line, at, prev, u)
		if startsMarkup(prev, u) || (prev.char == '@' && onlyLineBreakFollows(content, at)) || c.forges(line, at, prev, u) {
			b = append(b, zeroWidthSpace...)
		}
		switch {
		case c.allow == nil:
		case u.is('['):
			labels = append(labels, len(b))
		case u.is(']'):
			label = -1
			if n := len(labels); n > 0 {
				label, labels = labels[n-1], labels[:n-1]
			}
		}
		b = append(b, line[at:at+u.size]...)
		prev, at = u, at+u.size
	}
	return string(b)
}

func (c *codeSpans) skip(line string, at int, prev unit) int {
	run := markdown.Backticks(line, at)
	if c.trusted && !c.urlish && !prev.encodes('`') && !c.insideEmail(line, at) {
		closer := markdown.ClosingBackticks(line, at+run, run)
		if closer >= 0 && !strings.Contains(line[at+run:closer], "|") {
			return closer + run
		}
	}
	c.distrust()
	return at + run
}

func (c *codeSpans) observe(line string, at int, prev, u unit) {
	switch {
	case u.is(' ') || u.is('\t'):
		c.urlish = false
	case startsURL(line[at:]):
		c.urlish = true
	}
	if !c.open && (opensConstruct(line, at, prev, u) || (c.link != linkDestination && startsLinkifyScheme(line[at:]))) {
		c.distrust()
	}
}

func (c *codeSpans) insideEmail(line string, at int) bool {
	if at >= c.local.end {
		c.local = localPartAround(line, at)
	}
	return c.local.beforeDomain && c.local.earliestStart < at
}

func localPartAround(line string, at int) localPart {
	start, end := at, at
	for start > 0 && isEmailLocal(line[start-1]) {
		start--
	}
	for end < len(line) && isEmailLocal(line[end]) {
		end++
	}
	part := localPart{earliestStart: end, end: end, beforeDomain: end+1 < len(line) && line[end] == '@' && isASCIIAlphanumeric(rune(line[end+1]))}
	if i := strings.IndexFunc(line[start:end], isASCIIAlphanumeric); i >= 0 {
		part.earliestStart = start + i
	}
	return part
}

func (l linkPart) next(line string, at int, u unit) linkPart {
	switch {
	case l == linkDestination && u.is(')'):
		return outsideLink
	case l == linkDestination:
		return linkDestination
	case u.is('['):
		return linkLabel
	case u.is(']') && l == linkLabel:
		return labelEnd
	case u.is('(') && l == labelEnd && plainDestination.MatchString(line[at+u.size:]):
		return linkDestination
	case u.is(']') || l == labelEnd:
		return outsideLink
	}
	return l
}

func (c *codeSpans) distrust() {
	c.trusted, c.open = false, true
}

func opensConstruct(line string, at int, prev, u unit) bool {
	switch {
	case u.is('$'):
		return true
	case line[at] == '\\' && (u.encodes('(') || u.encodes('[')):
		return true
	case prev.is('<'):
		return startsMarkup(prev, u)
	case prev.is('['):
		return u.is('^')
	case prev.is(']'):
		return u.is('[') || u.is(':') || (u.is('(') && !plainDestination.MatchString(line[at+u.size:]))
	}
	return false
}

func startsURL(s string) bool {
	return strings.HasPrefix(s, "://") || hasPrefixFold(s, "www.")
}

func startsLinkifyScheme(s string) bool {
	return hasPrefixFold(s, "http:") || hasPrefixFold(s, "https:") || hasPrefixFold(s, "ftp:")
}

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

func isEmailLocal(b byte) bool {
	return isASCIIAlphanumeric(rune(b)) || strings.IndexByte(emailLocalSymbols, b) >= 0
}

func fenceLike(line string) bool {
	return strings.Contains(line, "```") || strings.Contains(line, "~~~")
}

func endsWithAttributes(line string) bool {
	return strings.HasSuffix(strings.TrimRight(line, " \t\n"), "}")
}

func isBlank(line string) bool {
	return strings.Trim(line, " \t\n") == ""
}

func onlyLineBreakFollows(content string, at int) bool {
	return at >= len(content) || content[at:] == "\\"
}

func nextUnit(s string) unit {
	switch {
	case len(s) > 1 && s[0] == '\\' && strings.IndexByte(asciiPunctuation, s[1]) >= 0:
		return unit{char: rune(s[1]), size: 2}
	case s[0] == '&':
		if ref := characterReference.FindString(s); ref != "" {
			if decoded := []rune(html.UnescapeString(ref)); len(decoded) == 1 {
				return unit{char: decoded[0], size: len(ref)}
			}
		}
	}
	r, size := utf8.DecodeRuneInString(s)
	return unit{char: r, size: size, literal: true}
}

func (u unit) is(char rune) bool {
	return u.literal && u.char == char
}

func (u unit) encodes(char rune) bool {
	return !u.literal && u.char == char
}

func startsMarkup(prev, next unit) bool {
	switch prev.char {
	case '@':
		return next.char == '_' || next.char == '-' || isASCIIAlphanumeric(next.char)
	case '#':
		return isASCIIDigit(next.char)
	case '[':
		return next.char == '['
	case '!':
		return isASCIIDigit(next.char) || (prev.literal && next.literal && next.char == '[')
	case '<':
		return prev.literal && next.literal && (isASCIILetter(next.char) || strings.ContainsRune("/!?", next.char))
	}
	return false
}

func isASCIILetter(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
}

func isASCIIDigit(r rune) bool {
	return r >= '0' && r <= '9'
}

func isASCIIAlphanumeric(r rune) bool {
	return isASCIILetter(r) || isASCIIDigit(r)
}

func unixNewlines(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}
