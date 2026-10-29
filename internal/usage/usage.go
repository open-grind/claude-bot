package usage

import (
	"cmp"
	"maps"
	"slices"
	"time"
)

type Tokens struct {
	Input      int64
	Output     int64
	CacheWrite int64
	CacheRead  int64
}

func (t Tokens) add(o Tokens) Tokens {
	return Tokens{
		Input:      t.Input + o.Input,
		Output:     t.Output + o.Output,
		CacheWrite: t.CacheWrite + o.CacheWrite,
		CacheRead:  t.CacheRead + o.CacheRead,
	}
}

func (t Tokens) Prompt() int64 {
	return t.Input + t.CacheWrite + t.CacheRead
}

func (t Tokens) total() int64 {
	return t.Prompt() + t.Output
}

type Report struct {
	Tokens                map[string]Tokens
	CodeExecutionRequests int64
	Shards                int
	Reviewers             int
	containers            map[string]time.Duration
	costs                 map[string]float64
	unpriced              map[string]bool
}

func (r *Report) AddTokens(model string, t Tokens) {
	r.count(model, t)
	p, known := priceOf(model, t.Prompt())
	r.charge(model, p.of(t))
	if !known {
		r.markUnpriced(model)
	}
}

func (r *Report) AddContainerTime(container string, d time.Duration) {
	if r.containers == nil {
		r.containers = map[string]time.Duration{}
	}
	r.containers[container] += d
}

func (r *Report) Merge(o Report) {
	for model, t := range o.Tokens {
		r.count(model, t)
	}
	for model := range o.unpriced {
		r.markUnpriced(model)
	}
	for container, d := range o.containers {
		r.AddContainerTime(container, d)
	}
	for model, usd := range o.costs {
		r.charge(model, usd)
	}
	r.CodeExecutionRequests += o.CodeExecutionRequests
	r.Shards += o.Shards
	r.Reviewers += o.Reviewers
}

func (r *Report) count(model string, t Tokens) {
	if r.Tokens == nil {
		r.Tokens = map[string]Tokens{}
	}
	r.Tokens[model] = r.Tokens[model].add(t)
}

func (r *Report) charge(model string, usd float64) {
	if r.costs == nil {
		r.costs = map[string]float64{}
	}
	r.costs[model] += usd
}

func (r *Report) markUnpriced(model string) {
	if r.unpriced == nil {
		r.unpriced = map[string]bool{}
	}
	r.unpriced[model] = true
}

func (r Report) Total() Tokens {
	var total Tokens
	for _, t := range r.Tokens {
		total = total.add(t)
	}
	return total
}

func (r Report) Models() []string {
	return slices.SortedFunc(maps.Keys(r.Tokens), func(a, b string) int {
		return cmp.Or(cmp.Compare(r.Tokens[b].total(), r.Tokens[a].total()), cmp.Compare(a, b))
	})
}

func (r Report) ContainerTime() time.Duration {
	var total time.Duration
	for _, d := range r.containers {
		total += d
	}
	return total
}
