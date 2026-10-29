package review

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"testing"

	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
)

func changed(specs ...any) []forgejo.ChangedFile {
	var files []forgejo.ChangedFile
	for i := 0; i < len(specs); i += 2 {
		files = append(files, forgejo.ChangedFile{Filename: specs[i].(string), Status: "changed", Additions: int64(specs[i+1].(int))})
	}
	return files
}

func layout(p Plan) [][]string {
	out := make([][]string, len(p.Shards))
	for i, s := range p.Shards {
		for _, f := range s.Files {
			out[i] = append(out[i], f.Path)
		}
	}
	return out
}

func labels(p Plan) []string {
	var out []string
	for _, s := range p.Shards {
		out = append(out, s.Label)
	}
	return out
}

func weights(p Plan) []int64 {
	var out []int64
	for _, s := range p.Shards {
		var w int64
		for _, f := range s.Files {
			w += f.weight()
		}
		out = append(out, w)
	}
	return out
}

func checkCoverage(t *testing.T, p Plan, input []forgejo.ChangedFile) {
	t.Helper()
	var want, got []string
	for _, f := range input {
		want = append(want, f.Filename)
	}
	slices.Sort(want)
	for i, s := range p.Shards {
		for _, f := range s.Files {
			got = append(got, f.Path)
			if f.Shard != i {
				t.Errorf("%s in shard %d says shard %d", f.Path, i, f.Shard)
			}
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("planned files = %q, want each changed file exactly once: %q", got, want)
	}
	listed := make([]string, len(p.Files))
	for i, f := range p.Files {
		listed[i] = f.Path
		if s := p.Shards[f.Shard]; !slices.ContainsFunc(s.Files, func(x File) bool { return x.Path == f.Path }) {
			t.Errorf("%s listed with shard %d, which does not hold it", f.Path, f.Shard)
		}
	}
	if !slices.Equal(listed, want) {
		t.Fatalf("plan files = %q, want them sorted by path: %q", listed, want)
	}
}

func TestPlanSmallPullIsOneShard(t *testing.T) {
	input := changed("internal/greet/greet.go", 120, "internal/greet/greet_test.go", 80, "README.md", 4)
	p := NewPlan(input, 1500, 6)
	checkCoverage(t, p, input)
	if got := layout(p); !reflect.DeepEqual(got, [][]string{{"README.md", "internal/greet/greet.go", "internal/greet/greet_test.go"}}) {
		t.Fatalf("layout = %q", got)
	}
	if p.Shards[0].Label != "internal/greet +1 dir" || !slices.Equal(weights(p), []int64{204}) {
		t.Fatalf("shard = %q weighing %v", p.Shards[0].Label, weights(p))
	}
}

func TestPlanBalancesDirectoriesHeaviestFirst(t *testing.T) {
	input := changed("a/x.go", 700, "b/x.go", 600, "c/x.go", 500, "d/x.go", 400, "e/x.go", 300, "f/x.go", 200)
	p := NewPlan(input, 1000, 6)
	checkCoverage(t, p, input)
	want := [][]string{{"a/x.go", "f/x.go"}, {"b/x.go", "e/x.go"}, {"c/x.go", "d/x.go"}}
	if got := layout(p); !reflect.DeepEqual(got, want) {
		t.Fatalf("layout = %q, want %q", got, want)
	}
	if got := weights(p); !slices.Equal(got, []int64{900, 900, 900}) {
		t.Fatalf("weights = %v", got)
	}
	if got := labels(p); !slices.Equal(got, []string{"a +1 dir", "b +1 dir", "c +1 dir"}) {
		t.Fatalf("labels = %q", got)
	}
}

func TestPlanTiesAreBrokenByPath(t *testing.T) {
	input := changed("z/x.go", 100, "y/x.go", 100, "x/x.go", 100, "w/x.go", 100)
	p := NewPlan(input, 200, 6)
	if got, want := layout(p), [][]string{{"w/x.go", "y/x.go"}, {"x/x.go", "z/x.go"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("layout = %q, want %q", got, want)
	}
}

func TestPlanSplitsHeavyDirectoryIntoContiguousChunks(t *testing.T) {
	input := changed("internal/api/a.go", 100, "internal/api/a_test.go", 100, "internal/api/b.go", 100, "internal/api/b_test.go", 100)
	p := NewPlan(input, 200, 6)
	checkCoverage(t, p, input)
	want := [][]string{{"internal/api/a.go", "internal/api/a_test.go"}, {"internal/api/b.go", "internal/api/b_test.go"}}
	if got := layout(p); !reflect.DeepEqual(got, want) {
		t.Fatalf("layout = %q, want %q", got, want)
	}
	if got := labels(p); !slices.Equal(got, []string{"internal/api", "internal/api"}) {
		t.Fatalf("labels = %q", got)
	}
}

func TestPlanKeepsLightDirectoryWhole(t *testing.T) {
	input := changed("internal/api/a.go", 400, "internal/api/b.go", 400, "internal/api/c.go", 400, "internal/api/d.go", 400, "web/app.ts", 150, "web/app.css", 50)
	p := NewPlan(input, 600, 6)
	checkCoverage(t, p, input)
	want := [][]string{{"internal/api/a.go", "internal/api/d.go"}, {"internal/api/b.go", "web/app.css", "web/app.ts"}, {"internal/api/c.go"}}
	if got := layout(p); !reflect.DeepEqual(got, want) {
		t.Fatalf("layout = %q, want %q", got, want)
	}
	if got := weights(p); !slices.Equal(got, []int64{800, 600, 400}) {
		t.Fatalf("weights = %v", got)
	}
}

func TestPlanClampsToMaxShards(t *testing.T) {
	var specs []any
	for i := range 20 {
		specs = append(specs, fmt.Sprintf("pkg%02d/code.go", i), 1000)
	}
	input := changed(specs...)
	p := NewPlan(input, 1500, 6)
	checkCoverage(t, p, input)
	if len(p.Shards) != 6 {
		t.Fatalf("shards = %d, want max_shards 6", len(p.Shards))
	}
	var total int64
	for _, w := range weights(p) {
		total += w
		if w < 3000 || w > 4000 {
			t.Errorf("shard weight %d is unbalanced for 20000 lines over 6 shards", w)
		}
	}
	if total != 20000 {
		t.Fatalf("total weight = %d", total)
	}
}

func TestPlanShardCount(t *testing.T) {
	tests := []struct {
		name       string
		input      []forgejo.ChangedFile
		shardLines int
		maxShards  int
		want       int
	}{
		{"exactly one shard of lines", changed("a/x.go", 1000, "b/x.go", 500), 1500, 6, 1},
		{"one line over", changed("a/x.go", 1000, "b/x.go", 501), 1500, 6, 2},
		{"never more shards than files", changed("big.go", 90000), 1500, 6, 1},
		{"two files", changed("a/big.go", 90000, "b/small.go", 1), 1500, 6, 2},
		{"max_shards 1", changed("a/x.go", 5000, "b/x.go", 5000), 1500, 1, 1},
		{"invalid limits stay safe", changed("a/x.go", 5000, "b/x.go", 5000), 0, 0, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := NewPlan(tt.input, tt.shardLines, tt.maxShards)
			checkCoverage(t, p, tt.input)
			if len(p.Shards) != tt.want {
				t.Fatalf("shards = %d, want %d: %q", len(p.Shards), tt.want, layout(p))
			}
		})
	}
}

func TestPlanDropsShardsLeftEmpty(t *testing.T) {
	input := changed("vendor/huge.go", 9000, "web/a.ts", 100, "web/b.ts", 100, "web/c.ts", 100)
	p := NewPlan(input, 1500, 6)
	checkCoverage(t, p, input)
	if got, want := layout(p), [][]string{{"vendor/huge.go"}, {"web/a.ts", "web/b.ts", "web/c.ts"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("layout = %q, want %q: an unsplittable file leaves no work for the other shards", got, want)
	}
}

func TestPlanLockfilesWeighOne(t *testing.T) {
	input := changed("go.sum", 48000, "web/package-lock.json", 30000, "web/pnpm-lock.yaml", 9000, "Cargo.lock", 7000, "uv.lock", 500, "main.go", 120)
	input = append(input, forgejo.ChangedFile{Filename: "web/bun.lockb", Status: "changed"})
	p := NewPlan(input, 1500, 6)
	checkCoverage(t, p, input)
	if !slices.Equal(weights(p), []int64{126}) {
		t.Fatalf("shards = %d weighing %v, want one shard: lockfile churn must not create shards", len(p.Shards), weights(p))
	}
	if p.Shards[0].Label != "(root) +1 dir" {
		t.Fatalf("label = %q", p.Shards[0].Label)
	}
	notLock := changed("docs/go.sum.md", 1600)
	if p := NewPlan(append(notLock, changed("a.go", 1)...), 1500, 6); len(p.Shards) != 2 {
		t.Fatalf("a file merely named like a lockfile weighs its lines: %d shards", len(p.Shards))
	}
}

func TestPlanRenames(t *testing.T) {
	input := []forgejo.ChangedFile{
		{Filename: "internal/store/store.go", PreviousFilename: "internal/db/db.go", Status: "renamed"},
		{Filename: "internal/store/query.go", PreviousFilename: "internal/db/query.go", Status: "renamed", Additions: 30, Deletions: 10},
		{Filename: "cmd/app/main.go", Status: "changed", Additions: 50},
	}
	p := NewPlan(input, 50, 6)
	checkCoverage(t, p, input)
	if got, want := layout(p), [][]string{{"cmd/app/main.go"}, {"internal/store/query.go", "internal/store/store.go"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("layout = %q, want renamed files planned under their new directory: %q", got, want)
	}
	moved := p.Shards[1].Files[1]
	if moved != (File{Path: "internal/store/store.go", Previous: "internal/db/db.go", Status: "renamed", Shard: 1}) {
		t.Fatalf("pure rename = %+v", moved)
	}
	if got := weights(p); !slices.Equal(got, []int64{50, 41}) {
		t.Fatalf("weights = %v, want a pure rename to weigh 1", got)
	}
}

func TestPlanIsDeterministic(t *testing.T) {
	var specs []any
	for i := range 60 {
		specs = append(specs, fmt.Sprintf("dir%d/sub%d/file%02d.go", i%7, i%3, i), 50+(i*37)%400)
	}
	input := changed(specs...)
	want := NewPlan(input, 1500, 6)
	checkCoverage(t, want, input)
	if len(want.Shards) != 6 {
		t.Fatalf("shards = %d", len(want.Shards))
	}
	rng := rand.New(rand.NewPCG(1, 2))
	for range 20 {
		shuffled := slices.Clone(input)
		rng.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		if got := NewPlan(shuffled, 1500, 6); !reflect.DeepEqual(got, want) {
			t.Fatalf("plan depends on the order Forgejo lists files in:\n%q\nwant\n%q", layout(got), layout(want))
		}
	}
}

func TestPlanLiveForgejoFiles(t *testing.T) {
	data, err := os.ReadFile("testdata/pulls-4-files.json")
	if err != nil {
		t.Fatal(err)
	}
	var input []forgejo.ChangedFile
	if err := json.Unmarshal(data, &input); err != nil {
		t.Fatal(err)
	}
	p := NewPlan(input, 50, 6)
	checkCoverage(t, p, input)
	want := [][]string{
		{"CONTRIBUTING.txt", "README.markdown"},
		{"assets/blob.bin", "assets/nul.png", "docs/a.md", "docs/b.md"},
		{"docs/big.md"},
		{"docs/c.md", "docs/usage.md", "internal/greet/greet.go"},
	}
	if got := layout(p); !reflect.DeepEqual(got, want) {
		t.Fatalf("layout = %q, want %q", got, want)
	}
	if got := labels(p); !slices.Equal(got, []string{"(root)", "docs +1 dir", "docs", "docs +1 dir"}) {
		t.Fatalf("labels = %q", got)
	}
	if got := weights(p); !slices.Equal(got, []int64{20, 7, 120, 9}) {
		t.Fatalf("weights = %v", got)
	}
	deleted := p.Files[slices.IndexFunc(p.Files, func(f File) bool { return f.Path == "docs/usage.md" })]
	if deleted.Status != "deleted" || deleted.Deletions != 5 || deleted.Shard != 3 {
		t.Fatalf("deleted file = %+v", deleted)
	}
}

func TestPlanWithoutFiles(t *testing.T) {
	if p := NewPlan(nil, 1500, 6); len(p.Shards) != 0 || len(p.Files) != 0 {
		t.Fatalf("plan = %+v", p)
	}
}

func TestPlanLabels(t *testing.T) {
	tests := []struct {
		input []forgejo.ChangedFile
		want  string
	}{
		{changed("README.md", 3), "(root)"},
		{changed("internal/api/a.go", 30, "internal/api/b.go", 30, "go.mod", 2), "internal/api +1 dir"},
		{changed("web/a.ts", 5, "cmd/x.go", 5, "docs/y.md", 1), "cmd +2 dirs"},
	}
	for _, tt := range tests {
		if got := NewPlan(tt.input, 1500, 6).Shards[0].Label; got != tt.want {
			t.Errorf("label = %q, want %q", got, tt.want)
		}
	}
}
