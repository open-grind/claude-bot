package review

import (
	"reflect"
	"testing"
)

const object = `{"requests":["Make the commit message one line, no body."],"findings":[{"severity":"High","file":"internal/greet/greet.go","line":7,"end_line":9,"comment":"An empty name now returns \"\"; default to ` + "`world`" + `."}],"unverified":["go test: no toolchain"]}`

func TestParse(t *testing.T) {
	want := Report{
		Requests: []string{"Make the commit message one line, no body."},
		Findings: []Finding{{
			Severity: High, File: "internal/greet/greet.go", Line: 7, EndLine: 9,
			Comment: "An empty name now returns \"\"; default to `world`.",
		}},
		Unverified: []string{"go test: no toolchain"},
	}
	tests := []struct {
		name string
		text string
	}{
		{"bare", object},
		{"fenced", "```json\n" + object + "\n```"},
		{"prose around", "Review done.\n\n" + object + "\n\nThat is all."},
		{"braces in prose first", "Checked `map[string]{}` and {this}.\n" + object},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Parse(tt.text)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("report = %+v, want %+v", got, want)
			}
		})
	}
}

func TestParseNormalizes(t *testing.T) {
	got, err := Parse(`{"requests":[" ","Rebase onto main."],"findings":[{"severity":"CRITICAL","comment":"a"},{"severity":"major","comment":" b "},{"comment":"  "},{}],"unverified":[""]}`)
	if err != nil {
		t.Fatal(err)
	}
	want := Report{
		Requests: []string{"Rebase onto main."},
		Findings: []Finding{{Severity: Critical, Comment: "a"}, {Severity: Low, Comment: "b"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("report = %+v, want %+v", got, want)
	}
}

func TestParseNeedsOnlyRequestsOrFindings(t *testing.T) {
	for text, want := range map[string]Report{
		`{"requests":["Rebase onto main."]}`: {Requests: []string{"Rebase onto main."}, Findings: []Finding{}},
		`{"findings":[]}`:                    {Findings: []Finding{}},
		`{"summary":"Thank you, most of it is fixed. Remaining:","requests":[],"findings":[],"unverified":[]}`: {Findings: []Finding{}},
	} {
		if got, err := Parse(text); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("Parse(%q) = %+v, %v, want %+v", text, got, err, want)
		}
	}
}

func TestParseRejects(t *testing.T) {
	for _, text := range []string{
		"",
		"The PR looks fine.",
		`{"requests": ["cut off`,
		`{"verdict":"ready"}`,
		`{"summary":"Ready to merge."}`,
		`{"unverified":["go test: no toolchain"]}`,
		`{"severity":"high","comment":"a finding alone is not a report"}`,
		`{"findings":[{"line":"seven"}]}`,
	} {
		if r, err := Parse(text); err == nil {
			t.Errorf("Parse(%q) = %+v, want an error", text, r)
		}
	}
}

func TestParseShard(t *testing.T) {
	got, err := ParseShard("Shard done.\n```json\n" + `{"findings":[{"severity":"HIGH","file":"internal/api/a.go","line":3,"comment":"Writes to a nil map; initialize ` + "`m`" + `."}],"unverified":[]}` + "\n```")
	if err != nil {
		t.Fatal(err)
	}
	want := Report{Findings: []Finding{{Severity: High, File: "internal/api/a.go", Line: 3, Comment: "Writes to a nil map; initialize `m`."}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("report = %+v, want %+v", got, want)
	}
	clean, err := ParseShard(`Checked {map[string]{}} first. {"findings":[]}`)
	if err != nil || clean.Findings == nil || len(clean.Findings) != 0 {
		t.Fatalf("clean shard = %+v, err = %v", clean, err)
	}
	if _, err := ParseShard(`{"requests":["Rebase onto main."]}`); err == nil {
		t.Fatal("a report without a findings list was accepted as a shard report")
	}
	if _, err := ParseShard("I ran out of time."); err == nil {
		t.Fatal("prose was accepted as a shard report")
	}
}

func TestPath(t *testing.T) {
	for file, want := range map[string]string{
		"internal/api/a.go":    "internal/api/a.go",
		" ./internal/api/a.go": "internal/api/a.go",
		"/internal/../a.go":    "a.go",
		"":                     "",
		"../../etc/passwd":     "etc/passwd",
	} {
		if got := (Finding{File: file}).Path(); got != want {
			t.Errorf("Path(%q) = %q, want %q", file, got, want)
		}
	}
}

func TestOrderedPutsTheGravestFirst(t *testing.T) {
	findings := []Finding{
		{Severity: Low, Comment: "low 1"},
		{Severity: Critical, Comment: "critical"},
		{Severity: Medium, Comment: "medium"},
		{Severity: Low, Comment: "low 2"},
		{Severity: High, Comment: "high"},
	}
	got := Ordered(findings)
	var comments []string
	for _, f := range got {
		comments = append(comments, f.Comment)
	}
	if want := []string{"critical", "high", "medium", "low 1", "low 2"}; !reflect.DeepEqual(comments, want) {
		t.Fatalf("order = %q, want %q", comments, want)
	}
	if findings[0].Comment != "low 1" {
		t.Fatal("Ordered sorted its input in place")
	}
	if Count(findings, Low) != 2 || Count(findings, Critical) != 1 || Count(nil, High) != 0 {
		t.Fatal("Count miscounts")
	}
}

func TestMergeDeduplicatesShardReports(t *testing.T) {
	first := Report{
		Findings: []Finding{
			{Severity: Low, File: "internal/api/a.go", Line: 4, Comment: "Remove comment"},
			{Severity: Medium, File: "internal/api/a.go", Line: 9, Comment: "Writes to a nil map."},
		},
		Requests:   []string{"Rebase onto main."},
		Unverified: []string{"go test: no Go toolchain"},
	}
	second := Report{
		Findings: []Finding{
			{Severity: High, File: "./internal/api/a.go", Line: 9, Comment: "  writes to a NIL map. "},
			{Severity: Critical, File: "cmd/app/main.go", Line: 12, Comment: "Logs the token."},
			{Severity: Medium, File: "internal/api/a.go", Line: 30, Comment: "Writes to a nil map."},
		},
		Requests:   []string{"rebase onto  main.", "go test: no Go toolchain"},
		Unverified: []string{"go  test: no Go toolchain", "npm test: no node_modules"},
	}
	got := Merge([]Report{first, second})
	want := Report{
		Findings: []Finding{
			{Severity: Low, File: "internal/api/a.go", Line: 4, Comment: "Remove comment"},
			{Severity: High, File: "internal/api/a.go", Line: 9, Comment: "Writes to a nil map."},
			{Severity: Critical, File: "cmd/app/main.go", Line: 12, Comment: "Logs the token."},
			{Severity: Medium, File: "internal/api/a.go", Line: 30, Comment: "Writes to a nil map."},
		},
		Requests:   []string{"Rebase onto main.", "go test: no Go toolchain"},
		Unverified: []string{"go test: no Go toolchain", "npm test: no node_modules"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("merged = %+v\nwant %+v", got, want)
	}
	if first.Findings[1].Severity != Medium {
		t.Fatal("Merge mutated its input")
	}
	if empty := Merge(nil); empty.Findings != nil || empty.Unverified != nil || empty.Requests != nil {
		t.Fatalf("empty merge = %+v", empty)
	}
}
