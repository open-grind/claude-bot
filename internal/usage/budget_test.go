package usage

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

func output(usd float64) Report {
	var r Report
	r.AddTokens("claude-opus-5-5", Tokens{Output: int64(usd * perMillion / 20)})
	return r
}

type stops struct {
	mu     sync.Mutex
	causes []error
}

func (s *stops) stop(cause error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.causes = append(s.causes, cause)
}

func (s *stops) first() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.causes) == 0 {
		return ""
	}
	return s.causes[0].Error()
}

func TestMeterChargesEachTurnOnce(t *testing.T) {
	c := &clock{now: time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)}
	b := NewBudget(15, 150, c.Now)
	var s stops
	m := b.Open(s.stop)
	m.Add(output(1))
	var turn Report
	turn.AddTokens("claude-opus-5-5", Tokens{Input: 250_000})
	turn.AddContainerTime("container_a", 40*time.Second)
	m.Add(turn)
	var later Report
	later.AddContainerTime("container_a", 6*time.Minute)
	m.Add(later)
	want := 1 + 1 + (6*time.Minute+40*time.Second).Hours()*containerUSDPerHour
	if got := m.Report().Cost().USD; !near(got, want) {
		t.Fatalf("job cost = %v, want %v", got, want)
	}
	if got := b.SpentToday(); !near(got, want) {
		t.Fatalf("spent today = %v, want the job's %v: the container minimum is charged once, then only the time past it", got, want)
	}
	if s.first() != "" || b.Exhausted() {
		t.Fatalf("stopped %q under both budgets", s.first())
	}
}

func TestJobBudgetStopsOnlyItsJob(t *testing.T) {
	b := NewBudget(15, 150, time.Now)
	var big, small stops
	m, other := b.Open(big.stop), b.Open(small.stop)
	m.Add(output(10))
	other.Add(output(10))
	if big.first() != "" {
		t.Fatalf("stopped at $10: %q", big.first())
	}
	m.Add(output(5))
	if big.first() != "job budget of $15.00 reached" || small.first() != "" {
		t.Fatalf("stops = %q, %q, want only the job that reached $15", big.first(), small.first())
	}
	if got := m.Report().Cost().USD; !near(got, 15) || !near(b.SpentToday(), 25) {
		t.Fatalf("job = %v, today = %v", got, b.SpentToday())
	}
}

func TestDailyBudgetStopsEveryOpenJob(t *testing.T) {
	b := NewBudget(15, 20, time.Now)
	var first, second, closed stops
	a, other, done := b.Open(first.stop), b.Open(second.stop), b.Open(closed.stop)
	done.Add(output(6))
	done.Close()
	a.Add(output(8))
	if first.first() != "" || second.first() != "" || b.Exhausted() {
		t.Fatal("stopped below $20")
	}
	other.Add(output(6))
	for _, s := range []*stops{&first, &second} {
		if s.first() != "daily budget of $20.00 reached" {
			t.Fatalf("stop = %q, want every open job stopped by the daily budget", s.first())
		}
	}
	if closed.first() != "" || !b.Exhausted() {
		t.Fatalf("closed job stopped = %q, exhausted = %v", closed.first(), b.Exhausted())
	}
	var late stops
	b.Open(late.stop)
	if late.first() != "daily budget of $20.00 reached" {
		t.Fatalf("a job opened past the daily budget = %q, want it stopped at once", late.first())
	}
}

func TestLimitErrorIsTheCancelCause(t *testing.T) {
	b := NewBudget(1, 150, time.Now)
	ctx, stop := context.WithCancelCause(context.Background())
	m := b.Open(stop)
	m.Add(output(1.5))
	var limit *LimitError
	if !errors.As(context.Cause(ctx), &limit) || limit.Scope != "job" || limit.USD != 1 {
		t.Fatalf("cause = %v", context.Cause(ctx))
	}
}

func TestParallelTurnsOvershootTheCapByTheTurnsInFlight(t *testing.T) {
	b := NewBudget(15, 150, time.Now)
	ctx, stop := context.WithCancelCause(context.Background())
	m := b.Open(stop)
	const shards, turns, turnUSD = 6, 50, 0.1
	var wg sync.WaitGroup
	for range shards {
		wg.Go(func() {
			for range turns {
				if ctx.Err() != nil {
					return
				}
				m.Add(output(turnUSD))
			}
		})
	}
	wg.Wait()
	spent := m.Report().Cost().USD
	if spent < 15 || spent > 15+shards*turnUSD+1e-9 {
		t.Fatalf("spent %v, want at least the $15 cap and at most one turn per shard more", spent)
	}
	if !near(b.SpentToday(), spent) {
		t.Fatalf("spent today = %v, want the job's %v", b.SpentToday(), spent)
	}
	if context.Cause(ctx).Error() != "job budget of $15.00 reached" {
		t.Fatalf("cause = %v", context.Cause(ctx))
	}
}

func TestDailyBudgetResetsAtMidnightUTC(t *testing.T) {
	berlin := time.FixedZone("CET", 3600)
	c := &clock{now: time.Date(2026, 10, 27, 23, 30, 0, 0, time.UTC)}
	b := NewBudget(15, 10, c.Now)
	var s stops
	b.Open(s.stop).Add(output(10))
	if !b.Exhausted() || s.first() != "daily budget of $10.00 reached" {
		t.Fatalf("exhausted = %v, stop = %q", b.Exhausted(), s.first())
	}
	c.set(time.Date(2026, 10, 28, 0, 30, 0, 0, berlin))
	if !b.Exhausted() {
		t.Fatal("reset at local midnight, want the UTC day")
	}
	c.set(time.Date(2026, 10, 27, 23, 59, 59, 999_999_999, time.UTC))
	if !b.Exhausted() || !near(b.SpentToday(), 10) {
		t.Fatalf("spent today = %v, want the same UTC day", b.SpentToday())
	}
	c.set(time.Date(2026, 10, 28, 0, 0, 0, 0, time.UTC))
	if b.Exhausted() || b.SpentToday() != 0 {
		t.Fatalf("spent today = %v at 00:00 UTC, want a fresh day", b.SpentToday())
	}
	var next stops
	m := b.Open(next.stop)
	m.Add(output(4))
	if next.first() != "" || !near(b.SpentToday(), 4) {
		t.Fatalf("stop = %q, spent today = %v", next.first(), b.SpentToday())
	}
}

func TestStraddlingJobChargesTheNewDay(t *testing.T) {
	c := &clock{now: time.Date(2026, 10, 27, 23, 59, 0, 0, time.UTC)}
	b := NewBudget(15, 150, c.Now)
	var s stops
	m := b.Open(s.stop)
	m.Add(output(3))
	c.set(time.Date(2026, 10, 28, 0, 1, 0, 0, time.UTC))
	m.Add(output(2))
	if !near(b.SpentToday(), 2) || !near(m.Report().Cost().USD, 5) {
		t.Fatalf("spent today = %v, job = %v, want the turn after midnight on the new day and the job total kept", b.SpentToday(), m.Report().Cost().USD)
	}
}

func TestMeterReportIsACopy(t *testing.T) {
	var s stops
	m := NewBudget(15, 150, time.Now).Open(s.stop)
	m.Add(output(1))
	r := m.Report()
	r.AddTokens("claude-opus-5-5", Tokens{Input: 1})
	m.Add(output(1))
	if got := m.Report().Tokens["claude-opus-5-5"].Input; got != 0 {
		t.Fatalf("input = %d, want the meter untouched by its report's owner", got)
	}
}
