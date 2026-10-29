package usage

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"
)

type LimitError struct {
	Scope string
	USD   float64
}

func (e *LimitError) Error() string {
	return fmt.Sprintf("%s budget of $%.2f reached", e.Scope, e.USD)
}

type Budget struct {
	jobUSD   float64
	dailyUSD float64
	now      func() time.Time

	mu    sync.Mutex
	day   time.Time
	spent float64
	open  map[*Meter]struct{}
}

func NewBudget(jobUSD, dailyUSD float64, now func() time.Time) *Budget {
	return &Budget{jobUSD: jobUSD, dailyUSD: dailyUSD, now: now, open: map[*Meter]struct{}{}}
}

func (b *Budget) Exhausted() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.today() >= b.dailyUSD
}

func (b *Budget) SpentToday() float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.today()
}

func (b *Budget) Open(stop context.CancelCauseFunc) *Meter {
	m := &Meter{budget: b, stop: stop}
	b.mu.Lock()
	b.open[m] = struct{}{}
	exhausted := b.today() >= b.dailyUSD
	b.mu.Unlock()
	if exhausted {
		stop(b.dailyLimit())
	}
	return m
}

func (b *Budget) today() float64 {
	if day := utcDay(b.now()); !day.Equal(b.day) {
		b.day, b.spent = day, 0
	}
	return b.spent
}

func (b *Budget) charge(m *Meter, usd, jobTotal float64) {
	b.mu.Lock()
	b.spent = b.today() + usd
	var stopped []*Meter
	if b.spent >= b.dailyUSD {
		stopped = slices.Collect(maps.Keys(b.open))
	}
	b.mu.Unlock()
	if jobTotal >= b.jobUSD {
		m.stop(b.jobLimit())
	}
	for _, o := range stopped {
		o.stop(b.dailyLimit())
	}
}

func (b *Budget) close(m *Meter) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.open, m)
}

func (b *Budget) jobLimit() error {
	return &LimitError{Scope: "job", USD: b.jobUSD}
}

func (b *Budget) dailyLimit() error {
	return &LimitError{Scope: "daily", USD: b.dailyUSD}
}

func utcDay(t time.Time) time.Time {
	year, month, day := t.UTC().Date()
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

type Meter struct {
	budget *Budget
	stop   context.CancelCauseFunc

	mu      sync.Mutex
	report  Report
	charged float64
}

func (m *Meter) Add(r Report) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.report.Merge(r)
	total := m.report.Cost().USD
	spent := total - m.charged
	m.charged = total
	m.budget.charge(m, spent, total)
}

func (m *Meter) Report() Report {
	m.mu.Lock()
	defer m.mu.Unlock()
	var copied Report
	copied.Merge(m.report)
	return copied
}

func (m *Meter) Close() {
	m.budget.close(m)
}
