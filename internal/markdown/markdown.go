package markdown

import (
	"iter"
	"strings"
)

const tabStop = 4

type Line struct {
	Text string
	Code bool
}

type Fence struct {
	char   byte
	length int
	Indent int
}

func Lines(body string) iter.Seq[Line] {
	return func(yield func(Line) bool) {
		var fence Fence
		open := false
		for text := range strings.Lines(body) {
			code := open
			if open {
				open = !fence.Closes(text)
			} else {
				fence, open = OpeningFence(text)
				code = open
			}
			if !yield(Line{Text: text, Code: code}) {
				return
			}
		}
	}
}

func OpeningFence(line string) (Fence, bool) {
	width, pos := indentation(line)
	if width >= tabStop || pos == len(line) || (line[pos] != '`' && line[pos] != '~') {
		return Fence{}, false
	}
	char := line[pos]
	n := runLength(line, pos, char)
	if n < 3 || (char == '`' && strings.IndexByte(line[pos+n:], '`') >= 0) {
		return Fence{}, false
	}
	return Fence{char: char, length: n, Indent: width}, true
}

func (f Fence) Closes(line string) bool {
	width, pos := indentation(line)
	if width >= tabStop {
		return false
	}
	n := runLength(line, pos, f.char)
	return n >= f.length && isBlank(line[pos+n:])
}

func IsQuote(line string) bool {
	width, pos := indentation(line)
	return width < tabStop && strings.HasPrefix(line[pos:], ">")
}

type CodeSpans struct {
	line    string
	lastRun map[int]int
}

func NewCodeSpans(line string) CodeSpans {
	c := CodeSpans{line: line}
	for i := 0; i < len(line); {
		next := strings.IndexByte(line[i:], '`')
		if next < 0 {
			break
		}
		i += next
		n := runLength(line, i, '`')
		if c.lastRun == nil {
			c.lastRun = make(map[int]int)
		}
		c.lastRun[n] = i
		i += n
	}
	return c
}

func Backticks(line string, at int) int {
	return runLength(line, at, '`')
}

func (c CodeSpans) Skip(i int) int {
	n := Backticks(c.line, i)
	if c.lastRun[n] > i {
		return ClosingBackticks(c.line, i+n, n) + n
	}
	return i + n
}

func indentation(line string) (width, pos int) {
	for ; pos < len(line); pos++ {
		switch line[pos] {
		case ' ':
			width++
		case '\t':
			width += tabStop - width%tabStop
		default:
			return width, pos
		}
	}
	return width, pos
}

func isBlank(s string) bool {
	return strings.Trim(s, " \t\n\r") == ""
}

func runLength(s string, i int, c byte) int {
	n := 0
	for i+n < len(s) && s[i+n] == c {
		n++
	}
	return n
}

func ClosingBackticks(line string, from, n int) int {
	for j := from; j < len(line); {
		if line[j] != '`' {
			j++
			continue
		}
		m := runLength(line, j, '`')
		if m == n {
			return j
		}
		j += m
	}
	return -1
}
