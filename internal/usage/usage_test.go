package usage

import (
	"math"
	"slices"
	"testing"
	"time"
)

func near(a, b float64) bool {
	return math.Abs(a-b) < 1e-9
}

func TestMergeAddsEverything(t *testing.T) {
	var first, second, total Report
	first.AddTokens("claude-opus-5-5", Tokens{Input: 100, Output: 10, CacheWrite: 1000})
	second.AddTokens("claude-opus-5-5", Tokens{Input: 20, Output: 5, CacheRead: 1000})
	second.AddTokens("claude-opus-5", Tokens{Input: 7, Output: 3})
	second.AddTokens("claude-next-9", Tokens{Input: 1})
	total.Merge(first)
	total.Merge(second)

	if got := total.Tokens["claude-opus-5-5"]; got != (Tokens{Input: 120, Output: 15, CacheWrite: 1000, CacheRead: 1000}) {
		t.Fatalf("opus-5-5 tokens = %+v", got)
	}
	if got := total.Total(); got != (Tokens{Input: 128, Output: 18, CacheWrite: 1000, CacheRead: 1000}) {
		t.Fatalf("total = %+v", got)
	}
	if got := total.Total().Prompt(); got != 2128 {
		t.Fatalf("prompt tokens = %d", got)
	}
	if got := total.Models(); !slices.Equal(got, []string{"claude-opus-5-5", "claude-opus-5", "claude-next-9"}) {
		t.Fatalf("models = %q, want the busiest first", got)
	}
	c := total.Cost()
	if want := first.Cost().USD + second.Cost().USD; !near(c.USD, want) || !slices.Equal(c.Unpriced, []string{"claude-next-9"}) {
		t.Fatalf("cost = %+v, want %v", c, want)
	}
	if first.Tokens["claude-opus-5-5"].Input != 100 || len(first.Cost().Unpriced) != 0 {
		t.Fatal("Merge mutated its argument")
	}
}

func TestMergeAddsContainerUsage(t *testing.T) {
	var shard, synthesis, total Report
	shard.AddTokens("claude-opus-5-5", Tokens{Input: 10})
	shard.AddContainerTime("container_a", 2*time.Minute)
	shard.CodeExecutionRequests = 3
	shard.Shards, shard.Reviewers = 1, 4
	synthesis.AddContainerTime("container_a", 4*time.Minute)
	synthesis.AddContainerTime("container_b", 30*time.Second)
	synthesis.CodeExecutionRequests = 2
	synthesis.Shards, synthesis.Reviewers = 1, 2
	total.Merge(shard)
	total.Merge(synthesis)

	if got := total.ContainerTime(); got != 6*time.Minute+30*time.Second {
		t.Fatalf("container time = %v", got)
	}
	if total.CodeExecutionRequests != 5 || total.Shards != 2 || total.Reviewers != 6 {
		t.Fatalf("code execution requests = %d, shards = %d, reviewers = %d", total.CodeExecutionRequests, total.Shards, total.Reviewers)
	}
	want := 10*4.0/1_000_000 + (6.0/60)*0.05 + (5.0/60)*0.05
	if c := total.Cost(); !near(c.USD, want) {
		t.Fatalf("cost = %v, want %v: container_a spans both reports, container_b is billed its 5-minute minimum", c.USD, want)
	}
	if shard.ContainerTime() != 2*time.Minute {
		t.Fatal("Merge mutated its argument")
	}
}

func TestContainerCost(t *testing.T) {
	tests := []struct {
		name  string
		times map[string]time.Duration
		want  float64
	}{
		{"no container", nil, 0},
		{"short container billed 5 minutes", map[string]time.Duration{"c1": 40 * time.Second}, (5.0 / 60) * 0.05},
		{"long container billed its time", map[string]time.Duration{"c1": 2 * time.Hour}, 2 * 0.05},
		{"minimum applies per container", map[string]time.Duration{"c1": time.Minute, "c2": time.Minute}, 2 * (5.0 / 60) * 0.05},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var r Report
			for id, d := range tt.times {
				r.AddContainerTime(id, d)
			}
			if c := r.Cost(); !near(c.USD, tt.want) {
				t.Fatalf("cost = %v, want %v", c.USD, tt.want)
			}
		})
	}
}

func TestContainerTimeAccumulatesPerContainer(t *testing.T) {
	var r Report
	r.AddContainerTime("c1", 3*time.Minute)
	r.AddContainerTime("c1", 3*time.Minute)
	if want := (6.0 / 60) * 0.05; !near(r.Cost().USD, want) || r.ContainerTime() != 6*time.Minute {
		t.Fatalf("cost = %v, time = %v: two 3-minute turns in one container bill 6 minutes, not two minimums", r.Cost().USD, r.ContainerTime())
	}
}

func TestModelsTieBreakByName(t *testing.T) {
	var r Report
	r.AddTokens("claude-opus-5", Tokens{Input: 1})
	r.AddTokens("claude-opus-4-8", Tokens{Output: 1})
	if got := r.Models(); !slices.Equal(got, []string{"claude-opus-4-8", "claude-opus-5"}) {
		t.Fatalf("models = %q", got)
	}
}

func TestTokenCost(t *testing.T) {
	million := Tokens{Input: 1_000_000, Output: 1_000_000, CacheWrite: 1_000_000, CacheRead: 1_000_000}
	shortHaiku := Tokens{Input: 40_000, Output: 1_000_000, CacheWrite: 30_000, CacheRead: 30_000}
	longHaiku := Tokens{Input: 40_001, Output: 1_000_000, CacheWrite: 30_000, CacheRead: 30_000}
	tests := []struct {
		name     string
		model    string
		tokens   Tokens
		want     float64
		unpriced bool
	}{
		{"opus 5.5", "claude-opus-5-5", million, 4 + 20 + 5 + 0.20, false},
		{"fable 5.1", "claude-fable-5-1", million, 10 + 50 + 12.5 + 0.25, false},
		{"opus 5", "claude-opus-5", million, 5 + 25 + 6.25 + 0.50, false},
		{"opus 4.8", "claude-opus-4-8", million, 5 + 25 + 6.25 + 0.50, false},
		{"dated snapshot", "claude-opus-4-8-20260415", million, 5 + 25 + 6.25 + 0.50, false},
		{"sonnet 5.5", "claude-sonnet-5-5", million, 2 + 10 + 2.5 + 0.10, false},
		{"sonnet 5.5 cache reads", "claude-sonnet-5-5", Tokens{CacheRead: 1_000_000}, 0.10, false},
		{"haiku 5.5 up to 100K prompt", "claude-haiku-5-5", shortHaiku, (40_000*0.10 + 1_000_000*0.50 + 30_000*0.125 + 30_000*0.01) / 1_000_000, false},
		{"haiku 5.5 over 100K prompt", "claude-haiku-5-5", longHaiku, (40_001*0.50 + 1_000_000*2.50 + 30_000*0.625 + 30_000*0.05) / 1_000_000, false},
		{"opus 5.5 cache writes", "claude-opus-5-5", Tokens{CacheWrite: 1_000_000}, 5, false},
		{"haiku 5.5 cache writes over 100K prompt", "claude-haiku-5-5", Tokens{CacheWrite: 100_001}, 100_001 * 0.625 / 1_000_000, false},
		{"unknown model", "claude-next-9", million, 4 + 20 + 5 + 0.20, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var r Report
			r.AddTokens(tt.model, tt.tokens)
			c := r.Cost()
			if !near(c.USD, tt.want) {
				t.Fatalf("cost = %+v, want %v", c, tt.want)
			}
			if (len(c.Unpriced) == 1 && c.Unpriced[0] == tt.model) != tt.unpriced {
				t.Fatalf("unpriced = %q", c.Unpriced)
			}
		})
	}
}

func TestPromptTierIsPerRequest(t *testing.T) {
	var r Report
	r.AddTokens("claude-haiku-5-5", Tokens{Input: 60_000})
	r.AddTokens("claude-haiku-5-5", Tokens{Input: 60_000})
	if want := 120_000 * 0.10 / 1_000_000; !near(r.Cost().USD, want) {
		t.Fatalf("cost = %v, want %v: each 60K request stays in the lower tier", r.Cost().USD, want)
	}
	var merged Report
	merged.Merge(r)
	if !near(merged.Cost().USD, r.Cost().USD) {
		t.Fatalf("merged cost = %v, want %v", merged.Cost().USD, r.Cost().USD)
	}
}

func TestOpusRealisticJob(t *testing.T) {
	var r Report
	r.AddTokens("claude-opus-5-5", Tokens{Input: 23_456, Output: 4_567, CacheWrite: 2_000, CacheRead: 98_000})
	want := (23_456*4.0 + 4_567*20.0 + 2_000*5.0 + 98_000*0.20) / 1_000_000
	if c := r.Cost(); !near(c.USD, want) || len(c.Unpriced) != 0 {
		t.Fatalf("cost = %+v, want %v", c, want)
	}
}

func TestCostSplitsModelsAndContainers(t *testing.T) {
	var r Report
	r.AddTokens("claude-opus-5-5", Tokens{Output: 1_000_000})
	r.AddTokens("claude-opus-4-8", Tokens{Input: 1_000_000})
	r.AddTokens("claude-opus-5-5", Tokens{Input: 1_000_000})
	r.AddContainerTime("container_a", time.Hour)
	var merged Report
	merged.Merge(r)
	c := merged.Cost()
	if !near(c.Models["claude-opus-5-5"], 24) || !near(c.Models["claude-opus-4-8"], 5) || len(c.Models) != 2 || !near(c.Container, 0.05) || !near(c.USD, 29.05) {
		t.Fatalf("cost = %+v", c)
	}
}
