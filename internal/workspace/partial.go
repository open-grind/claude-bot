package workspace

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"

	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
	"git.opengrind.org/open-grind/claude-bot/internal/render"
)

const (
	treeListing = namePrefix + "tree.txt"
	maxLinkSize = 4096
)

var conventionFiles = []string{
	"CLAUDE.md", "REVIEW.md", "CONTRIBUTING*", ".claude/rules/*.md",
	".editorconfig", ".golangci*", ".eslintrc*", "eslint.config.*", ".prettierrc*", "rustfmt.toml", "clippy.toml", "biome.json",
	"go.mod", "package.json", "Cargo.toml", "tsconfig.json", "svelte.config.*",
}

type member struct {
	path string
	blob forgejo.TreeEntry
}

type selection struct {
	files     []member
	rootOnly  bool
	oversized int
	overTotal int
}

func (p *Preparer) partial(ctx context.Context, job string, t Target) (pending, error) {
	tree, err := p.forge.GitTree(ctx, t.Owner, t.Repo, t.SHA)
	if err != nil {
		return pending{}, fmt.Errorf("list tree: %w", err)
	}
	changed, err := p.changedFiles(ctx, t)
	if err != nil {
		return pending{}, err
	}
	links, err := p.conventionLinks(ctx, t, tree)
	if err != nil {
		return pending{}, err
	}
	s := choose(tree, links, changed, p.fileLimit, p.totalLimit)
	return pending{kind: Partial, size: -1, note: p.note(s), source: Source{
		Name:        fileName(job, "partial.tar.gz"),
		ContentType: "application/gzip",
		Open: streamed(func(ctx context.Context, w io.Writer) error {
			return p.writePartial(ctx, w, t, s.files, tree)
		}),
	}}, nil
}

func (p *Preparer) changedFiles(ctx context.Context, t Target) ([]string, error) {
	if t.Pull == 0 {
		return nil, nil
	}
	files := t.Changed
	if files == nil {
		var err error
		if files, err = p.forge.PullRequestFiles(ctx, t.Owner, t.Repo, t.Pull, MaxChangedFiles); err != nil {
			return nil, fmt.Errorf("list changed files: %w", err)
		}
	}
	paths := make([]string, 0, len(files))
	for _, f := range files {
		paths = append(paths, f.Filename)
		if f.PreviousFilename != "" {
			paths = append(paths, f.PreviousFilename)
		}
	}
	return paths, nil
}

func (p *Preparer) conventionLinks(ctx context.Context, t Target, tree []forgejo.TreeEntry) (map[string]forgejo.TreeEntry, error) {
	byPath := make(map[string]forgejo.TreeEntry, len(tree))
	for _, e := range tree {
		byPath[e.Path] = e
	}
	links := map[string]forgejo.TreeEntry{}
	for _, e := range tree {
		if !symlink(e) || !isConvention(e.Path) || e.Size > maxLinkSize {
			continue
		}
		var link strings.Builder
		if err := p.fetch(ctx, &link, t, e); err != nil {
			return nil, err
		}
		target := link.String()
		if resolved, ok := byPath[path.Join(path.Dir(e.Path), target)]; ok && !path.IsAbs(target) {
			links[e.Path] = resolved
		}
	}
	return links, nil
}

func choose(tree []forgejo.TreeEntry, links map[string]forgejo.TreeEntry, changed []string, fileLimit, totalLimit int64) selection {
	dirs := map[string]bool{}
	isChanged := map[string]bool{}
	for _, p := range changed {
		dirs[path.Dir(p)] = true
		isChanged[p] = true
	}
	s := selection{rootOnly: len(changed) == 0}
	if s.rootOnly {
		dirs["."] = true
	}
	var conventions, changedFiles, siblings []member
	for _, e := range tree {
		m := member{path: e.Path, blob: e}
		if target, ok := links[e.Path]; ok {
			m.blob = target
		}
		switch {
		case !regularFile(m.blob) || m.path == treeListing:
		case isConvention(m.path):
			conventions = append(conventions, m)
		case !dirs[path.Dir(m.path)]:
		case isChanged[m.path]:
			changedFiles = append(changedFiles, m)
		default:
			siblings = append(siblings, m)
		}
	}
	candidates := slices.Concat(conventions, changedFiles, siblings)
	var total int64
	for i, m := range candidates {
		if m.blob.Size > fileLimit {
			s.oversized++
			continue
		}
		if total+m.blob.Size > totalLimit {
			s.overTotal = len(candidates) - i
			break
		}
		total += m.blob.Size
		s.files = append(s.files, m)
	}
	return s
}

func isConvention(p string) bool {
	return slices.ContainsFunc(conventionFiles, func(pattern string) bool {
		matched, _ := path.Match(pattern, p)
		return matched
	})
}

func regularFile(e forgejo.TreeEntry) bool {
	return e.Type == "blob" && (e.Mode == "100644" || e.Mode == "100755")
}

func symlink(e forgejo.TreeEntry) bool {
	return e.Type == "blob" && e.Mode == "120000"
}

func (p *Preparer) note(s selection) string {
	scope := "convention files, changed files and their siblings"
	if s.rootOnly {
		scope = "convention files and root-level files"
	}
	note := fmt.Sprintf("archive exceeded the %s upload limit; only %s were uploaded", render.Bytes(p.limit), scope)
	var left []string
	if s.oversized > 0 {
		left = append(left, fmt.Sprintf("%s over %s", render.Plural(s.oversized, "file"), render.Bytes(p.fileLimit)))
	}
	if s.overTotal > 0 {
		left = append(left, fmt.Sprintf("%s past the %s total", render.Plural(s.overTotal, "file"), render.Bytes(p.totalLimit)))
	}
	if len(left) > 0 {
		note += " (left out: " + strings.Join(left, ", ") + ")"
	}
	return note
}

func (p *Preparer) writePartial(ctx context.Context, w io.Writer, t Target, files []member, tree []forgejo.TreeEntry) error {
	return writeTarGz(w, func(tw *tar.Writer) error {
		for _, m := range files {
			if err := tw.WriteHeader(fileHeader(t.Repo+"/"+m.path, m.blob.Mode, m.blob.Size)); err != nil {
				return err
			}
			if err := p.fetch(ctx, tw, t, m.blob); err != nil {
				return err
			}
		}
		return writeEntry(tw, t.Repo+"/"+treeListing, listing(tree))
	})
}

func (p *Preparer) fetch(ctx context.Context, w io.Writer, t Target, blob forgejo.TreeEntry) error {
	body, size, err := p.forge.Raw(ctx, t.Owner, t.Repo, blob.Path, t.SHA)
	if err != nil {
		return fmt.Errorf("fetch %s: %w", blob.Path, err)
	}
	defer body.Close()
	if size >= 0 && size != blob.Size {
		return permanent(fmt.Errorf("fetch %s: %w: %d bytes, tree lists %d", blob.Path, errSizeMismatch, size, blob.Size))
	}
	if err := copyExact(w, body, blob.Size); err != nil {
		return fmt.Errorf("fetch %s: %w", blob.Path, err)
	}
	return nil
}

func listing(tree []forgejo.TreeEntry) []byte {
	var b bytes.Buffer
	for _, e := range tree {
		b.WriteString(e.Path)
		if e.Type == "tree" {
			b.WriteByte('/')
		}
		b.WriteByte('\n')
	}
	return b.Bytes()
}
