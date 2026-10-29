package render

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestDuration(t *testing.T) {
	tests := []struct {
		in   time.Duration
		want string
	}{
		{0, "0s"},
		{-time.Second, "0s"},
		{999 * time.Millisecond, "0s"},
		{45*time.Second + 900*time.Millisecond, "45s"},
		{time.Minute + 3*time.Second, "1m 3s"},
		{30 * time.Minute, "30m"},
		{time.Hour + 2*time.Minute + 5*time.Second, "1h 2m 5s"},
		{time.Hour + 5*time.Second, "1h 5s"},
		{26 * time.Hour, "26h"},
	}
	for _, tt := range tests {
		if got := Duration(tt.in); got != tt.want {
			t.Errorf("Duration(%v) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestResult(t *testing.T) {
	tests := []struct {
		body string
		want string
	}{
		{"**Done.**", "@alice\n\n**Done.**"},
		{"bob and @carol disagree; see `@decorator`", "@alice\n\nbob and @\u200bcarol disagree; see `@decorator`"},
		{"Keep the arguments as the name, and read the file behind a flag such as `-names <file>`.", "@alice\n\nKeep the arguments as the name, and read the file behind a flag such as `-names <file>`."},
		{"@alice asked twice", "@alice\n\n@\u200balice asked twice"},
		{"```ts\nimport x from \"@types/node\";\nconst v: Array<string> = [];\n```\n\nSee @bob.", "@alice\n\n```ts\nimport x from \"@types/node\";\nconst v: Array<string> = [];\n```\n\nSee @\u200bbob."},
		{"refcheck: the PR claims it fixes #2, see owner1/smoke#2 and !18 (also \"#2\").\n\n```\nkeep #2 in code\n```\n", "@alice\n\nrefcheck: the PR claims it fixes #\u200b2, see owner1/smoke#\u200b2 and !\u200b18 (also \"#\u200b2\").\n\n```\nkeep #2 in code\n```\n"},
	}
	for _, tt := range tests {
		if got := Result("alice", tt.body); got != tt.want {
			t.Errorf("Result(%q) = %q, want %q", tt.body, got, tt.want)
		}
	}
}

func TestReplyKeepsTrustedMentions(t *testing.T) {
	if got, want := Reply("alice", "Mention `@claude` to start."), "@alice\n\nMention `@claude` to start."; got != want {
		t.Fatalf("Reply = %q, want %q", got, want)
	}
}

func TestInline(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"Reading VERSION", "Reading VERSION"},
		{"Fetching archive & diff", "Fetching archive &amp; diff"},
		{"multi\nline\ttitle", "multi line title"},
		{"ping @owner1 now", "ping @\u200bowner1 now"},
		{"Checking #2 and owner1/smoke!18", "Checking #\u200b2 and owner1/smoke!\u200b18"},
		{"<img src=x onerror=alert(1)>", "&lt;img src=x onerror=alert(1)&gt;"},
		{"</details><details open>", "&lt;/details&gt;&lt;details open&gt;"},
		{"[click](http://evil)", `\[click\](http://evil)`},
		{"![pixel](http://evil/p.png)", `!\[pixel\](http://evil/p.png)`},
		{`trailing backslash \`, `trailing backslash \\`},
		{"[[https://t.example/p.png]] ```x", "\\[\u200b\\[https://t.example/p.png\\]\\] ```x"},
	}
	for _, tt := range tests {
		if got := Inline(tt.in); got != tt.want {
			t.Errorf("Inline(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
	if long := Inline(strings.Repeat("a", 500)); utf8.RuneCountInString(long) != maxLineRunes {
		t.Fatalf("long inline = %d runes", utf8.RuneCountInString(long))
	}
}

func TestCount(t *testing.T) {
	tests := []struct {
		in   int64
		want string
	}{
		{0, "0"}, {7, "7"}, {999, "999"}, {1000, "1,000"}, {98000, "98,000"}, {123456, "123,456"}, {1234567, "1,234,567"}, {-5, "0"},
	}
	for _, tt := range tests {
		if got := count(tt.in); got != tt.want {
			t.Errorf("count(%d) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestPlural(t *testing.T) {
	for n, want := range map[int]string{0: "0 steps", 1: "1 step", 6: "6 steps", 1200: "1,200 steps"} {
		if got := Plural(n, "step"); got != want {
			t.Errorf("Plural(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestFailure(t *testing.T) {
	tests := map[string]string{
		"timed out after 30m":                 "❌ `review` failed: timed out after 30m",
		"POST <url>: 403 [locked] by @owner1": "❌ `review` failed: POST &lt;url&gt;: 403 \\[locked\\] by @\u200bowner1",
	}
	for reason, want := range tests {
		if got := Failure("review", reason); got != want {
			t.Errorf("Failure(%q) = %q, want %q", reason, got, want)
		}
	}
}

func TestLine(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"", ""},
		{"  Fetching\tarchive \n", "Fetching archive"},
		{"first\r\nsecond\n\nthird", "first second third"},
	}
	for _, tt := range tests {
		if got := Line(tt.in); got != tt.want {
			t.Errorf("Line(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
	long := Line(strings.Repeat("é", 500))
	if utf8.RuneCountInString(long) != maxLineRunes || !strings.HasSuffix(long, "…") {
		t.Fatalf("long line = %d runes", utf8.RuneCountInString(long))
	}
}

func TestBytes(t *testing.T) {
	tests := []struct {
		in   int64
		want string
	}{
		{-1, "0 B"},
		{0, "0 B"},
		{999, "999 B"},
		{1000, "1 KB"},
		{1463, "1.5 KB"},
		{12_400_000, "12.4 MB"},
		{500_000_000, "500 MB"},
		{2_500_000_000, "2.5 GB"},
	}
	for _, tt := range tests {
		if got := Bytes(tt.in); got != tt.want {
			t.Errorf("Bytes(%d) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
