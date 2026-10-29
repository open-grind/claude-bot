package handler

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/agent"
	"git.opengrind.org/open-grind/claude-bot/internal/command"
	"git.opengrind.org/open-grind/claude-bot/internal/config"
	"git.opengrind.org/open-grind/claude-bot/internal/job"
	"git.opengrind.org/open-grind/claude-bot/internal/usage"
)

const turnLength = 10 * time.Second

func dollars(usd float64) usage.Tokens {
	return usage.Tokens{Output: int64(usd * 1_000_000 / 20)}
}

func turnsUntilStopped(ctx context.Context, req agent.Request, usd float64, turns *atomic.Int64) error {
	for turn := 1; ; turn++ {
		select {
		case <-time.After(turnLength):
		case <-ctx.Done():
			return fmt.Errorf("claude turn %d: %w", turn, ctx.Err())
		}
		turns.Add(1)
		spend(req, model, dollars(usd))
	}
}

type budgetRun struct {
	forge    *fakeForge
	claude   *fakeClaude
	budget   *usage.Budget
	outcomes *outcomes
}

func runShardedUnderBudget(t *testing.T, jobUSD float64, run func(ctx context.Context, req agent.Request) (agent.Result, error)) budgetRun {
	t.Helper()
	f := pullForge()
	f.files = threeDirectories()
	f.diff = threeDirectoriesDiff()
	ws := pullWorkspace()
	claude := &fakeClaude{run: run}
	d := deps(f, claude, ws)
	d.Review = config.Review{ShardLines: 100, MaxShards: 6, Parallel: 3}
	j := commandJob(command.Review, "review", true)
	budget := usage.NewBudget(jobUSD, 150, time.Now)
	recorded := &outcomes{}
	opts := job.Options{
		Forge:    f,
		Uploads:  ws,
		Handlers: job.Handlers{command.Review: Review(d)},
		Budget:   budget,
		Metrics:  recorded,
		Timeout:  30 * time.Minute,
		Logger:   slog.New(slog.DiscardHandler),
	}
	job.NewRunner(opts, j, startTracker(t, f, j, 3*time.Second)).Run(context.Background())
	return budgetRun{forge: f, claude: claude, budget: budget, outcomes: recorded}
}

func TestParallelShardsRacingTheJobBudgetOvershootByTheTurnsInFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const turnUSD = 2.0
		var turns atomic.Int64
		r := runShardedUnderBudget(t, 15, func(ctx context.Context, req agent.Request) (agent.Result, error) {
			return agent.Result{}, turnsUntilStopped(ctx, req, turnUSD, &turns)
		})
		if len(r.forge.posted) != 2 || r.forge.posted[1] != "@maint\n\n❌ `review` failed: job budget of $15.00 reached" {
			t.Fatalf("comments = %q", r.forge.posted)
		}
		spent := r.budget.SpentToday()
		if spent < 15 || spent > 15+3*turnUSD || float64(turns.Load())*turnUSD != spent {
			t.Fatalf("spent $%v in %d turns, want the cap plus at most one turn per shard in flight", spent, turns.Load())
		}
		final := r.forge.edits[len(r.forge.edits)-1]
		if want := fmt.Sprintf("~$%.2f</sub>", spent); !strings.HasPrefix(final, "❌ Failed: job budget of $15.00 reached\n") || !strings.HasSuffix(final, want) || !strings.Contains(final, " · 3 shards · ") {
			t.Fatalf("progress =\n%s\nwant the failure and the full spend %s", final, want)
		}
		if strings.Contains(final, "Synthesizing") || slices.ContainsFunc(r.claude.requests, isSynthesis) {
			t.Fatal("the synthesis ran past the budget")
		}
	})
}

func TestJobBudgetPostsTheShardFindingsUnverified(t *testing.T) {
	reports := map[int]string{1: shardOne, 2: shardTwo}
	tests := []struct {
		name      string
		synthesis bool
		why       string
		missed    string
	}{
		{"while a shard runs", false, "the synthesis never ran (job budget of $15.00 reached)", "\n- Couldn't verify: go vet: toolchain too old; shard 3/3 (web) was interrupted before it reported"},
		{"during the synthesis", true, "the synthesis was interrupted (job budget of $15.00 reached)", "\n- Couldn't verify: go vet: toolchain too old\n\n### Raw output of shard 3/3 (web)\n\nweb/app.ts looks fine."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var turns atomic.Int64
				r := runShardedUnderBudget(t, 15, func(ctx context.Context, req agent.Request) (agent.Result, error) {
					n := shardNumber(req)
					switch {
					case isSynthesis(req) && tt.synthesis, n == 3 && !tt.synthesis:
						return agent.Result{}, turnsUntilStopped(ctx, req, 1, &turns)
					case n == 3:
						spend(req, model, dollars(2))
						return agent.Result{Passages: []agent.Passage{{Text: "web/app.ts looks fine."}}, Container: "container_shard_3"}, nil
					}
					spend(req, model, dollars(2))
					return agent.Result{Passages: []agent.Passage{{Text: reports[n]}}, Container: "container_shard_" + strconv.Itoa(n)}, nil
				})
				body := r.forge.posted[1]
				if !strings.HasPrefix(body, "@maint\n\nNot re-verified: "+tt.why+", so these are the shards' findings as reported.\n\n"+tokenFinding+flagFinding[:len(flagFinding)-1]) ||
					!strings.HasSuffix(body, tt.missed) || len(r.forge.reviewed) != 0 {
					t.Fatalf("result =\n%s\nreviews = %+v, want the unverified findings as a comment", body, r.forge.reviewed)
				}
				final := r.forge.edits[len(r.forge.edits)-1]
				if !strings.HasPrefix(final, "✅ Completed in ") || !strings.Contains(final, " · 3 shards · ") {
					t.Fatalf("progress =\n%s", final)
				}
				if spent := r.budget.SpentToday(); spent < 15 || spent > 16 {
					t.Fatalf("spent $%v, want the run stopped by the turn that reached $15", spent)
				}
				if got := r.outcomes.list(); !slices.Equal(got, []string{"review budget"}) {
					t.Fatalf("outcomes = %q, want the stopped review counted as budget", got)
				}
			})
		})
	}
}

func TestSynthesisWhoseLastTurnCrossesTheBudgetIsCompleted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reports := map[int]string{1: shardOne, 2: shardTwo, 3: shardThree}
		r := runShardedUnderBudget(t, 15, func(_ context.Context, req agent.Request) (agent.Result, error) {
			if isSynthesis(req) {
				spend(req, model, dollars(10))
				return agent.Result{Passages: []agent.Passage{{Text: finalJSON}}}, nil
			}
			n := shardNumber(req)
			spend(req, model, dollars(2))
			return agent.Result{Passages: []agent.Passage{{Text: reports[n]}}, Container: "container_shard_" + strconv.Itoa(n)}, nil
		})
		if len(r.forge.posted) != 1 || len(r.forge.reviewed) != 1 || r.forge.reviewed[0].Body != "@maint\n\n"+finalReview.Body || len(r.forge.reviewed[0].Comments) != 1 {
			t.Fatalf("comments = %q, reviews = %+v, want the progress comment and the synthesized review", r.forge.posted, r.forge.reviewed)
		}
		if got := r.outcomes.list(); !slices.Equal(got, []string{"review completed"}) {
			t.Fatalf("outcomes = %q, want the finished review counted as completed", got)
		}
	})
}
