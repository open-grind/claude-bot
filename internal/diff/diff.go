package diff

import (
	"bufio"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
)

const (
	readBuffer = 64 << 10
	maxSpans   = 1 << 18
	maxRange   = 50
)

var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

type span struct {
	first int
	last  int
}

type Lines struct {
	files     map[string][]span
	Truncated bool
}

func Read(r io.Reader, limit int64) (Lines, error) {
	return read(r, limit, maxSpans)
}

func read(r io.Reader, limit int64, spanLimit int) (Lines, error) {
	source := &io.LimitedReader{R: r, N: limit + 1}
	p := parser{lines: Lines{files: map[string][]span{}}, spanLimit: spanLimit}
	in := bufio.NewReaderSize(source, readBuffer)
	for {
		line, err := readLine(in)
		if line != "" || err == nil {
			p.line(line)
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return Lines{}, err
		}
	}
	if source.N == 0 {
		p.lines.Truncated = true
	}
	return p.lines, nil
}

func readLine(in *bufio.Reader) (string, error) {
	chunk, err := in.ReadSlice('\n')
	line := string(chunk)
	for errors.Is(err, bufio.ErrBufferFull) {
		_, err = in.ReadSlice('\n')
	}
	return strings.TrimSuffix(line, "\n"), err
}

type parser struct {
	lines     Lines
	spanLimit int
	spans     int
	file      string
	oldLeft   int
	newLeft   int
}

func (p *parser) line(s string) {
	if p.oldLeft > 0 || p.newLeft > 0 {
		p.content(s)
		return
	}
	switch {
	case strings.HasPrefix(s, "diff --git "):
		p.file = ""
	case strings.HasPrefix(s, "+++ "):
		p.file = newPath(s[len("+++ "):])
	case strings.HasPrefix(s, "@@ "):
		p.hunk(s)
	}
}

func (p *parser) content(s string) {
	marker := byte(' ')
	if s != "" {
		marker = s[0]
	}
	switch marker {
	case ' ':
		p.oldLeft--
		p.newLeft--
	case '-':
		p.oldLeft--
	case '+':
		p.newLeft--
	case '\\':
	default:
		p.oldLeft, p.newLeft = 0, 0
		p.line(s)
	}
}

func (p *parser) hunk(s string) {
	m := hunkHeader.FindStringSubmatch(s)
	if m == nil {
		return
	}
	p.oldLeft = count(m[2])
	p.newLeft = count(m[4])
	first, _ := strconv.Atoi(m[3])
	if p.file == "" || p.newLeft == 0 {
		return
	}
	if p.spans == p.spanLimit {
		p.lines.Truncated = true
		return
	}
	p.spans++
	p.lines.files[p.file] = append(p.lines.files[p.file], span{first: first, last: first + p.newLeft - 1})
}

func count(s string) int {
	if s == "" {
		return 1
	}
	n, _ := strconv.Atoi(s)
	return n
}

func newPath(s string) string {
	s = strings.TrimSuffix(s, "\t")
	if strings.HasPrefix(s, `"`) {
		unquoted, err := strconv.Unquote(s)
		if err != nil {
			return ""
		}
		s = unquoted
	}
	file, ok := strings.CutPrefix(s, "b/")
	if !ok {
		return ""
	}
	return file
}

func (l Lines) Anchor(file string, line, end int) (extra int, ok bool) {
	if line <= 0 {
		return 0, false
	}
	for _, s := range l.files[file] {
		if line >= s.first && line <= s.last {
			last := min(max(end, line), s.last, line+maxRange-1)
			return last - line, true
		}
	}
	return 0, false
}

func (l Lines) Files() int {
	return len(l.files)
}
