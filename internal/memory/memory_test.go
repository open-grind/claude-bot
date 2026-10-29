package memory

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func mapFS(files map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for name, content := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(content), Mode: 0o600}
	}
	return fsys
}

func tree() fstest.MapFS {
	return mapFS(map[string]string{
		"style.md":                      "Prefer early returns.\n",
		"README.md":                     "Global notes.\n",
		"todo.txt":                      "Global text.\n",
		"image.png":                     "not a memory file\n",
		"notes.MD":                      "upper-case extension\n",
		"config.json":                   "{}\n",
		".hidden.md":                    "hidden\n",
		".git/config.md":                "hidden dir\n",
		"owner1/team.md":                "Owner-wide rules.\n",
		"owner1/team.png":               "not a memory file\n",
		"owner1/.cache/x.md":            "hidden dir\n",
		"owner1/pub/review.md":          "Check the greet package.\n",
		"owner1/pub/a.md":               "Sorts before a/.\n",
		"owner1/pub/a/b.md":             "Sorts after a.md.\n",
		"owner1/pub/notes/deep/x.txt":   "Nested repo notes.\n",
		"owner1/pub/notes/diagram.svg":  "not a memory file\n",
		"owner1/pub/.draft.md":          "hidden in repo\n",
		"owner1/pub/.drafts/x.md":       "hidden dir in repo\n",
		"owner1/other/x.md":             "Another repository.\n",
		"owner1/archived/pub/review.md": "Not a repository directory of owner1/pub.\n",
		"owner2/pub/review.md":          "Another owner.\n",
		"pub/review.md":                 "A repository name at the owner level.\n",
	})
}

func names(set Set) []string {
	out := make([]string, len(set.Files))
	for i, f := range set.Files {
		out[i] = f.Name
	}
	return out
}

func load(t *testing.T, fsys fs.FS, owner, repo string) Set {
	t.Helper()
	set, err := Load(context.Background(), fsys, owner, repo)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func TestLoadSelectsTheRepositoryScope(t *testing.T) {
	global := []string{"memory/global/README.md", "memory/global/style.md", "memory/global/todo.txt"}
	pub := slices.Concat(global, []string{
		"memory/owner/team.md",
		"memory/repo/a.md",
		"memory/repo/a/b.md",
		"memory/repo/notes/deep/x.txt",
		"memory/repo/review.md",
	})
	tests := []struct {
		name  string
		owner string
		repo  string
		want  []string
	}{
		{"global, then owner, then repository files, each sorted", "owner1", "pub", pub},
		{"owner and repository match case-insensitively", "OWNER1", "Pub", pub},
		{"another repository of the owner", "owner1", "other", slices.Concat(global, []string{"memory/owner/team.md", "memory/repo/x.md"})},
		{"a repository without a directory gets the owner files", "owner1", "missing", slices.Concat(global, []string{"memory/owner/team.md"})},
		{"an owner without a directory gets the global files", "someone", "pub", global},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			set := load(t, tree(), tt.owner, tt.repo)
			if got := names(set); !slices.Equal(got, tt.want) {
				t.Fatalf("files = %q, want %q", got, tt.want)
			}
			if set.Skipped.Count() != 0 {
				t.Fatalf("skipped = %+v, want none", set.Skipped)
			}
		})
	}
}

func TestLoadReadsTheContent(t *testing.T) {
	set := load(t, tree(), "owner1", "pub")
	got := make(map[string]string, len(set.Files))
	for _, f := range set.Files {
		got[f.Name] = string(f.Content)
	}
	for name, want := range map[string]string{
		"memory/global/style.md":       "Prefer early returns.\n",
		"memory/owner/team.md":         "Owner-wide rules.\n",
		"memory/repo/notes/deep/x.txt": "Nested repo notes.\n",
	} {
		switch content, ok := got[name]; {
		case !ok:
			t.Errorf("%s was not loaded", name)
		case content != want:
			t.Errorf("%s = %q, want %q", name, content, want)
		}
	}
}

func TestLoadPrefersTheExactCaseDirectory(t *testing.T) {
	fsys := mapFS(map[string]string{
		"Owner1/team.md":     "upper owner\n",
		"Owner1/pub/x.md":    "upper owner's repo\n",
		"owner1/team.md":     "lower owner\n",
		"owner1/PUB/x.md":    "upper repo\n",
		"owner1/Pub/x.md":    "mixed repo\n",
		"owner1/pub.md/x.md": "a directory, not the repository\n",
	})
	tests := []struct {
		owner string
		repo  string
		want  []string
	}{
		{"owner1", "pub", []string{"memory/owner/team.md=lower owner", "memory/repo/x.md=upper repo"}},
		{"owner1", "Pub", []string{"memory/owner/team.md=lower owner", "memory/repo/x.md=mixed repo"}},
		{"Owner1", "Pub", []string{"memory/owner/team.md=upper owner", "memory/repo/x.md=upper owner's repo"}},
		{"OWNER1", "pub", []string{"memory/owner/team.md=upper owner", "memory/repo/x.md=upper owner's repo"}},
	}
	for _, tt := range tests {
		var got []string
		for _, f := range load(t, fsys, tt.owner, tt.repo).Files {
			got = append(got, f.Name+"="+strings.TrimSpace(string(f.Content)))
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s/%s: files = %q, want %q: the exact case, else the first match in byte order", tt.owner, tt.repo, got, tt.want)
		}
	}
}

func TestLoadLimits(t *testing.T) {
	big := strings.Repeat("x", maxFileSize)
	tests := []struct {
		name    string
		files   map[string]string
		kept    []string
		skipped Skipped
		note    string
	}{
		{
			"a file over 1 MiB",
			map[string]string{"owner1/pub/max.md": big, "owner1/pub/over.md": big + "x", "style.md": "small\n"},
			[]string{"memory/global/style.md", "memory/repo/max.md"},
			Skipped{Oversized: 1},
			"left out 1 memory file (1 over 1 MiB)",
		},
		{
			"the 8 MiB total keeps the repository files first",
			func() map[string]string {
				files := map[string]string{"style.md": big, "owner1/team.md": "small\n"}
				for i := range 8 {
					files[fmt.Sprintf("owner1/pub/%d.md", i)] = big
				}
				return files
			}(),
			[]string{"memory/repo/0.md", "memory/repo/1.md", "memory/repo/2.md", "memory/repo/3.md", "memory/repo/4.md", "memory/repo/5.md", "memory/repo/6.md", "memory/repo/7.md"},
			Skipped{OverTotal: 2},
			"left out 2 memory files (2 past the 8 MiB total)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			set := load(t, mapFS(tt.files), "owner1", "pub")
			if got := names(set); !slices.Equal(got, tt.kept) {
				t.Fatalf("files = %q, want %q", got, tt.kept)
			}
			if !reflect.DeepEqual(set.Skipped, tt.skipped) {
				t.Fatalf("skipped = %+v, want %+v", set.Skipped, tt.skipped)
			}
			if got := set.Skipped.Note(); got != tt.note {
				t.Fatalf("note = %q, want %q", got, tt.note)
			}
		})
	}
}

func TestLoadCountLimitKeepsTheRepositoryFilesFirst(t *testing.T) {
	files := map[string]string{"style.md": "global\n", "owner1/team.md": "owner\n"}
	for i := range maxFiles {
		files[fmt.Sprintf("owner1/pub/%04d.md", i)] = "repo\n"
	}
	set := load(t, mapFS(files), "owner1", "pub")
	if len(set.Files) != maxFiles || set.Files[0].Name != "memory/repo/0000.md" || set.Files[maxFiles-1].Name != "memory/repo/0999.md" {
		t.Fatalf("kept %d files, first %q", len(set.Files), set.Files[0].Name)
	}
	if set.Skipped.OverCount != 2 || set.Skipped.Count() != 2 {
		t.Fatalf("skipped = %+v, want the owner and global files past the count", set.Skipped)
	}
	if got, want := set.Skipped.Note(), "left out 2 memory files (2 past the 1000-file limit)"; got != want {
		t.Fatalf("note = %q, want %q", got, want)
	}
}

func TestSkippedNoteListsEveryReason(t *testing.T) {
	tests := []struct {
		skipped Skipped
		note    string
		count   int
	}{
		{
			Skipped{Oversized: 2, OverTotal: 1, OverCount: 3},
			"left out 6 memory files (2 over 1 MiB, 1 past the 8 MiB total, 3 past the 1000-file limit)", 6,
		},
		{
			Skipped{OverCount: 1, Unwalked: true},
			"left out at least 1 memory file (at least 1 past the 1000-file limit)", 1,
		},
		{
			Skipped{Oversized: 1, OverCount: 2, Unwalked: true},
			"left out at least 3 memory files (1 over 1 MiB, at least 2 past the 1000-file limit)", 3,
		},
	}
	for _, tt := range tests {
		if got := tt.skipped.Note(); got != tt.note || tt.skipped.Count() != tt.count {
			t.Errorf("note = %q, count %d, want %q, %d", got, tt.skipped.Count(), tt.note, tt.count)
		}
	}
}

func TestLoadStopsWalkingAtTheFileLimit(t *testing.T) {
	files := map[string]string{"style.md": "global\n"}
	for i := range maxFiles + 5 {
		files[fmt.Sprintf("owner1/pub/%04d.md", i)] = "repo\n"
	}
	set := load(t, mapFS(files), "owner1", "pub")
	if len(set.Files) != maxFiles || set.Files[maxFiles-1].Name != "memory/repo/0999.md" {
		t.Fatalf("kept %d files, last %q", len(set.Files), set.Files[len(set.Files)-1].Name)
	}
	if want := (Skipped{OverCount: 2, Unwalked: true}); !reflect.DeepEqual(set.Skipped, want) {
		t.Fatalf("skipped = %+v, want the walk stopped at the first file past the limit and the global file over the count", set.Skipped)
	}
	if got, want := set.Skipped.Note(), "left out at least 2 memory files (at least 2 past the 1000-file limit)"; got != want {
		t.Fatalf("note = %q, want %q", got, want)
	}
}

func TestLoadStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if set, err := Load(ctx, mapFS(map[string]string{"style.md": "x\n", "owner1/pub/x.md": "y\n"}), "owner1", "pub"); !errors.Is(err, context.Canceled) || len(set.Files) != 0 {
		t.Fatalf("set = %+v, err = %v", set, err)
	}
}
