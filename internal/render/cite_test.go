package render

import "testing"

func TestCited(t *testing.T) {
	const (
		issue   = "http://localhost:3300/owner1/pub/pulls/1"
		comment = "http://localhost:3300/owner1/pub/pulls/1#issuecomment-32"
		review  = "http://localhost:3300/owner1/pub/pulls/1#issuecomment-7"
	)
	tests := []struct {
		name     string
		passages []Passage
		want     string
	}{
		{"no citations", []Passage{{Text: "Nothing to cite."}}, "Nothing to cite."},
		{
			"link after cited text, before trailing whitespace",
			[]Passage{{Text: "- "}, {Text: "maint wants trimming", Sources: []string{issue}}, {Text: "\n- "}, {Text: "owner1 approved\n", Sources: []string{review}}},
			"- maint wants trimming [1](" + issue + ")\n- owner1 approved [2](" + review + ")",
		},
		{
			"numbers stable per source across passages",
			[]Passage{{Text: "A.", Sources: []string{comment}}, {Text: " B.", Sources: []string{issue}}, {Text: " C.", Sources: []string{comment}}},
			"A. [1](" + comment + ") B. [2](" + issue + ") C. [1](" + comment + ")",
		},
		{
			"duplicates within a passage collapse",
			[]Passage{{Text: "Both said so.", Sources: []string{comment, issue, comment}}},
			"Both said so. [1](" + comment + ") [2](" + issue + ")",
		},
		{
			"non-http sources are dropped",
			[]Passage{{Text: "x", Sources: []string{"javascript:alert(1)", "forgejo://owner/repo/7", "", "http://"}}},
			"x",
		},
		{
			"parentheses are escaped",
			[]Passage{{Text: "x", Sources: []string{"https://host/a_(b)"}}},
			"x [1](https://host/a_%28b%29)",
		},
		{"surrounding whitespace trimmed", []Passage{{Text: "\n\nSummary\n\n"}}, "Summary"},
		{"empty", nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Cited(tt.passages); got != tt.want {
				t.Fatalf("Cited = %q, want %q", got, tt.want)
			}
		})
	}
}
