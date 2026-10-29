package render

import (
	"testing"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/usage"
)

func TestFooter(t *testing.T) {
	tests := []struct {
		name   string
		report func() usage.Report
		want   string
	}{
		{"nothing spent", func() usage.Report { return usage.Report{} }, ""},
		{
			"design example",
			func() usage.Report {
				var r usage.Report
				r.AddTokens("claude-opus-5-5", usage.Tokens{Input: 23_456, Output: 4_567, CacheWrite: 2_000, CacheRead: 98_000})
				return r
			},
			"<sub>claude-opus-5-5 · 123,456 input · 4,567 output · 98,000 cached · ~$0.21</sub>",
		},
		{
			"design example with containers and shards",
			func() usage.Report {
				var r usage.Report
				r.AddTokens("claude-opus-5-5", usage.Tokens{Input: 23_456, Output: 4_567, CacheWrite: 2_000, CacheRead: 98_000})
				r.AddContainerTime("container_a", 2*time.Minute)
				r.AddContainerTime("container_b", time.Minute+12*time.Second+400*time.Millisecond)
				r.CodeExecutionRequests = 9
				r.Shards, r.Reviewers = 4, 4
				return r
			},
			"<sub>claude-opus-5-5 · 123,456 input · 4,567 output · 98,000 cached · container ~3m 12s · 4 shards · ~$0.22</sub>",
		},
		{
			"lenses on a single shard",
			func() usage.Report {
				var r usage.Report
				r.AddTokens("claude-opus-5-5", usage.Tokens{Input: 1_200, Output: 300})
				r.Shards, r.Reviewers = 1, 4
				return r
			},
			"<sub>claude-opus-5-5 · 1,200 input · 300 output · 4 reviewers · ~$0.01</sub>",
		},
		{
			"lenses on several shards",
			func() usage.Report {
				var r usage.Report
				r.AddTokens("claude-opus-5-5", usage.Tokens{Input: 1_200, Output: 300})
				r.Shards, r.Reviewers = 3, 12
				return r
			},
			"<sub>claude-opus-5-5 · 1,200 input · 300 output · 3 shards · 12 reviewers · ~$0.01</sub>",
		},
		{
			"a single lens on a single shard",
			func() usage.Report {
				var r usage.Report
				r.AddTokens("claude-opus-5-5", usage.Tokens{Input: 1_200, Output: 300})
				r.Shards, r.Reviewers = 1, 1
				return r
			},
			"<sub>claude-opus-5-5 · 1,200 input · 300 output · ~$0.01</sub>",
		},
		{
			"container without shards",
			func() usage.Report {
				var r usage.Report
				r.AddTokens("claude-opus-5-5", usage.Tokens{Input: 1_200, Output: 300})
				r.AddContainerTime("container_a", 45*time.Second)
				return r
			},
			"<sub>claude-opus-5-5 · 1,200 input · 300 output · container ~45s · ~$0.01</sub>",
		},
		{
			"absent parts omitted",
			func() usage.Report {
				var r usage.Report
				r.AddTokens("claude-opus-5-5", usage.Tokens{Input: 1_200, Output: 300})
				return r
			},
			"<sub>claude-opus-5-5 · 1,200 input · 300 output · ~$0.01</sub>",
		},
		{
			"tiny cost",
			func() usage.Report {
				var r usage.Report
				r.AddTokens("claude-opus-5-5", usage.Tokens{Input: 10, Output: 1})
				return r
			},
			"<sub>claude-opus-5-5 · 10 input · 1 output · <$0.01</sub>",
		},
		{
			"fallback model",
			func() usage.Report {
				var r usage.Report
				r.AddTokens("claude-opus-5-5", usage.Tokens{Input: 2_000_000})
				r.AddTokens("claude-opus-4-8", usage.Tokens{Input: 1_000_000, Output: 100_000})
				return r
			},
			"<sub>claude-opus-5-5, claude-opus-4-8 · 3,000,000 input · 100,000 output · ~$15.50</sub>",
		},
		{
			"unknown model flagged",
			func() usage.Report {
				var r usage.Report
				r.AddTokens("claude-next-9", usage.Tokens{Input: 1_000_000})
				return r
			},
			"<sub>claude-next-9 · 1,000,000 input · 0 output · ~$4.00 (claude-next-9 priced as claude-opus-5-5)</sub>",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Footer(tt.report()); got != tt.want {
				t.Fatalf("Footer =\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}
