package memory

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"git.opengrind.org/open-grind/claude-bot/internal/render"
)

const (
	maxFileSize  = 1 << 20
	maxTotalSize = 8 << 20
	maxFiles     = 1000
)

var (
	extensions   = []string{".md", ".txt"}
	errOversized = errors.New("file too large")
	errOverTotal = errors.New("file past the total size limit")
)

type File struct {
	Name    string
	Content []byte
}

type Set struct {
	Files   []File
	Skipped Skipped
}

type Skipped struct {
	Oversized int
	OverTotal int
	OverCount int
	Unwalked  bool
}

func (s Skipped) Count() int {
	return s.Oversized + s.OverTotal + s.OverCount
}

func (s Skipped) Note() string {
	return "left out " + atLeast(s.Unwalked) + render.Plural(s.Count(), "memory file") + " (" + strings.Join(s.reasons(), ", ") + ")"
}

func (s Skipped) reasons() []string {
	var reasons []string
	for _, r := range []struct {
		count      int
		reason     string
		lowerBound bool
	}{
		{s.Oversized, fmt.Sprintf("over %d MiB", maxFileSize>>20), false},
		{s.OverTotal, fmt.Sprintf("past the %d MiB total", maxTotalSize>>20), false},
		{s.OverCount, fmt.Sprintf("past the %d-file limit", maxFiles), s.Unwalked},
	} {
		if r.count > 0 {
			reasons = append(reasons, atLeast(r.lowerBound)+fmt.Sprintf("%d %s", r.count, r.reason))
		}
	}
	return reasons
}

func atLeast(lowerBound bool) string {
	if lowerBound {
		return "at least "
	}
	return ""
}

type scope int

const (
	globalScope scope = iota
	ownerScope
	repoScope
)

func (s scope) String() string {
	return [...]string{"global", "owner", "repo"}[s]
}

type entry struct {
	scope   scope
	name    string
	path    string
	content []byte
}

func layout(a, b entry) int {
	return cmp.Or(cmp.Compare(a.scope, b.scope), strings.Compare(a.name, b.name))
}

func precedence(a, b entry) int {
	return cmp.Or(cmp.Compare(b.scope, a.scope), strings.Compare(a.name, b.name))
}

type loader struct {
	fsys    fs.FS
	kept    []entry
	total   int
	skipped Skipped
}

func Load(ctx context.Context, fsys fs.FS, owner, repo string) (Set, error) {
	l := &loader{fsys: fsys}
	found, err := l.find(ctx, owner, repo)
	if err != nil {
		return Set{}, err
	}
	slices.SortFunc(found, precedence)
	for _, e := range found {
		if err := ctx.Err(); err != nil {
			return Set{}, err
		}
		if err := l.admit(e); err != nil {
			return Set{}, err
		}
	}
	return l.set(), nil
}

func (l *loader) find(ctx context.Context, owner, repo string) ([]entry, error) {
	top, err := fs.ReadDir(l.fsys, ".")
	if err != nil {
		return nil, err
	}
	found := filesIn(globalScope, ".", top)
	ownerDir := match(top, ".", owner)
	if ownerDir == "" {
		return found, nil
	}
	entries, err := fs.ReadDir(l.fsys, ownerDir)
	if err != nil {
		return nil, err
	}
	found = append(found, filesIn(ownerScope, ownerDir, entries)...)
	repoDir := match(entries, ownerDir, repo)
	if repoDir == "" {
		return found, nil
	}
	nested, err := l.walk(ctx, repoDir)
	return append(found, nested...), err
}

func (l *loader) walk(ctx context.Context, dir string) ([]entry, error) {
	var found []entry
	err := fs.WalkDir(l.fsys, dir, func(name string, d fs.DirEntry, err error) error {
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil:
			return err
		case d.IsDir() && name != dir && hidden(d.Name()):
			return fs.SkipDir
		case d.IsDir() || !memoryFile(d.Name()):
		case len(found) == maxFiles:
			l.skipped.OverCount++
			l.skipped.Unwalked = true
			return fs.SkipAll
		default:
			found = append(found, entry{scope: repoScope, name: strings.TrimPrefix(name, dir+"/"), path: name})
		}
		return nil
	})
	return found, err
}

func filesIn(s scope, dir string, entries []fs.DirEntry) []entry {
	var found []entry
	for _, e := range entries {
		if !e.IsDir() && memoryFile(e.Name()) {
			found = append(found, entry{scope: s, name: e.Name(), path: path.Join(dir, e.Name())})
		}
	}
	return found
}

func match(entries []fs.DirEntry, parent, name string) string {
	found := ""
	for _, e := range entries {
		switch {
		case !e.IsDir() || hidden(e.Name()) || !strings.EqualFold(e.Name(), name):
		case e.Name() == name:
			return path.Join(parent, name)
		case found == "":
			found = path.Join(parent, e.Name())
		}
	}
	return found
}

func memoryFile(name string) bool {
	return !hidden(name) && slices.Contains(extensions, path.Ext(name))
}

func hidden(name string) bool {
	return strings.HasPrefix(name, ".")
}

func (l *loader) admit(e entry) error {
	if len(l.kept) == maxFiles {
		l.skipped.OverCount++
		return nil
	}
	content, err := l.read(e.path, maxTotalSize-l.total)
	switch {
	case errors.Is(err, errOversized):
		l.skipped.Oversized++
	case errors.Is(err, errOverTotal):
		l.skipped.OverTotal++
	case err != nil:
		return err
	default:
		l.total += len(content)
		e.content = content
		l.kept = append(l.kept, e)
	}
	return nil
}

func (l *loader) read(name string, remaining int) ([]byte, error) {
	info, err := fs.Stat(l.fsys, name)
	if err != nil {
		return nil, err
	}
	switch size := info.Size(); {
	case size > maxFileSize:
		return nil, errOversized
	case size > int64(remaining):
		return nil, errOverTotal
	}
	return fs.ReadFile(l.fsys, name)
}

func (l *loader) set() Set {
	slices.SortFunc(l.kept, layout)
	var files []File
	for _, e := range l.kept {
		files = append(files, File{Name: "memory/" + e.scope.String() + "/" + e.name, Content: e.content})
	}
	return Set{Files: files, Skipped: l.skipped}
}
