package render

import (
	"strings"
	"testing"
	"time"
)

var pub = Repo{Site: "https://git.example", Owner: "Owner1", Name: "Pub"}

func TestRepoAllows(t *testing.T) {
	tests := []struct {
		target string
		want   bool
	}{
		{"https://git.example/owner1/pub", true},
		{"https://git.example/owner1/pub/issues/5#issuecomment-42", true},
		{"https://GIT.example/OWNER1/pub/src/commit/604c7d08/a%20b.go#L7-L9", true},
		{"https://git.example/owner1/pub/x/../y", true},
		{"https://git.example/owner1/pub-evil/issues/1", false},
		{"https://git.example/owner1/other/issues/1", false},
		{"https://git.example/owner1", false},
		{"https://git.example/owner1/pub/../../evil/x", false},
		{"https://git.example/owner1/pub/%2e%2e/%2e%2e/evil/x", false},
		{"https://git.example/owner1/pub%2Fx", false},
		{"https://git.example@evil.example/owner1/pub", false},
		{"https://evil.example/owner1/pub", false},
		{"https://git.example.evil.example/owner1/pub", false},
		{"https://git.example:8443/owner1/pub", false},
		{"http://git.example/owner1/pub", false},
		{"//git.example/owner1/pub", false},
		{"/owner1/pub/issues/1", false},
		{"javascript:alert(1)", false},
		{"https://git.example/owner1/pub/a?u=https://evil.example", false},
		{"https://git.example/owner1/pub/a|https://evil.example", false},
		{"https://git.example/owner1/pub/a\\..\\..\\evil", false},
		{"https://git.example/owner1/pub/é", false},
	}
	for _, tt := range tests {
		if got := pub.allows(tt.target); got != tt.want {
			t.Errorf("allows(%q) = %v, want %v", tt.target, got, tt.want)
		}
	}
	under := Repo{Site: "https://example.org/forgejo/", Owner: "owner1", Name: "pub"}
	if !under.allows("https://example.org/forgejo/owner1/pub/issues/1") || under.allows("https://example.org/owner1/pub/issues/1") {
		t.Error("a Forgejo under a sub-path must allow only its own repository paths")
	}
	if (Repo{Owner: "owner1", Name: "pub"}).allows("/owner1/pub") {
		t.Error("without a site every link must go")
	}
}

func TestRepoResultKeepsOnlyRepositoryLinks(t *testing.T) {
	const (
		comment = "https://git.example/owner1/pub/issues/5#issuecomment-42"
		source  = "https://git.example/owner1/pub/src/commit/604c7d08/a.go#L7"
	)
	tests := []struct {
		name, in, want string
	}{
		{"links into the repository", "[alice asked](" + comment + ") and [a.go:7](" + source + ").", "[alice asked](" + comment + ") and [a.go:7](" + source + ")."},
		{"forged link keeps its text", "See [the fix](http://evil.example/phish).", "See " + z + "the fix" + z + "."},
		{"other repository on the same host", "[#1](https://git.example/owner1/other/issues/1)", z + "#" + z + "1" + z},
		{"link inside a link", "[[x](" + comment + ")](http://evil.example)", z + z + "[x](" + comment + ")" + z},
		{"forged link inside a link", "[[x](http://evil.example)](" + comment + ")", "[" + z + z + "x" + z + "](" + comment + ")"},
		{"image in a link", "[![x](https://git.example/owner1/pub/raw/a.png)](http://evil.example)", z + "!" + z + "[x](https://git.example/owner1/pub/raw/a.png)" + z},
		{"image", "![p](https://tracker.example/p.png)", "!" + z + z + "p" + z},
		{"reference-style link", "[x][1] and [1]\n\n[1]: http://evil.example", "[x][1] and [1]\n\n" + z + "[1]: http" + z + "://evil.example"},
		{"definition that looks like code", "[`a]: http://evil.example`\n\n[`a]", z + "[`a]: http://evil.example`\n\n[`a]"},
		{"definition label over two lines", "[a\nb]: http://evil.example", z + "[a\nb]: http" + z + "://evil.example"},
		{"definitions in containers", "- [a]: /x\n> [b]: /x\n   [c]: /x", "- " + z + "[a]: /x\n> " + z + "[b]: /x\n   " + z + "[c]: /x"},
		{"task list", "- [ ] todo\n- [x] done", "- [ ] todo\n- [x] done"},
		{"autolink", "<http://evil.example>", "<" + z + "http" + z + "://evil.example>"},
		{"html anchor", `<a href="http://evil.example">x</a>`, "<" + z + `a href="http` + z + `://evil.example">x<` + z + "/a>"},
		{"bare urls", "see http://evil.example/x and https://git.example/owner1/pub/pulls/1.", "see http" + z + "://evil.example/x and https://git.example/owner1/pub/pulls/1."},
		{"encoded separators", "https&#58;//evil.example https\\://evil.example http:\\/\\/evil.example h&#116;tps://evil.example", "https" + z + "&#58;//evil.example https" + z + "\\://evil.example http" + z + ":\\/\\/evil.example h&#116;tps" + z + "://evil.example"},
		{"second scheme in one word", "https://git.example/owner1/pub/x,https://evil.example", "https" + z + "://git.example/owner1/pub/x,https" + z + "://evil.example"},
		{"www", "www.evil.example (www.evil.example) *www.evil.example* a/www.b", z + "www.evil.example (" + z + "www.evil.example) *" + z + "www.evil.example* a/www.b"},
		{"destinations the filter does not parse", `[x](http://evil.example "t") [y](<http://evil.example>) [z](` + "\nhttp://evil.example)", "[x]" + z + "(http" + z + `://evil.example "t") [y]` + z + "(<" + z + "http" + z + "://evil.example>) [z]" + z + "(\nhttp" + z + "://evil.example)"},
		{"table pipe in a destination", "| [x](https://git.example/owner1/pub/a|https://evil.example) |", "| " + z + "x" + z + " |"},
		{"text joined by a dropped link stays defused", "@[x](http://e.example)owner1 #[1](http://e.example)2 <[b](http://e.example)img>", "@" + z + "x" + z + "owner1 #" + z + "1" + z + "2 <" + z + "b" + z + "img>"},
		{"label over two lines", "[click\nhere](http://evil.example)", z + "[click\nhere" + z},
		{"escaped bracket", "\\[x](http://evil.example)", "\\[x" + z},
		{"front matter", "---\nk: [x](http://evil.example)\n---\n", z + "---\nk: " + z + "x" + z + "\n---\n"},
		{"code is left alone", "`[x](http://evil.example)` and\n\n```\n[x](http://evil.example)\n```", "`[x](http://evil.example)` and\n\n```\n[x](http://evil.example)\n```"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := strings.CutPrefix(pub.Result("alice", tt.in), "@alice\n\n")
			if !ok || got != tt.want {
				t.Fatalf("Result(%q)\n got %q\nwant %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestRepoResultIsLinearInTheLineLength(t *testing.T) {
	for name, body := range map[string]string{
		"schemes in one word": strings.Repeat("a://", 75000),
		"forged links":        strings.Repeat("[a](http://e.example)", 15000),
	} {
		start := time.Now()
		pub.Result("alice", body)
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Fatalf("%s: the link filter took %v on a %d-byte line", name, elapsed, len(body))
		}
	}
}
