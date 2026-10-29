package render

import (
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"git.opengrind.org/open-grind/claude-bot/internal/markdown"
)

const z = zeroWidthSpace

var (
	literalMarkup  = regexp.MustCompile(`(?:^|[^\\])(?:\\\\)*(?:@[0-9A-Za-z_-]|!\[|\[\[|<[A-Za-z/!?])`)
	issueReference = regexp.MustCompile(`(?:^|[^&])#[0-9]|![0-9]`)
)

func protectedLines(body string) []bool {
	fences := codeFences{boundary: true}
	var kept []bool
	for line := range strings.Lines(unixNewlines(body)) {
		kept = append(kept, fences.protects(line))
	}
	return kept
}

func maskCodeSpans(line string) string {
	masked := []byte(line)
	for i := 0; i < len(masked); {
		switch {
		case masked[i] == '\\' && i+1 < len(masked) && strings.IndexByte(asciiPunctuation, masked[i+1]) >= 0:
			i += 2
		case masked[i] == '`':
			run := markdown.Backticks(line, i)
			closer := markdown.ClosingBackticks(line, i+run, run)
			if closer < 0 {
				i += run
				continue
			}
			for j := i + run; j < closer; j++ {
				masked[j] = ' '
			}
			i = closer + run
		default:
			i++
		}
	}
	return string(masked)
}

func forgejoYAMLSeparator(line string) bool {
	idx := 0
	for ; idx < len(line); idx++ {
		if line[idx] >= utf8.RuneSelf {
			r, size := utf8.DecodeRuneInString(line[idx:])
			if !unicode.IsSpace(r) {
				return false
			}
			idx += size
			continue
		}
		if line[idx] != ' ' {
			break
		}
	}
	dashes := 0
	for ; idx < len(line) && line[idx] == '-'; idx++ {
		dashes++
	}
	if dashes < 3 {
		return false
	}
	for ; idx < len(line); idx++ {
		if line[idx] >= utf8.RuneSelf {
			r, size := utf8.DecodeRuneInString(line[idx:])
			if !unicode.IsSpace(r) {
				return false
			}
			idx += size
			continue
		}
		if line[idx] != ' ' {
			return false
		}
	}
	return true
}

func forgejoFrontMatter(lines []string) int {
	if len(lines) == 0 || !forgejoYAMLSeparator(strings.TrimSuffix(lines[0], "\n")) {
		return 0
	}
	for i := 1; i < len(lines); i++ {
		if forgejoYAMLSeparator(strings.TrimSuffix(lines[i], "\n")) {
			return i + 1
		}
	}
	return 0
}

func defusedFrontMatter(lines []string) int {
	if len(lines) == 0 || !opensFrontMatter(lines[0]) {
		return 0
	}
	for i := 1; i < len(lines); i++ {
		if closesFrontMatter(lines[i]) {
			return i + 1
		}
	}
	return len(lines)
}

func checkFrontMatter(t *testing.T, in string, inLines, outLines []string) int {
	t.Helper()
	if forgejoYAMLSeparator(strings.TrimSuffix(outLines[0], "\n")) {
		t.Fatalf("Neutralize(%q) starts with %q, which Forgejo reads as a YAML front matter separator", in, outLines[0])
	}
	defused := defusedFrontMatter(inLines)
	if extracted := forgejoFrontMatter(inLines); extracted > defused {
		t.Fatalf("Neutralize(%q) fully defuses %d lines, but Forgejo reads the first %d as front matter", in, defused, extracted)
	}
	for i := range defused {
		want := defuse(inLines[i])
		if i == 0 {
			want = z + want
		}
		switch {
		case outLines[i] != want:
			t.Fatalf("Neutralize(%q) turned front matter line %q into %q, want the full defuse %q", in, inLines[i], outLines[i], want)
		case literalMarkup.MatchString(outLines[i]) || issueReference.MatchString(outLines[i]):
			t.Fatalf("Neutralize(%q) left live markup in front matter line %q, where backticks are literal", in, outLines[i])
		}
	}
	return defused
}

func checkNeutralized(t *testing.T, in, got string) {
	t.Helper()
	normalized := unixNewlines(in)
	if strings.ReplaceAll(got, z, "") != strings.ReplaceAll(normalized, z, "") {
		t.Fatalf("Neutralize(%q) = %q changed more than line endings and zero-width spaces", in, got)
	}
	if again := Neutralize(got); again != got {
		t.Fatalf("neutralize is not idempotent on %q: %q then %q", in, got, again)
	}
	if normalized == "" {
		return
	}
	inLines, outLines := strings.SplitAfter(normalized, "\n"), strings.SplitAfter(got, "\n")
	front := checkFrontMatter(t, in, inLines, outLines)
	for i, kept := range protectedLines(normalized) {
		switch {
		case i < front:
		case kept && outLines[i] != inLines[i]:
			t.Fatalf("Neutralize(%q) altered protected line %q into %q", in, inLines[i], outLines[i])
		case !kept && literalMarkup.MatchString(maskCodeSpans(outLines[i])):
			t.Fatalf("Neutralize(%q) left live markup %q outside code spans in line %q", in, literalMarkup.FindString(maskCodeSpans(outLines[i])), outLines[i])
		case !kept && issueReference.MatchString(maskCodeSpans(outLines[i])):
			t.Fatalf("Neutralize(%q) left issue reference %q outside code spans in line %q", in, issueReference.FindString(maskCodeSpans(outLines[i])), outLines[i])
		}
	}
}

func TestNeutralize(t *testing.T) {
	const rust = "```rust\nlet v: Vec<u8> = vec![1];\nlet x = <T as Into<U>>::into;\n```"
	tests := []struct {
		name, in, want string
	}{
		{"inline image", "See ![pixel](https://tracker.example/p.png) here.", "See !" + z + "[pixel](https://tracker.example/p.png) here."},
		{"reference image", "![logo][1]\n\n[1]: https://tracker.example/l.png", "!" + z + "[logo][1]\n\n[1]: https://tracker.example/l.png"},
		{"html image", `<img src="https://tracker.example/p.png">`, "<" + z + `img src="https://tracker.example/p.png">`},
		{"closing tag, comment and processing instruction", "</details> <!-- x --> <?php", "<" + z + "/details> <" + z + "!-- x --> <" + z + "?php"},
		{"shortlink image", "[[https://tracker.example/p.png]]", "[" + z + "[https://tracker.example/p.png]]"},
		{"shortlink behind a character reference", "&#91;[https://tracker.example/p.png]]", "&#91;" + z + "[https://tracker.example/p.png]]"},
		{"shortlink behind an escape", "[\\[https://tracker.example/p.png]]", "[" + z + "\\[https://tracker.example/p.png]]"},
		{"inline code is copied verbatim", "Use `vec![1, 2]` and `Vec<T>`.", "Use `vec![1, 2]` and `Vec<T>`."},
		{"placeholder in inline code", "Read the names file behind a flag such as `-names <file>`.", "Read the names file behind a flag such as `-names <file>`."},
		{"references and shortlinks in inline code", "`#12` `owner1/pub#3` `!4` `[[x.png]]` `![a](b)` <- #5", "`#12` `owner1/pub#3` `!4` `[[x.png]]` `![a](b)` <- #" + z + "5"},
		{"longer delimiters", "``a ` <b>`` and `<i>` @c", "``a ` <b>`` and `<i>` @" + z + "c"},
		{"a lone less-than sign keeps inline code", "if n < 0, use `Vec<T>`", "if n < 0, use `Vec<T>`"},
		{"plain link before inline code", "- [a.go:7](http://h/a.go#L7): use `-names <file>` and `@x`", "- [a.go:7](http://h/a.go#L7): use `-names <file>` and `@x`"},
		{"citation link before inline code", "[1](http://localhost:3300/owner1/pub/issues/5#issuecomment-42) see `@orgpub #1`", "[1](http://localhost:3300/owner1/pub/issues/5#issuecomment-42) see `@orgpub #1`"},
		{"emphasized inline code", "**`@orgpub #1`**", "**`@orgpub #1`**"},
		{"scheme token before inline code", "http:x `https://example.com @orgpub #1 `", "http:x `https://example.com @" + z + "orgpub #" + z + "1 `"},
		{"scheme in prose before inline code", "- The scheme check accepts http: but `curl https://a.io -u @orgpub #1` fails.", "- The scheme check accepts http: but `curl https://a.io -u @" + z + "orgpub #" + z + "1` fails."},
		{"scheme after a parenthesis", "(http: `https://a.io @orgpub owner1/pub#1`)", "(http: `https://a.io @" + z + "orgpub owner1/pub#" + z + "1`)"},
		{"ftp scheme glued to inline code", "x ftp:`https://example.com @orgpub #1 `", "x ftp:`https://example.com @" + z + "orgpub #" + z + "1 `"},
		{"scheme in capitals", "HTTP:x `https://example.com @orgpub #1 `", "HTTP:x `https://example.com @" + z + "orgpub #" + z + "1 `"},
		{"scheme behind a bracket that opens no link", "a](http:x) `https://a.io @orgpub #1 `", "a](http:x) `https://a.io @" + z + "orgpub #" + z + "1 `"},
		{"scheme behind a bracket inside a link destination", "[x](http:a[b) c](http:y) `https://a.io @orgpub #1`", "[x](http:a[b) c](http:y) `https://a.io @" + z + "orgpub #" + z + "1`"},
		{"scheme behind a label that inline code ends", "[a]`x`(http:y) `https://a.io @orgpub #1`", "[a]`x`(http:y) `https://a.io @" + z + "orgpub #" + z + "1`"},
		{"scheme behind a label with nested brackets", "[a [b] c](http:x) `https://a.io @orgpub #1`", "[a [b] c](http:x) `https://a.io @" + z + "orgpub #" + z + "1`"},
		{"inline code inside an email address", "x a`b@example.com @orgpub #1 `", "x a`b@" + z + "example.com @" + z + "orgpub #" + z + "1 `"},
		{"inline code inside a dotted email address", "foo.a`b@x.io @orgpub `", "foo.a`b@" + z + "x.io @" + z + "orgpub `"},
		{"inline code inside an email address after a parenthesis", "(a`b@x.io @orgpub `)", "(a`b@" + z + "x.io @" + z + "orgpub `)"},
		{"unclosed backtick defuses the rest", "a `b <img src=x> @c", "a `b <" + z + "img src=x> @" + z + "c"},
		{"span continuing from the previous line", "a `b\nc` <b>Q</b> `d`", "a `b\nc` <" + z + "b>Q<" + z + "/b> `d`"},
		{"lazy continuation keeps the paragraph open", "- a `b\n  c` <b> `d`", "- a `b\n  c` <" + z + "b> `d`"},
		{"blank line ends the paragraph", "a `b\n\n`<b>` @c", "a `b\n\n`<b>` @" + z + "c"},
		{"list item starts a new paragraph", "- a `b\n* `<b>` @c", "- a `b\n* `<b>` @" + z + "c"},
		{"ordered list item may continue the paragraph", "a `b\n2. c` <b> `d`", "a `b\n2. c` <" + z + "b> `d`"},
		{"kept fence ends the paragraph", "a `b\n\n```\nx\n```\n`<b>`", "a `b\n\n```\nx\n```\n`<b>`"},
		{"link destination swallows a backtick", "[a](`x) <b>Q</b> `z`", "[a](`x) <" + z + "b>Q<" + z + "/b> `z`"},
		{"link title on the next line", "[a](/u\n'`x') <b>Q</b> `z`", "[a](/u\n'`x') <" + z + "b>Q<" + z + "/b> `z`"},
		{"reference link label", "[a][`x] <b>Q</b> `z`", "[a][`x] <" + z + "b>Q<" + z + "/b> `z`"},
		{"reference definition", "[a]: `x <b>Q</b> `z`", "[a]: `x <" + z + "b>Q<" + z + "/b> `z`"},
		{"footnote reference", "[^`x] <b>Q</b> `z`", "[^`x] <" + z + "b>Q<" + z + "/b> `z`"},
		{"table pipes split inline code", "| `a | <b>Q</b> | b` |", "| `a | <" + z + "b>Q<" + z + "/b> | b` |"},
		{"dollar math", "$x `$ <b>Q</b> `z`", "$x `$ <" + z + "b>Q<" + z + "/b> `z`"},
		{"backslash math", "\\(x `\\) <b>Q</b> `z`", "\\(x `\\) <" + z + "b>Q<" + z + "/b> `z`"},
		{"heading attributes", "## `x <b>Q</b> {title=\"`\"}", "## `x <" + z + "b>Q<" + z + "/b> {title=\"`\"}"},
		{"setext heading attributes", "`x <b>Q</b> {title=\"`\"}\n---", "`x <" + z + "b>Q<" + z + "/b> {title=\"`\"}\n---"},
		{"after an escaped backtick", "\\``<b>Q</b>`", "\\``<" + z + "b>Q<" + z + "/b>`"},
		{"inside a url", "see www.a.com/`x <b>Q</b> `z` and http://a/`<i>`", "see www.a.com/`x <" + z + "b>Q<" + z + "/b> `z` and http://a/`<" + z + "i>`"},
		{"inline code in a fence info string", "~~~ `<b>`\n@a\n~~~", "~~~ `<" + z + "b>`\n@a\n~~~"},
		{"escaped backticks do not hide html", "a \\`<img src=\"https://tracker.example/p.png\">\\` b", "a \\`<" + z + "img src=\"https://tracker.example/p.png\">\\` b"},
		{"escaped backticks do not hide images", "\\`![px](https://tracker.example/p.png)\\`", "\\`!" + z + "[px](https://tracker.example/p.png)\\`"},
		{"links and prose stay", "[1](http://localhost:3300/owner1/pub/issues/5#issuecomment-42) a < b, 1<2", "[1](http://localhost:3300/owner1/pub/issues/5#issuecomment-42) a < b, 1<2"},
		{"start of text", "@alice said so", "@" + z + "alice said so"},
		{"several mentions", "@a and @b-c, @d_e.", "@" + z + "a and @" + z + "b-c, @" + z + "d_e."},
		{"team", "ping @org/team", "ping @" + z + "org/team"},
		{"leading hyphen or underscore", "@-a @_b", "@" + z + "-a @" + z + "_b"},
		{"bold and parenthesis", "**@alice** (@bob)", "**@" + z + "alice** (@" + z + "bob)"},
		{"after punctuation and emphasis", "x.@alice _x_@owner1 y", "x.@" + z + "alice _x_@" + z + "owner1 y"},
		{"after a linkified domain", "see www.example.com@owner1 y", "see www.example.com@" + z + "owner1 y"},
		{"blockquote", "> @alice wrote", "> @" + z + "alice wrote"},
		{"email", "mail a@b.example", "mail a@" + z + "b.example"},
		{"bare at", "an @ sign and @. too", "an @ sign and @. too"},
		{"mention across a hard line break", "@  \nowner1 and @\\\nmaint, @ \t\n", "@" + z + "  \nowner1 and @" + z + "\\\nmaint, @" + z + " \t\n"},
		{"text after the at sign is no line break", "@ x \n@ \\x\n@\\ \t", "@ x \n@ \\x\n@" + z + "\\ \t"},
		{"escaped login start", "@\\_x and \\@owner1", "@" + z + "\\_x and \\@" + z + "owner1"},
		{"mention behind character references", "&#64;owner1 &commat;maint &#x40;reader @&#111;wner1", "&#64;" + z + "owner1 &commat;" + z + "maint &#x40;" + z + "reader @" + z + "&#111;wner1"},
		{"unknown entity is literal", "&nosuch;@owner1", "&nosuch;@" + z + "owner1"},
		{"inline code mention", "use `@property` here, @alice", "use `@property` here, @" + z + "alice"},
		{"autolink wins over code span", "<http://a`b> @owner1 `", "<" + z + "http://a`b> @" + z + "owner1 `"},
		{"html attribute wins over code span", "<span title=\"`\">@owner1 `</span>", "<" + z + "span title=\"`\">@" + z + "owner1 `<" + z + "/span>"},
		{"non-ascii login start untouched", "@élan", "@élan"},
		{"issue and pull references", "fixes #2, see owner1/smoke#2 and !18 (also \"#2\")", "fixes #" + z + "2, see owner1/smoke#" + z + "2 and !" + z + "18 (also \"#" + z + "2\")"},
		{"references behind escapes and character references", "\\#2 &#35;3 \\!4 &#33;5 #&#54;", "\\#" + z + "2 &#35;" + z + "3 \\!" + z + "4 &#33;" + z + "5 #" + z + "&#54;"},
		{"headings, anchors and operators are no references", "## 2 ways\n[a.go:7](http://h/a.go#L7) #x a!=b !x", "## 2 ways\n[a.go:7](http://h/a.go#L7) #x a!=b !x"},
		{"already neutralized", "@" + z + "alice !" + z + "[x](y) <" + z + "b> #" + z + "2", "@" + z + "alice !" + z + "[x](y) <" + z + "b> #" + z + "2"},
		{"empty", "", ""},
		{"crlf and lone cr normalized", "a\r\n@bob\rc", "a\n@" + z + "bob\nc"},
		{"fence at the document start is kept", rust, rust},
		{"references in a kept fence stay", "Fixes #2:\n\n```\nkeep #2 and !3\n```", "Fixes #" + z + "2:\n\n```\nkeep #2 and !3\n```"},
		{"fence after a blank line is kept", "Fix:\n\n" + rust + "\n\n@owner1 <b>", "Fix:\n\n" + rust + "\n\n@" + z + "owner1 <" + z + "b>"},
		{"fence right after a kept fence is kept", "```\n@a\n```\n~~~\n@b\n~~~\n@c", "```\n@a\n```\n~~~\n@b\n~~~\n@" + z + "c"},
		{"markup in the info string of a kept fence is defused", "Here:\n\n```\"><img\tsrc=https://t.example/p.png>\nlet v: Vec<u8> = vec![1];\n```\n", "Here:\n\n```\"><" + z + "img\tsrc=https://t.example/p.png>\nlet v: Vec<u8> = vec![1];\n```\n"},
		{"mention markup in the info string of a kept fence is defused", "~~~\"><a\fhref=\"http://localhost:3300/orgpub\"\fclass=\"mention\">@orgpub</a\n@a <b>\n~~~", "~~~\"><" + z + "a\fhref=\"http://localhost:3300/orgpub\"\fclass=\"mention\">@" + z + "orgpub<" + z + "/a\n@a <b>\n~~~"},
		{"kept fence runs to the end when unclosed", "\n```go\n@a <b>\n", "\n```go\n@a <b>\n"},
		{"longer and mixed closers", "````\n```\n~~~~\n@a\n   ````  \t\n@b", "````\n```\n~~~~\n@a\n   ````  \t\n@" + z + "b"},
		{"vertical tab and form feed do not close", "```\n@a\n```\v\n```\f\n```\n<img src=x>\n```", "```\n@a\n```\v\n```\f\n```\n<" + z + "img src=x>\n```"},
		{"a closer with an info string does not close", "```\n```go\n@a\n```\n@b", "```\n```go\n@a\n```\n@" + z + "b"},
		{"fence interrupting a paragraph is not kept", "text\n```\n@a\n```", "text\n```\n@" + z + "a\n```"},
		{"a blank line inside an unkept fence keeps it unkept", "text\n```\nfoo\n\n```\n<img src=x>\n```\n@a\n```", "text\n```\nfoo\n\n```\n<" + z + "img src=x>\n```\n@" + z + "a\n```"},
		{"lone carriage return closes no kept fence", "```\nx\r```\n<img src=x>", "```\nx\n```\n<" + z + "img src=x>"},
		{"indented fence makes the rest ambiguous", "1. x\n\n   ```\ntext\n@owner1 y\n\n```\n@maint\n```", "1. x\n\n   ```\ntext\n@" + z + "owner1 y\n\n```\n@" + z + "maint\n```"},
		{"list item ends its fence", "- item\n  ```\n<img src=x>", "- item\n  ```\n<" + z + "img src=x>"},
		{"container fence closed by an indented line", "- x\n    ```\n  ```\n  -\n\n  ```\n\n```\n<img src=x>\n```", "- x\n    ```\n  ```\n  -\n\n  ```\n\n```\n<" + z + "img src=x>\n```"},
		{"tab-indented fence is not a fence", "\t```\n\n```\n@a\n```", "\t```\n\n```\n@a\n```"},
		{"backtick info with a backtick is not a fence", "``` a`b\n@a\n\n```\n@b\n```", "``` a`b\n@" + z + "a\n\n```\n@b\n```"},
		{"list marker fence is container-only", "- ```\n  @a\n\n```\n@b\n```", "- ```\n  @" + z + "a\n\n```\n@b\n```"},
		{"html block before a fence is defused", "<div>\n```\n</div>\n\n@owner1 y\n```\n", "<" + z + "div>\n```\n<" + z + "/div>\n\n@" + z + "owner1 y\n```\n"},
		{"html comment cannot swallow a kept fence", "<!--\n\n```\n-->\n<img src=x>\n```", "<" + z + "!--\n\n```\n-->\n<img src=x>\n```"},
		{"blank line needs only spaces and tabs", "x\n\v\n```\n@a\n```", "x\n\v\n```\n@" + z + "a\n```"},
		{"shortlink in front matter", "---\nk: v `[[https://tracker.example/p.png]]` w\n---\nx", z + "---\nk: v `[" + z + "[https://tracker.example/p.png]]` w\n---\nx"},
		{"mention in front matter", "---\nk: v `(@owner1)` w\n---\nx", z + "---\nk: v `(@" + z + "owner1)` w\n---\nx"},
		{"references in front matter", "---\nk: v `(#1)` and `owner1/m8rev#1` w\n---\nx", z + "---\nk: v `(#" + z + "1)` and `owner1/m8rev#" + z + "1` w\n---\nx"},
		{"inline code after front matter is kept", "---\nk: v\n---\nUse `@property` and `[[x.png]]`, @alice", z + "---\nk: v\n---\nUse `@property` and `[[x.png]]`, @" + z + "alice"},
		{"space-padded separators", "  ---  \nk: `@a`\n ----\n`@b`", z + "  ---  \nk: `@" + z + "a`\n ----\n`@b`"},
		{"separator behind a non-breaking space and any byte", "\u00a0x---\nk: `@a`\n---\n`@b`", z + "\u00a0x---\nk: `@" + z + "a`\n---\n`@b`"},
		{"tab after the dashes counts as a separator", "---\t\nk: `@a`\n---\n`@b`", z + "---\t\nk: `@" + z + "a`\n---\n`@b`"},
		{"only a plain dash line closes front matter", "---\n`@a`\n---\t\n`@b`\n---\n`@c`", z + "---\n`@" + z + "a`\n---\t\n`@" + z + "b`\n---\n`@c`"},
		{"fence in front matter is defused", "---\nk: v\n\n~~~: x\na @owner1: y\n  ~~~\n---\n`@b`", z + "---\nk: v\n\n~~~: x\na @" + z + "owner1: y\n  ~~~\n---\n`@b`"},
		{"unclosed front matter defuses to the end", "---\nk: `@a`\n\n```\n@b\n```", z + "---\nk: `@" + z + "a`\n\n```\n@" + z + "b\n```"},
		{"text after the dashes is no separator", "--- x\n`@a`\n---", "--- x\n`@a`\n---"},
		{"dash lines after the first line are no front matter", "x\n---\n`@a`\n---", "x\n---\n`@a`\n---"},
		{"neutralized front matter stays", z + "---\nk: `@" + z + "a`\n---\n`@b`", z + "---\nk: `@" + z + "a`\n---\n`@b`"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Neutralize(tt.in)
			if got != tt.want {
				t.Fatalf("Neutralize(%q)\n got %q\nwant %q", tt.in, got, tt.want)
			}
			checkNeutralized(t, tt.in, got)
		})
	}
}

func TestNeutralizeIsLinearInTheLineLength(t *testing.T) {
	const mentions, padding = 20000, 200000
	body := strings.Repeat("@ ", mentions) + strings.Repeat(" ", padding) + "\n"
	start := time.Now()
	got := Neutralize(body)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("neutralize took %v on a %d-byte line of at signs and trailing whitespace", elapsed, len(body))
	}
	if want := strings.Repeat("@ ", mentions-1) + "@" + z + strings.Repeat(" ", padding+1) + "\n"; got != want {
		t.Fatalf("neutralize broke more than the last at sign before the line break")
	}
}

func TestNeutralizeIsLinearInCodeSpansAndLinks(t *testing.T) {
	var spans, runs strings.Builder
	for spans.Len() < 300000 {
		spans.WriteString("`<b>` [a](u) ")
	}
	spans.WriteString("](x](y <b>")
	for n := 1; runs.Len() < 300000; n++ {
		runs.WriteString(strings.Repeat("`", n) + " ")
	}
	tests := []struct {
		name, body, wantSuffix string
		defused                int
	}{
		{"spans and links", spans.String(), "`<b>` [a](u) ](x](y <" + z + "b>", 1},
		{"spans and an unmatched run", strings.Repeat("`<b>` ", 50000) + "` <i>", "` <" + z + "i>", 1},
		{"runs of every length", "`a<b>` " + runs.String() + "<i>", "<" + z + "i>", 2},
		{"spans inside one long word", strings.Repeat("a`b`", 75000) + " <i>", "a`b` <" + z + "i>", 1},
	}
	for _, tt := range tests {
		start := time.Now()
		got := Neutralize(tt.body)
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Fatalf("neutralize took %v on a %d-byte line of %s", elapsed, len(tt.body), tt.name)
		}
		if !strings.HasSuffix(got, tt.wantSuffix) || strings.Count(got, z) != tt.defused {
			t.Fatalf("%s: neutralized end %q with %d zero-width spaces", tt.name, got[len(got)-40:], strings.Count(got, z))
		}
	}
}

func TestDefuseSeesThroughEscapesOnlyWherePostProcessingDecodes(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"&lt;img src=x&gt;", "&lt;img src=x&gt;"},
		{"\\<img src=x>", "\\<img src=x>"},
		{"<&#105;mg src=x>", "<&#105;mg src=x>"},
		{"!\\[x](y) !&#91;x](y)", "!\\[x](y) !&#91;x](y)"},
		{"\\[\\[x.png\\]\\]", "\\[" + z + "\\[x.png\\]\\]"},
		{"&lbrack;&lsqb;x.png]]", "&lbrack;" + z + "&lsqb;x.png]]"},
		{"&#0000064;owner1 &#X40;maint", "&#0000064;" + z + "owner1 &#X40;" + z + "maint"},
		{"@\\-x @&#95;y", "@" + z + "\\-x @" + z + "&#95;y"},
		{"\\\\@owner1", "\\\\@" + z + "owner1"},
		{"&#;@ &#64 owner1", "&#;@ &#" + z + "64 owner1"},
	}
	for _, tt := range tests {
		if got := defuse(tt.in); got != tt.want {
			t.Errorf("defuse(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func FuzzNeutralize(f *testing.F) {
	for _, seed := range []string{
		"![x](y)", "<img src=x>", "\\`<b>\\`", "```\nx\r```\n<b>", "- a\n  ```\n<b>", "!![[", "<<a", "!\u200b[", "\r\n\r", "#2 !3 a/b#4", "&#35;5 \\#6 &#7",
		"@alice", "_x_@owner1 y", "\\` @owner1 \\`", "<div>\n```\n</div>\n\n@owner1\n```", "a@b.example", "@@a", "&#64;a", "[\\[x]]",
		"```\n@a\n```\n\n~~~\n<b>\n~~~", "text\n```\n\n```\n<b>\n```", "  ```\n```\n\n```\n@a", "````\n```\n````\n@a",
		"```\"><img\tsrc=x>\n<b>\n```", "~~~\"><a\fclass=\"mention\">@a</a\n@a\n~~~",
		"`<b>` @a", "a `b\nc` <b> `d`", "[a](`x) <b> `z`", "| `a | <b> | b` |", "$x `$ <b> `z`", "\\``<b>`", "- a `b\n* `<b>`",
		"## `x <b> {a=\"`\"}", "[^`x] <b> `z`", "``a ` <b>`` `@c`", "www.a/`x <b> `z`",
		"http:x `https://a.io @a #1 `", "a](http:x) `https://a.io @a`", "- [a](http://h/a#L7): `@a`", "x a`b@a.io @a `",
		"---\nk: `[[x.png]]`\n---\n`@a`", "\u00a0x---\nk: `(@a)`\n---", "---\n~~~\n@a\n~~~\n---", " ---\n`(#1)`\n---  \n`@b`", "---\u00a0\t\n`@a`\n---",
		"[a](http://e.example)", "[[a](https://git.example/owner1/pub)](x)", "- [a]: x", "https&#58;//e", "a:", "a:/", "(www.x", "[a](", "[a]\\(",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, in string) {
		for line := range strings.Lines(unixNewlines(in)) {
			separator := forgejoYAMLSeparator(strings.TrimSuffix(line, "\n"))
			if separator && !opensFrontMatter(line) || closesFrontMatter(line) && !separator {
				t.Fatalf("line %q: Forgejo separator %v, opens front matter %v, closes it %v", line, separator, opensFrontMatter(line), closesFrontMatter(line))
			}
		}
		checkNeutralized(t, in, Neutralize(in))
		pub.Result("alice", in)
	})
}
