package diff

import (
	"cmp"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
)

func readFixture(t *testing.T) Lines {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "m8rev-pulls-1.diff"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	lines, err := Read(f, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	return lines
}

func TestReadsForgejoDiff(t *testing.T) {
	lines := readFixture(t)
	want := map[string][]span{
		"app.go":              {{1, 8}, {12, 18}, {63, 70}},
		"config.json":         {{17, 22}},
		"docs/uni-é.txt":      {{1, 2}},
		"docs/with space.txt": {{1, 2}},
		"new.go":              {{1, 12}},
	}
	if !reflect.DeepEqual(lines.files, want) || lines.Truncated || lines.Files() != 5 {
		t.Fatalf("files = %v, truncated %v", lines.files, lines.Truncated)
	}
}

func TestAnchor(t *testing.T) {
	lines := readFixture(t)
	tests := []struct {
		name      string
		file      string
		line, end int
		extra     int
		ok        bool
	}{
		{"changed line", "app.go", 15, 15, 0, true},
		{"context line inside a hunk", "app.go", 13, 0, 0, true},
		{"range inside a hunk", "app.go", 66, 67, 1, true},
		{"range clipped at the hunk end", "app.go", 69, 80, 1, true},
		{"end before line", "app.go", 66, 3, 0, true},
		{"first line of a new file", "new.go", 1, 12, 11, true},
		{"line between hunks", "app.go", 40, 40, 0, false},
		{"line past the last hunk", "app.go", 71, 71, 0, false},
		{"whole file", "app.go", 0, 0, 0, false},
		{"deleted file", "old.txt", 3, 3, 0, false},
		{"file outside the diff", "README.md", 1, 1, 0, false},
		{"path with a space", "docs/with space.txt", 2, 2, 0, true},
		{"non-ASCII path", "docs/uni-é.txt", 1, 2, 1, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			extra, ok := lines.Anchor(tt.file, tt.line, tt.end)
			if extra != tt.extra || ok != tt.ok {
				t.Fatalf("Anchor(%q, %d, %d) = %d, %v", tt.file, tt.line, tt.end, extra, ok)
			}
		})
	}
}

func TestAnchorKeepsRangesWithinFiftyLines(t *testing.T) {
	lines, err := Read(strings.NewReader("diff --git a/big.go b/big.go\n--- /dev/null\n+++ b/big.go\n@@ -0,0 +1,100 @@\n"+strings.Repeat("+x\n", 100)), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		line, end int
		extra     int
	}{
		{10, 59, 49},
		{10, 60, 49},
		{10, 90, 49},
		{1, 100, 49},
		{70, 200, 30},
	}
	for _, tt := range tests {
		if extra, ok := lines.Anchor("big.go", tt.line, tt.end); extra != tt.extra || !ok {
			t.Errorf("Anchor(%d, %d) = %d, %v, want %d extra lines: Forgejo rejects a range over 50 lines", tt.line, tt.end, extra, ok, tt.extra)
		}
	}
}

func TestRead(t *testing.T) {
	const (
		first  = "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-a\n+b\n"
		second = "diff --git a/b.go b/b.go\n--- a/b.go\n+++ b/b.go\n@@ -1 +1 @@\n-a\n+b\n"
	)
	tests := []struct {
		name      string
		input     string
		limit     int64
		spanLimit int
		want      map[string][]span
		truncated bool
	}{
		{
			name: "content that looks like headers",
			input: "diff --git a/notes.md b/notes.md\n--- a/notes.md\n+++ b/notes.md\n@@ -1,2 +1,3 @@\n" +
				"--- a/x\n" +
				"+++ b/evil.go\n" +
				"+@@ -1 +500,9 @@\n" +
				" diff --git a/y b/y\n" +
				"@@ -20,2 +20,3 @@\n" +
				" a\n" +
				"+b\n" +
				"\\ No newline at end of file\n" +
				" c\n",
			want: map[string][]span{"notes.md": {{1, 3}, {20, 22}}},
		},
		{
			name: "miscounted hunk ends at the next header",
			input: "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,9 +1,9 @@\n-a\n+b\n" +
				"diff --git a/b.go b/b.go\n--- a/b.go\n+++ b/b.go\n@@ -5,1 +5,2 @@\n x\n+y\n",
			want: map[string][]span{"a.go": {{1, 9}}, "b.go": {{5, 6}}},
		},
		{
			name: "renames, binaries, mode changes and deletions",
			input: "diff --git a/old.txt b/new.txt\nsimilarity index 50%\nrename from old.txt\nrename to new.txt\n--- a/old.txt\n+++ b/new.txt\n@@ -1 +1,2 @@\n x\n+y\n" +
				"diff --git a/logo.png b/logo.png\nnew file mode 100644\nindex 0000000..1111111\nBinary files /dev/null and b/logo.png differ\n" +
				"diff --git a/run.sh b/run.sh\nold mode 100644\nnew mode 100755\n" +
				"diff --git a/gone.go b/gone.go\ndeleted file mode 100644\n--- a/gone.go\n+++ /dev/null\n@@ -1,2 +0,0 @@\n-a\n-b\n",
			want: map[string][]span{"new.txt": {{1, 2}}},
		},
		{
			name: "long lines and a missing trailing newline",
			input: "diff --git a/min.js b/min.js\n--- a/min.js\n+++ b/min.js\n@@ -1 +1 @@\n-" + strings.Repeat("a", 3*readBuffer) + "\n+" + strings.Repeat("b", 3*readBuffer) +
				"\ndiff --git a/z.go b/z.go\n--- a/z.go\n+++ b/z.go\n@@ -4,1 +4,1 @@\n-old\n+new",
			want: map[string][]span{"min.js": {{1, 1}}, "z.go": {{4, 4}}},
		},
		{
			name:      "stops at the byte limit",
			input:     first + second,
			limit:     int64(len(first) + 5),
			want:      map[string][]span{"a.go": {{1, 1}}},
			truncated: true,
		},
		{
			name:  "reads up to the byte limit",
			input: first + second,
			limit: int64(len(first + second)),
			want:  map[string][]span{"a.go": {{1, 1}}, "b.go": {{1, 1}}},
		},
		{
			name:      "stops at the span limit",
			input:     "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-a\n+b\n@@ -9 +9 @@\n-a\n+b\n@@ -20 +20 @@\n-a\n+b\n",
			spanLimit: 2,
			want:      map[string][]span{"a.go": {{1, 1}, {9, 9}}},
			truncated: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lines, err := read(strings.NewReader(tt.input), cmp.Or(tt.limit, 1<<20), cmp.Or(tt.spanLimit, maxSpans))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(lines.files, tt.want) || lines.Truncated != tt.truncated || lines.Files() != len(tt.want) {
				t.Fatalf("files = %v, truncated %v, want %v, truncated %v", lines.files, lines.Truncated, tt.want, tt.truncated)
			}
		})
	}
}

func TestPaths(t *testing.T) {
	tests := []struct {
		header string
		want   string
	}{
		{"b/plain.go", "plain.go"},
		{"b/with space.txt\t", "with space.txt"},
		{`"b/tab\tname.txt"`, "tab\tname.txt"},
		{`"b/uni-\303\251.txt"`, "uni-é.txt"},
		{"/dev/null", ""},
		{"plain.go", ""},
		{`"b/broken`, ""},
	}
	for _, tt := range tests {
		if got := newPath(tt.header); got != tt.want {
			t.Errorf("newPath(%q) = %q, want %q", tt.header, got, tt.want)
		}
	}
}

func TestReadErrors(t *testing.T) {
	boom := errors.New("connection reset")
	if _, err := Read(iotest.ErrReader(boom), 1<<20); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
}

func TestZeroLinesAnchorNothing(t *testing.T) {
	var lines Lines
	if _, ok := lines.Anchor("app.go", 1, 1); ok || lines.Files() != 0 {
		t.Fatal("empty lines anchored a finding")
	}
}
