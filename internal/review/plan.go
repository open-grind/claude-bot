package review

import (
	"cmp"
	"maps"
	"path"
	"slices"
	"strconv"

	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
)

const rootLabel = "(root)"

type File struct {
	Path      string
	Previous  string
	Status    string
	Additions int64
	Deletions int64
	Shard     int
}

type Shard struct {
	Label string
	Files []File
}

type Plan struct {
	Files   []File
	Shards  []Shard
	Omitted int
	Lenses  []Lens
}

type group struct {
	files []File
	lines int64
}

func NewPlan(changed []forgejo.ChangedFile, shardLines, maxShards int) Plan {
	files := make([]File, len(changed))
	var total int64
	for i, c := range changed {
		files[i] = File{Path: c.Filename, Previous: c.PreviousFilename, Status: c.Status, Additions: c.Additions, Deletions: c.Deletions}
		total += files[i].weight()
	}
	if len(files) == 0 {
		return Plan{}
	}
	slices.SortFunc(files, byPath)
	n := shardCount(total, len(files), shardLines, maxShards)
	shards := balance(directories(files, total, n), n)
	planned := make([]File, 0, len(files))
	for i := range shards {
		for j := range shards[i].Files {
			shards[i].Files[j].Shard = i
			planned = append(planned, shards[i].Files[j])
		}
	}
	slices.SortFunc(planned, byPath)
	return Plan{Files: planned, Shards: shards}
}

func byPath(a, b File) int {
	return cmp.Compare(a.Path, b.Path)
}

func (f File) weight() int64 {
	if lockfile(path.Base(f.Path)) {
		return 1
	}
	return max(f.Additions+f.Deletions, 1)
}

func lockfile(name string) bool {
	switch name {
	case "go.sum", "package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "pnpm-lock.yaml", "bun.lock", "bun.lockb",
		"Cargo.lock", "composer.lock", "Gemfile.lock", "poetry.lock", "uv.lock":
		return true
	}
	return false
}

func shardCount(total int64, files, shardLines, maxShards int) int {
	perShard := int64(max(shardLines, 1))
	n := int((total + perShard - 1) / perShard)
	return min(max(n, 1), max(maxShards, 1), files)
}

func directories(files []File, total int64, n int) []group {
	byDir := map[string][]File{}
	for _, f := range files {
		dir := path.Dir(f.Path)
		byDir[dir] = append(byDir[dir], f)
	}
	var out []group
	for _, dir := range slices.Sorted(maps.Keys(byDir)) {
		out = append(out, chunks(byDir[dir], total, n)...)
	}
	return out
}

func chunks(files []File, total int64, n int) []group {
	var out []group
	var current group
	for _, f := range files {
		w := f.weight()
		if len(current.files) > 0 && (current.lines+w)*int64(n) > total {
			out = append(out, current)
			current = group{}
		}
		current.files = append(current.files, f)
		current.lines += w
	}
	return append(out, current)
}

func balance(groups []group, n int) []Shard {
	slices.SortStableFunc(groups, func(a, b group) int {
		return cmp.Or(cmp.Compare(b.lines, a.lines), cmp.Compare(a.files[0].Path, b.files[0].Path))
	})
	bins := make([]group, n)
	for _, g := range groups {
		lightest := 0
		for i := range bins {
			if bins[i].lines < bins[lightest].lines {
				lightest = i
			}
		}
		bins[lightest].files = append(bins[lightest].files, g.files...)
		bins[lightest].lines += g.lines
	}
	var shards []Shard
	for _, b := range bins {
		if len(b.files) == 0 {
			continue
		}
		slices.SortFunc(b.files, byPath)
		shards = append(shards, Shard{Label: label(b.files), Files: b.files})
	}
	slices.SortFunc(shards, func(a, b Shard) int { return cmp.Compare(a.Files[0].Path, b.Files[0].Path) })
	return shards
}

func label(files []File) string {
	lines := map[string]int64{}
	for _, f := range files {
		lines[path.Dir(f.Path)] += f.weight()
	}
	dirs := slices.SortedFunc(maps.Keys(lines), func(a, b string) int {
		return cmp.Or(cmp.Compare(lines[b], lines[a]), cmp.Compare(a, b))
	})
	heaviest := dirs[0]
	if heaviest == "." {
		heaviest = rootLabel
	}
	switch others := len(dirs) - 1; others {
	case 0:
		return heaviest
	case 1:
		return heaviest + " +1 dir"
	default:
		return heaviest + " +" + strconv.Itoa(others) + " dirs"
	}
}
