package render

import (
	"bytes"
	"net/url"
	"path"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	containerMarkers = " \t>*+-.)0123456789"
	linkifyTriggers  = " \t*_~(>"
)

type Repo struct {
	Site  string
	Owner string
	Name  string
}

func (r Repo) Result(requester, body string) string {
	return Reply(requester, neutralize(body, r.allows))
}

func (r Repo) allows(target string) bool {
	site, err := url.Parse(r.Site)
	if err != nil || site.Host == "" || strings.ContainsFunc(target, unsafeInLink) || strings.Count(target, "://") != 1 {
		return false
	}
	u, err := url.Parse(target)
	if err != nil || u.User != nil || u.RawPath != "" || !strings.EqualFold(u.Scheme, site.Scheme) || !strings.EqualFold(u.Host, site.Host) {
		return false
	}
	repo := path.Join("/", site.Path, r.Owner, r.Name)
	inside := path.Clean("/" + u.Path)
	return strings.EqualFold(inside, repo) || hasPrefixFold(inside, repo+"/")
}

func (c *codeSpans) destination(line string, at int, prev, u unit) (end int, foreign bool) {
	if c.allow == nil || !prev.is(']') || !u.is('(') {
		return 0, false
	}
	dest := plainDestination.FindString(line[at+u.size:])
	if dest == "" {
		return 0, false
	}
	end = at + u.size + len(dest)
	if c.allow(decode(dest[:len(dest)-1])) {
		c.kept = end
		return 0, false
	}
	return end, true
}

func unlink(b []byte, label int) []byte {
	b = append(b[:len(b)-1], zeroWidthSpace...)
	if label < 0 {
		return b
	}
	return slices.Replace(b, label, label+1, []byte(zeroWidthSpace)...)
}

func (c *codeSpans) forges(line string, at int, prev, u unit) bool {
	switch {
	case c.allow == nil:
		return false
	case u.is('('):
		return prev.is(']') && at >= c.kept
	case u.is('['):
		return strings.Trim(line[:at], containerMarkers) == "" && opensDefinition(line[at+u.size:])
	case at < c.kept:
		return false
	case u.char == ':':
		return startsAuthority(line[at+u.size:]) && c.foreignURL(line, at)
	}
	return hasPrefixFold(line[at:], "www.") && (prev.char == 0 || strings.ContainsRune(linkifyTriggers, prev.char))
}

func opensDefinition(label string) bool {
	for i := 0; i < len(label); i++ {
		switch label[i] {
		case '\\':
			i++
		case ']':
			return strings.HasPrefix(label[i+1:], ":")
		}
	}
	return true
}

func startsAuthority(s string) bool {
	for range 2 {
		if s == "" {
			return false
		}
		u := nextUnit(s)
		if u.char != '/' {
			return false
		}
		s = s[u.size:]
	}
	return true
}

func (c *codeSpans) foreignURL(line string, at int) bool {
	start := at
	for start > 0 && isSchemeByte(line[start-1]) {
		start--
	}
	target := []byte(line[start:at])
	separators := 0
	for i := at; i < len(line); {
		u := nextUnit(line[i:])
		if u.char == ' ' || u.char == '\t' || u.char == '\n' {
			break
		}
		if unsafeInLink(u.char) {
			return true
		}
		target = utf8.AppendRune(target, u.char)
		if bytes.HasSuffix(target, []byte("://")) {
			if separators++; separators > 1 {
				return true
			}
		}
		i += u.size
	}
	return !c.allow(string(target))
}

func decode(s string) string {
	var b []byte
	for at := 0; at < len(s); {
		u := nextUnit(s[at:])
		b = utf8.AppendRune(b, u.char)
		at += u.size
	}
	return string(b)
}

func isSchemeByte(b byte) bool {
	return isASCIIAlphanumeric(rune(b)) || b == '+' || b == '.' || b == '-'
}

func unsafeInLink(r rune) bool {
	return r <= ' ' || r > '~' || r == '\\' || r == '|'
}
