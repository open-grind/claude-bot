package job

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"git.opengrind.org/open-grind/claude-bot/internal/agent"
	"git.opengrind.org/open-grind/claude-bot/internal/claudetest"
	"git.opengrind.org/open-grind/claude-bot/internal/command"
	"git.opengrind.org/open-grind/claude-bot/internal/crash"
	"git.opengrind.org/open-grind/claude-bot/internal/progress"
	"git.opengrind.org/open-grind/claude-bot/internal/queue"
	"git.opengrind.org/open-grind/claude-bot/internal/reach"
	"git.opengrind.org/open-grind/claude-bot/internal/usage"
)

func metered(m *outcomes, budget *usage.Budget) func(*Options) {
	return func(o *Options) {
		o.Metrics = m
		if budget != nil {
			o.Budget = budget
		}
	}
}

func opus(usd float64) usage.Report {
	var r usage.Report
	r.AddTokens("claude-opus-5-5", usage.Tokens{Output: int64(usd * 1_000_000 / 20)})
	return r
}

func spendTurns(turn time.Duration, usd ...float64) Handlers {
	return spending(func(ctx context.Context, p *progress.Tracker, spend *usage.Meter) (Result, error) {
		p.Phase("Reviewing")
		for i, cost := range usd {
			select {
			case <-time.After(turn):
			case <-ctx.Done():
				return Result{}, fmt.Errorf("claude turn %d: %w", i+1, ctx.Err())
			}
			spend.Add(opus(cost))
		}
		<-ctx.Done()
		return Result{}, fmt.Errorf("claude turn %d: %w", len(usd)+1, ctx.Err())
	})
}

func TestJobBudgetStopsTheJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29)
		j := testJob(3, 29, command.Review)
		m := &outcomes{}
		budget := usage.NewBudget(15, 150, time.Now)
		started := time.Now()
		newRunner(t, f, spendTurns(time.Minute, 6, 6, 6, 6), j, metered(m, budget)).Run(context.Background())
		if elapsed := time.Since(started); elapsed != 3*time.Minute {
			t.Fatalf("Run took %v, want the job stopped by the turn that crossed $15", elapsed)
		}
		checkTwoComments(t, f, j, "❌ Failed: job budget of $15.00 reached\n\n", "@maint\n\n❌ `review` failed: job budget of $15.00 reached")
		if final := f.thread(3)[0].body; !strings.HasSuffix(final, "</details>\n\n<sub>claude-opus-5-5 · 0 input · 900,000 output · ~$18.00</sub>") {
			t.Fatalf("progress comment = %q, want the footer to show the full $18 spent", final)
		}
		if got := m.recorded(); !slices.Equal(got, []string{"review budget"}) {
			t.Fatalf("outcomes = %q", got)
		}
		if spent := budget.SpentToday(); spent < 17.999 || spent > 18.001 {
			t.Fatalf("spent today = %v, want the job's $18", spent)
		}
	})
}

func TestAnswerWhoseLastTurnCrossesTheBudgetIsCompleted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29)
		j := testJob(3, 29, command.Ask)
		m := &outcomes{}
		budget := usage.NewBudget(15, 150, time.Now)
		newRunner(t, f, spending(func(_ context.Context, p *progress.Tracker, spend *usage.Meter) (Result, error) {
			p.Phase("Investigating")
			spend.Add(opus(16))
			return Result{Body: "full answer"}, nil
		}), j, metered(m, budget)).Run(context.Background())
		checkTwoComments(t, f, j, "✅ Completed in 0s", "@maint\n\nfull answer")
		if got := m.recorded(); !slices.Equal(got, []string{"ask completed"}) {
			t.Fatalf("outcomes = %q, want the answered job counted as completed", got)
		}
	})
}

func TestDailyBudgetStopsEveryRunningJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29, 30)
		m := &outcomes{}
		budget := usage.NewBudget(15, 10, time.Now)
		spender, idle := testJob(3, 29, command.Review), testJob(4, 30, command.Ask)
		idle.ID = "job2"
		var wg sync.WaitGroup
		wg.Go(func() {
			newRunner(t, f, spendTurns(time.Minute, 4, 4, 4), spender, metered(m, budget)).Run(context.Background())
		})
		wg.Go(func() { newRunner(t, f, spendTurns(time.Minute), idle, metered(m, budget)).Run(context.Background()) })
		wg.Wait()
		checkTwoComments(t, f, spender, "❌ Failed: daily budget of $10.00 reached\n\n", "@maint\n\n❌ `review` failed: daily budget of $10.00 reached")
		checkTwoComments(t, f, idle, "❌ Failed: daily budget of $10.00 reached\n\n", "@maint\n\n❌ `ask` failed: daily budget of $10.00 reached")
		if got := m.recorded(); !slices.Equal(got, []string{"ask budget", "review budget"}) && !slices.Equal(got, []string{"review budget", "ask budget"}) {
			t.Fatalf("outcomes = %q", got)
		}
		f2 := newFake(31)
		late := testJob(5, 31, command.Review)
		late.ID = "job3"
		ran := false
		newRunner(t, f2, handler(func(ctx context.Context, _ *progress.Tracker) (Result, error) {
			ran = true
			return Result{}, context.Cause(ctx)
		}), late, metered(m, budget)).Run(context.Background())
		if !ran || f2.thread(5)[1].body != "@maint\n\n❌ `review` failed: daily budget of $10.00 reached" {
			t.Fatalf("a job started after the daily budget ran out = %+v", f2.thread(5))
		}
	})
}

func TestOutcomes(t *testing.T) {
	tests := []struct {
		name     string
		handlers Handlers
		cancel   error
		want     string
	}{
		{"completed", stubHandlers(), nil, "review completed"},
		{"failed", handler(func(context.Context, *progress.Tracker) (Result, error) {
			return Result{}, errors.New("fetch thread: boom")
		}), nil, "review failed"},
		{"timeout", handler(blockUntilDone), nil, "review timeout"},
		{"shutdown", handler(blockUntilDone), queue.ErrShutdown, "review shutdown"},
		{"an interrupted result counts the timeout", handler(func(ctx context.Context, _ *progress.Tracker) (Result, error) {
			<-ctx.Done()
			return Result{Body: "Not re-verified.", Interrupted: true}, nil
		}), nil, "review timeout"},
		{"a result finished as the timeout hits is completed", handler(func(ctx context.Context, _ *progress.Tracker) (Result, error) {
			<-ctx.Done()
			return Result{Body: "full answer"}, nil
		}), nil, "review completed"},
		{"an interrupted result counts the shutdown", handler(func(ctx context.Context, _ *progress.Tracker) (Result, error) {
			<-ctx.Done()
			return Result{Body: "Not re-verified.", Interrupted: true}, nil
		}), queue.ErrShutdown, "review shutdown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFake(29)
				m := &outcomes{}
				ctx, cancel := context.WithCancelCause(context.Background())
				defer cancel(nil)
				if tt.cancel != nil {
					go func() {
						time.Sleep(time.Minute)
						cancel(tt.cancel)
					}()
				}
				newRunner(t, f, tt.handlers, testJob(3, 29, command.Review), metered(m, nil)).Run(ctx)
				if got := m.recorded(); !slices.Equal(got, []string{tt.want}) {
					t.Fatalf("outcomes = %q, want [%q]", got, tt.want)
				}
			})
		})
	}
	synctest.Test(t, func(t *testing.T) {
		m := &outcomes{}
		newRunner(t, newFake(29), stubHandlers(), testJob(3, 29, command.Review), metered(m, nil)).Abandon()
		if got := m.recorded(); !slices.Equal(got, []string{"review shutdown"}) {
			t.Fatalf("abandoned outcomes = %q", got)
		}
	})
}

func TestPanickingHandlerFailsTheJobAndTheWorkerSurvives(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29, 30)
		m := &outcomes{}
		logs := &claudetest.SyncBuffer{}
		q := queue.New(1, 4, slog.New(slog.DiscardHandler))
		broken, next := testJob(3, 29, command.Review), testJob(4, 30, command.Ask)
		next.ID = "job2"
		panicking := spending(func(_ context.Context, p *progress.Tracker, spend *usage.Meter) (Result, error) {
			p.Phase("Reviewing")
			spend.Add(opus(0.5))
			var findings []string
			return Result{Body: findings[3]}, nil
		})
		for _, tc := range []struct {
			j        Job
			handlers Handlers
		}{{broken, panicking}, {next, stubHandlers()}} {
			slot, ok := q.Reserve()
			if !ok {
				t.Fatal("Reserve failed")
			}
			slot.Submit(newRunner(t, f, tc.handlers, tc.j, metered(m, nil), func(o *Options) {
				o.Logger = slog.New(slog.NewJSONHandler(logs, nil))
			}))
		}
		synctest.Wait()
		checkTwoComments(t, f, broken, "❌ Failed: internal error\n\n", "@maint\n\n❌ `review` failed: internal error")
		checkTwoComments(t, f, next, "✅ Completed in 0s", "@maint\n\n`ask` is not implemented yet.")
		if final := f.thread(3)[0].body; !strings.HasSuffix(final, "<sub>claude-opus-5-5 · 0 input · 25,000 output · ~$0.50</sub>") {
			t.Fatalf("progress comment = %q, want the usage spent before the panic", final)
		}
		if got := m.recorded(); !slices.Equal(got, []string{"review failed", "ask completed"}) {
			t.Fatalf("outcomes = %q", got)
		}
		checkPanicLogged(t, logs, "job handler panicked", "runtime error: index out of range [3] with length 0", "outcome_test.go")
		if err := q.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestPanicInAJobGoroutineFailsTheJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(29)
		m := &outcomes{}
		logs := &claudetest.SyncBuffer{}
		j := testJob(3, 29, command.Review)
		newRunner(t, f, handler(func(context.Context, *progress.Tracker) (Result, error) {
			uploaded := make(chan error, 1)
			go func() {
				uploaded <- crash.Catch(func() error {
					var files []string
					return errors.New(files[1])
				})
			}()
			return Result{}, fmt.Errorf("prepare sandbox: %w", <-uploaded)
		}), j, metered(m, nil), func(o *Options) {
			o.Logger = slog.New(slog.NewJSONHandler(logs, nil))
		}).Run(context.Background())
		checkTwoComments(t, f, j, "❌ Failed: internal error\n\n", "@maint\n\n❌ `review` failed: internal error")
		if got := m.recorded(); !slices.Equal(got, []string{"review failed"}) {
			t.Fatalf("outcomes = %q", got)
		}
		checkPanicLogged(t, logs, "job handler panicked", "runtime error: index out of range [1] with length 0", "outcome_test.go")
	})
}

func checkPanicLogged(t *testing.T, logs *claudetest.SyncBuffer, msg, value, file string) {
	t.Helper()
	panicked := logLine(logs.String(), `"msg":"`+msg+`"`)
	for _, want := range []string{`"level":"ERROR"`, `"panic":"` + value + `"`, `"stack":"goroutine `, file} {
		if !strings.Contains(panicked, want) {
			t.Fatalf("panic log = %q, want %q", panicked, want)
		}
	}
}

func TestDescribeUnreachableAPI(t *testing.T) {
	dial := &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.ParseIP("160.79.104.10"), Port: 443}, Err: errors.New("connect: connection refused")}
	reset := &net.OpError{Op: "read", Net: "tcp", Addr: &net.TCPAddr{IP: net.ParseIP("160.79.104.10"), Port: 443}, Err: errors.New("connection reset by peer")}
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"dial in a turn", fmt.Errorf("claude turn 1: %w", &url.Error{Op: "Post", URL: "https://api.anthropic.com/v1/messages", Err: &reach.Error{Service: "the Claude API", Err: dial}}), "claude turn 1: couldn't reach the Claude API"},
		{"reset mid-stream", fmt.Errorf("claude turn 3: %w", &reach.Error{Service: "the Claude API", Err: reset}), "claude turn 3: couldn't reach the Claude API"},
		{"shard of a review", fmt.Errorf("every shard failed; shard 1/2 (cmd): claude turn 1: %w", &url.Error{Op: "Post", URL: "https://api.anthropic.com/v1/messages", Err: &reach.Error{Service: "the Claude API", Err: dial}}), "every shard failed; shard 1/2 (cmd): claude turn 1: couldn't reach the Claude API"},
		{"no context", &reach.Error{Service: "the Claude API", Err: dial}, "couldn't reach the Claude API"},
		{"joined", errors.Join(&reach.Error{Service: "the Claude API", Err: dial}, errors.New("other")), "couldn't reach the Claude API"},
	}
	for _, tt := range tests {
		if got := Describe(tt.err); got != tt.want {
			t.Errorf("%s: Describe = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestDescribeRefusedUpload(t *testing.T) {
	var out map[string]any
	refused := agent.NewClient("http://"+claudetest.ClosedAddress(t), "sk-ant-test").Post(context.Background(), "v1/files", nil, &out, option.WithMaxRetries(0))
	got := Describe(fmt.Errorf("prepare sandbox: upload forgejo-claude-1a2b3c4d-archive.tar.gz: %w", refused))
	if want := "prepare sandbox: upload forgejo-claude-1a2b3c4d-archive.tar.gz: couldn't reach the Claude API"; got != want {
		t.Fatalf("Describe = %q, want %q (from %v)", got, want, refused)
	}
	if strings.Contains(got, "127.0.0.1") || strings.Contains(got, "http") {
		t.Fatalf("Describe = %q leaks the address", got)
	}
}
