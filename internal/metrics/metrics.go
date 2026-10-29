package metrics

import (
	"cmp"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"

	"git.opengrind.org/open-grind/claude-bot/internal/usage"
)

const (
	contentType    = "text/plain; version=0.0.4; charset=utf-8"
	prefix         = "forgejo_claude_"
	containerModel = "container"
)

type Gauges struct {
	SpentToday   func() float64
	QueueDepth   func() int
	JobsInFlight func() int
}

type Registry struct {
	gauges Gauges

	mu               sync.Mutex
	jobs             map[labels]float64
	dropped          map[labels]float64
	tokens           map[labels]float64
	costs            map[labels]float64
	containerSeconds float64
	prompt           int64
	cacheRead        int64
}

func New(g Gauges) *Registry {
	return &Registry{
		gauges:  g,
		jobs:    map[labels]float64{},
		dropped: map[labels]float64{},
		tokens:  map[labels]float64{},
		costs:   map[labels]float64{},
	}
}

func (r *Registry) RecordJob(command, outcome string, u usage.Report) {
	cost := u.Cost()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.jobs[labels{"command", command, "outcome", outcome}]++
	for model, t := range u.Tokens {
		for _, kind := range []struct {
			name  string
			count int64
		}{{"input", t.Input}, {"output", t.Output}, {"cache_write", t.CacheWrite}, {"cache_read", t.CacheRead}} {
			r.tokens[labels{"model", model, "kind", kind.name}] += float64(kind.count)
		}
		r.prompt += t.Prompt()
		r.cacheRead += t.CacheRead
	}
	for model, usd := range cost.Models {
		r.costs[labels{"model", model}] += usd
	}
	if cost.Container > 0 {
		r.costs[labels{"model", containerModel}] += cost.Container
	}
	r.containerSeconds += u.ContainerTime().Seconds()
}

func (r *Registry) RecordDrop(reason string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dropped[labels{"reason", reason}]++
}

func (r *Registry) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", contentType)
	_, _ = io.WriteString(w, r.exposition())
}

func (r *Registry) exposition() string {
	spent, depth, inFlight := r.gauges.SpentToday(), r.gauges.QueueDepth(), r.gauges.JobsInFlight()
	r.mu.Lock()
	defer r.mu.Unlock()
	var b strings.Builder
	family(&b, "jobs_total", "counter", "Jobs finished, by command and outcome.", r.jobs)
	family(&b, "dropped_total", "counter", "Requests dropped at intake, by reason.", r.dropped)
	family(&b, "tokens_total", "counter", "Claude tokens used by finished jobs, by model and kind.", r.tokens)
	single(&b, "cache_hit_ratio", "gauge", "Share of prompt tokens read from the prompt cache since the process started.", r.cacheHitRatio())
	single(&b, "container_seconds_total", "counter", "Estimated code execution container time of finished jobs in seconds: the observed wall time of the turns that used a container, before the 5-minute billing minimum.", r.containerSeconds)
	family(&b, "cost_usd_total", "counter", "Estimated cost of finished jobs in US dollars, by model; container time is model=\"container\".", r.costs)
	single(&b, "budget_spent_today_usd", "gauge", "Estimated spend of the current UTC day in US dollars, counted turn by turn.", spent)
	single(&b, "queue_depth", "gauge", "Jobs waiting in the queue.", float64(depth))
	single(&b, "jobs_in_flight", "gauge", "Jobs being run by a worker.", float64(inFlight))
	return b.String()
}

func (r *Registry) cacheHitRatio() float64 {
	if r.prompt == 0 {
		return 0
	}
	return float64(r.cacheRead) / float64(r.prompt)
}

type labels [4]string

func (l labels) String() string {
	var pairs []string
	for i := 0; i < len(l) && l[i] != ""; i += 2 {
		pairs = append(pairs, l[i]+`="`+escapeLabel(l[i+1])+`"`)
	}
	return "{" + strings.Join(pairs, ",") + "}"
}

func family(b *strings.Builder, name, kind, help string, series map[labels]float64) {
	header(b, name, kind, help)
	for _, l := range slices.SortedFunc(maps.Keys(series), func(a, b labels) int { return cmp.Compare(a.String(), b.String()) }) {
		sample(b, name+l.String(), series[l])
	}
}

func single(b *strings.Builder, name, kind, help string, value float64) {
	header(b, name, kind, help)
	sample(b, name, value)
}

func header(b *strings.Builder, name, kind, help string) {
	b.WriteString("# HELP " + prefix + name + " " + escapeHelp(help) + "\n")
	b.WriteString("# TYPE " + prefix + name + " " + kind + "\n")
}

func sample(b *strings.Builder, series string, value float64) {
	b.WriteString(prefix + series + " " + strconv.FormatFloat(value, 'f', -1, 64) + "\n")
}

var (
	helpEscaper  = strings.NewReplacer(`\`, `\\`, "\n", `\n`)
	labelEscaper = strings.NewReplacer(`\`, `\\`, "\n", `\n`, `"`, `\"`)
)

func escapeHelp(s string) string {
	return helpEscaper.Replace(s)
}

func escapeLabel(s string) string {
	return labelEscaper.Replace(s)
}
