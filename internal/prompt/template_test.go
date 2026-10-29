package prompt

import (
	"io/fs"
	"strings"
	"testing"
)

func must(t *testing.T) func(string, error) string {
	t.Helper()
	return func(rendered string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return rendered
	}
}

func TestEveryTemplateExecutes(t *testing.T) {
	files, err := fs.Glob(sources, "*.md")
	if err != nil {
		t.Fatal(err)
	}
	templates := prompts.Templates()
	if len(templates) != len(files) {
		t.Fatalf("parsed %d templates, want one per embedded file %q", len(templates), files)
	}
	for _, tmpl := range templates {
		for _, data := range []templateData{{}, {Memory: true}, {Base: true}, {BaseUnmoved: true}, {Memory: true, Base: true}, {Memory: true, BaseUnmoved: true}} {
			for _, lenses := range []bool{false, true} {
				data.Lenses = lenses
				var b strings.Builder
				if err := prompts.ExecuteTemplate(&b, tmpl.Name(), data); err != nil {
					t.Errorf("%s with %+v: %v", tmpl.Name(), data, err)
				}
				if strings.Contains(b.String(), "{{") || strings.Contains(b.String(), "<no value>") {
					t.Errorf("%s with %+v left template text behind", tmpl.Name(), data)
				}
			}
		}
	}
}

func TestSystemReportsTemplateErrors(t *testing.T) {
	if _, err := system(templateData{}, "base.md", "missing.md"); err == nil || !strings.Contains(err.Error(), "render system prompt missing.md: ") {
		t.Fatalf("err = %v, want the missing template named", err)
	}
}
