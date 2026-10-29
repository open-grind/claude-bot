package markdown

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLines(t *testing.T) {
	body := "text\n```go\ncode\n```\n   ~~~\n~~~~ not closing\n~~~\nafter\n    ```indented four\n"
	var code []bool
	for line := range Lines(body) {
		code = append(code, line.Code)
	}
	if want := []bool{false, true, true, true, true, true, true, false, false}; !slices.Equal(code, want) {
		t.Fatalf("code = %v, want %v", code, want)
	}
}

func TestOpeningFence(t *testing.T) {
	tests := []struct {
		line   string
		ok     bool
		indent int
	}{
		{"```\n", true, 0},
		{"~~~", true, 0},
		{"````go title=\"x\"\n", true, 0},
		{"~~~ info with ` backtick\n", true, 0},
		{"   ```\n", true, 3},
		{"``\n", false, 0},
		{"``` a`b\n", false, 0},
		{"    ```\n", false, 0},
		{"\t```\n", false, 0},
		{" \t```\n", false, 0},
		{"\v```\n", false, 0},
		{"- ```\n", false, 0},
		{"> ```\n", false, 0},
		{"\n", false, 0},
	}
	for _, tt := range tests {
		f, ok := OpeningFence(tt.line)
		if ok != tt.ok || (ok && f.Indent != tt.indent) {
			t.Errorf("OpeningFence(%q) = %+v, %v; want ok %v, indent %d", tt.line, f, ok, tt.ok, tt.indent)
		}
	}
}

func TestFenceCloses(t *testing.T) {
	backticks, _ := OpeningFence("````go\n")
	tests := []struct {
		line string
		want bool
	}{
		{"````\n", true},
		{"`````", true},
		{"   ````  \t\n", true},
		{"````\r\n", true},
		{"````\v\n", false},
		{"````\f\n", false},
		{"```\n", false},
		{"~~~~\n", false},
		{"````go\n", false},
		{"    ````\n", false},
		{"\t````\n", false},
		{"  \t````\n", false},
		{"\n", false},
	}
	for _, tt := range tests {
		if got := backticks.Closes(tt.line); got != tt.want {
			t.Errorf("Closes(%q) = %v, want %v", tt.line, got, tt.want)
		}
	}
}

func TestCodeSpansSkip(t *testing.T) {
	tests := []struct {
		line string
		at   int
		want int
	}{
		{"a `b` c", 2, 5},
		{"a ``b ` c`` d", 2, 11},
		{"a `unclosed", 2, 3},
		{"a ``` b", 2, 5},
		{"a ` b `` c `", 2, 12},
		{"a ` b `` c `", 6, 8},
		{"`` a ` b ``` c ``", 0, 17},
		{"`` a ` b ``` c ``", 5, 6},
		{"`` a ` b ``` c ``", 9, 12},
		{"x ``", 2, 4},
	}
	for _, tt := range tests {
		if got := NewCodeSpans(tt.line).Skip(tt.at); got != tt.want {
			t.Errorf("Skip(%q, %d) = %d, want %d", tt.line, tt.at, got, tt.want)
		}
	}
}

func TestCodeSpansAreLinearInTheBacktickRuns(t *testing.T) {
	var b strings.Builder
	for n := 1; b.Len() < 4<<20; n++ {
		b.WriteString(strings.Repeat("`", n) + " ")
	}
	line := b.String()
	started := time.Now()
	code := NewCodeSpans(line)
	for i := 0; i < len(line); {
		if line[i] != '`' {
			i++
			continue
		}
		next := code.Skip(i)
		if next != i+runLength(line, i, '`') {
			t.Fatalf("Skip(%d) = %d, want the unmatched run skipped", i, next)
		}
		i = next
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("skipping %d bytes of unmatched runs of distinct lengths took %v, want linear time", len(line), elapsed)
	}
}

func TestIsQuote(t *testing.T) {
	for line, want := range map[string]bool{"> quoted": true, "   > indented": true, "    > code": false, "\t> code": false, "not > quote": false} {
		if got := IsQuote(line); got != want {
			t.Errorf("IsQuote(%q) = %v, want %v", line, got, want)
		}
	}
}
