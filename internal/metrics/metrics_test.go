package metrics

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/usage"
)

var (
	metricName = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)
	labelName  = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
)

type series struct {
	name   string
	labels map[string]string
	value  float64
}

func (s series) key() string {
	return fmt.Sprintf("%s%v", s.name, s.labels)
}

func parse(t *testing.T, text string) []series {
	t.Helper()
	if !strings.HasSuffix(text, "\n") {
		t.Fatal("exposition does not end with a newline")
	}
	var out []series
	helped, typed := map[string]bool{}, map[string]string{}
	seen := map[string]bool{}
	family := ""
	for i, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		fail := func(format string, args ...any) {
			t.Helper()
			t.Fatalf("line %d %q: %s", i+1, line, fmt.Sprintf(format, args...))
		}
		if line == "" {
			fail("empty line")
		}
		if comment, ok := strings.CutPrefix(line, "# "); ok {
			keyword, rest, _ := strings.Cut(comment, " ")
			name, detail, ok := strings.Cut(rest, " ")
			switch {
			case !ok || !metricName.MatchString(name):
				fail("malformed %s line", keyword)
			case keyword == "HELP":
				if helped[name] || typed[name] != "" {
					fail("HELP must come once, before TYPE")
				}
				checkEscapes(t, detail, `\n`)
				helped[name] = true
			case keyword == "TYPE":
				if typed[name] != "" || !helped[name] {
					fail("TYPE must come once, after HELP")
				}
				if detail != "counter" && detail != "gauge" {
					fail("type %q", detail)
				}
				if detail == "counter" && !strings.HasSuffix(name, "_total") {
					fail("counter without _total")
				}
				typed[name], family = detail, name
			default:
				fail("unknown comment")
			}
			continue
		}
		s := parseSample(t, line)
		if s.name != family {
			fail("sample outside its family %q", family)
		}
		if seen[s.key()] {
			fail("duplicate series")
		}
		seen[s.key()] = true
		if typed[s.name] == "counter" && s.value < 0 {
			fail("negative counter")
		}
		out = append(out, s)
	}
	return out
}

func checkEscapes(t *testing.T, s, allowed string) {
	t.Helper()
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' {
			continue
		}
		if i+1 == len(s) || !strings.ContainsRune(allowed+`\`, rune(s[i+1])) {
			t.Fatalf("invalid escape in %q", s)
		}
		i++
	}
}

func parseSample(t *testing.T, line string) series {
	t.Helper()
	s := series{labels: map[string]string{}}
	rest := line
	end := strings.IndexAny(rest, "{ ")
	if end < 0 {
		t.Fatalf("sample %q has no value", line)
	}
	s.name, rest = rest[:end], rest[end:]
	if !metricName.MatchString(s.name) {
		t.Fatalf("sample %q: bad name", line)
	}
	if strings.HasPrefix(rest, "{") {
		rest = parseLabels(t, line, rest[1:], s.labels)
	}
	value, ok := strings.CutPrefix(rest, " ")
	if !ok || strings.Contains(value, " ") {
		t.Fatalf("sample %q: want exactly one value and no timestamp", line)
	}
	v, err := strconv.ParseFloat(value, 64)
	if err != nil {
		t.Fatalf("sample %q: value: %v", line, err)
	}
	s.value = v
	return s
}

func parseLabels(t *testing.T, line, rest string, labels map[string]string) string {
	t.Helper()
	for {
		name, after, ok := strings.Cut(rest, `="`)
		if !ok || !labelName.MatchString(name) {
			t.Fatalf("sample %q: bad label name %q", line, name)
		}
		if _, dup := labels[name]; dup {
			t.Fatalf("sample %q: duplicate label %q", line, name)
		}
		var b strings.Builder
		i := 0
		for ; i < len(after) && after[i] != '"'; i++ {
			switch c := after[i]; {
			case c == '\n':
				t.Fatalf("sample %q: raw newline in a label value", line)
			case c != '\\':
				b.WriteByte(c)
			case i+1 < len(after) && after[i+1] == 'n':
				b.WriteByte('\n')
				i++
			case i+1 < len(after) && (after[i+1] == '\\' || after[i+1] == '"'):
				b.WriteByte(after[i+1])
				i++
			default:
				t.Fatalf("sample %q: invalid escape", line)
			}
		}
		if i == len(after) {
			t.Fatalf("sample %q: unterminated label value", line)
		}
		labels[name] = b.String()
		rest = after[i+1:]
		switch {
		case strings.HasPrefix(rest, ","):
			rest = rest[1:]
		case strings.HasPrefix(rest, "}"):
			return rest[1:]
		default:
			t.Fatalf("sample %q: labels not closed", line)
		}
	}
}

func gauges(spent float64, depth, inFlight int) Gauges {
	return Gauges{
		SpentToday:   func() float64 { return spent },
		QueueDepth:   func() int { return depth },
		JobsInFlight: func() int { return inFlight },
	}
}

func review() usage.Report {
	var r usage.Report
	r.AddTokens("claude-opus-5-5", usage.Tokens{Input: 250_000, Output: 50_000, CacheWrite: 200_000, CacheRead: 1_250_000})
	r.AddContainerTime("container_a", 20*time.Minute)
	r.AddContainerTime("container_a", 10*time.Minute)
	return r
}

func ask() usage.Report {
	var r usage.Report
	r.AddTokens("claude-fable-5-1", usage.Tokens{Input: 100_000, Output: 10_000})
	return r
}

const golden = `# HELP forgejo_claude_jobs_total Jobs finished, by command and outcome.
# TYPE forgejo_claude_jobs_total counter
forgejo_claude_jobs_total{command="ask",outcome="budget"} 1
forgejo_claude_jobs_total{command="review",outcome="completed"} 2
# HELP forgejo_claude_dropped_total Requests dropped at intake, by reason.
# TYPE forgejo_claude_dropped_total counter
forgejo_claude_dropped_total{reason="daily_budget"} 1
forgejo_claude_dropped_total{reason="rate_limited"} 2
# HELP forgejo_claude_tokens_total Claude tokens used by finished jobs, by model and kind.
# TYPE forgejo_claude_tokens_total counter
forgejo_claude_tokens_total{model="claude-fable-5-1",kind="cache_read"} 0
forgejo_claude_tokens_total{model="claude-fable-5-1",kind="cache_write"} 0
forgejo_claude_tokens_total{model="claude-fable-5-1",kind="input"} 100000
forgejo_claude_tokens_total{model="claude-fable-5-1",kind="output"} 10000
forgejo_claude_tokens_total{model="claude-opus-5-5",kind="cache_read"} 2500000
forgejo_claude_tokens_total{model="claude-opus-5-5",kind="cache_write"} 400000
forgejo_claude_tokens_total{model="claude-opus-5-5",kind="input"} 500000
forgejo_claude_tokens_total{model="claude-opus-5-5",kind="output"} 100000
# HELP forgejo_claude_cache_hit_ratio Share of prompt tokens read from the prompt cache since the process started.
# TYPE forgejo_claude_cache_hit_ratio gauge
forgejo_claude_cache_hit_ratio 0.7142857142857143
# HELP forgejo_claude_container_seconds_total Estimated code execution container time of finished jobs in seconds: the observed wall time of the turns that used a container, before the 5-minute billing minimum.
# TYPE forgejo_claude_container_seconds_total counter
forgejo_claude_container_seconds_total 3600
# HELP forgejo_claude_cost_usd_total Estimated cost of finished jobs in US dollars, by model; container time is model="container".
# TYPE forgejo_claude_cost_usd_total counter
forgejo_claude_cost_usd_total{model="claude-fable-5-1"} 1.5
forgejo_claude_cost_usd_total{model="claude-opus-5-5"} 6.5
forgejo_claude_cost_usd_total{model="container"} 0.05
# HELP forgejo_claude_budget_spent_today_usd Estimated spend of the current UTC day in US dollars, counted turn by turn.
# TYPE forgejo_claude_budget_spent_today_usd gauge
forgejo_claude_budget_spent_today_usd 12.5
# HELP forgejo_claude_queue_depth Jobs waiting in the queue.
# TYPE forgejo_claude_queue_depth gauge
forgejo_claude_queue_depth 3
# HELP forgejo_claude_jobs_in_flight Jobs being run by a worker.
# TYPE forgejo_claude_jobs_in_flight gauge
forgejo_claude_jobs_in_flight 2
`

func TestGoldenExposition(t *testing.T) {
	r := New(gauges(12.5, 3, 2))
	r.RecordJob("review", "completed", review())
	r.RecordDrop("rate_limited")
	r.RecordJob("ask", "budget", ask())
	r.RecordDrop("daily_budget")
	r.RecordJob("review", "completed", review())
	r.RecordDrop("rate_limited")
	got := r.exposition()
	if got != golden {
		t.Fatalf("exposition =\n%s\nwant\n%s", got, golden)
	}
	parse(t, got)
	if again := r.exposition(); again != got {
		t.Fatal("exposition is not deterministic")
	}
}

func TestEmptyExposition(t *testing.T) {
	got := New(gauges(0, 0, 0)).exposition()
	samples := parse(t, got)
	want := map[string]float64{
		"forgejo_claude_cache_hit_ratio":         0,
		"forgejo_claude_container_seconds_total": 0,
		"forgejo_claude_budget_spent_today_usd":  0,
		"forgejo_claude_queue_depth":             0,
		"forgejo_claude_jobs_in_flight":          0,
	}
	if len(samples) != len(want) {
		t.Fatalf("samples = %+v, want only the unlabelled ones", samples)
	}
	for _, s := range samples {
		if v, ok := want[s.name]; !ok || v != s.value {
			t.Fatalf("sample %+v", s)
		}
	}
	if strings.Count(got, "# TYPE ") != 9 {
		t.Fatalf("exposition =\n%s\nwant every family declared", got)
	}
}

func TestLabelValuesAreEscaped(t *testing.T) {
	odd := "claude-\"odd\"\\model\nnext"
	var u usage.Report
	u.AddTokens(odd, usage.Tokens{Input: 7})
	r := New(gauges(0, 0, 0))
	r.RecordJob("ask", "failed", u)
	got := r.exposition()
	if !strings.Contains(got, `forgejo_claude_tokens_total{model="claude-\"odd\"\\model\nnext",kind="input"} 7`+"\n") {
		t.Fatalf("exposition =\n%s", got)
	}
	found := false
	for _, s := range parse(t, got) {
		if s.name == "forgejo_claude_tokens_total" && s.labels["kind"] == "input" {
			found = s.labels["model"] == odd
		}
	}
	if !found {
		t.Fatal("the escaped model does not parse back to itself")
	}
}

func TestCacheHitRatioCountsEveryModel(t *testing.T) {
	r := New(gauges(0, 0, 0))
	var u usage.Report
	u.AddTokens("claude-opus-5-5", usage.Tokens{Input: 100, CacheRead: 300})
	u.AddTokens("claude-opus-4-8", usage.Tokens{CacheWrite: 100, Output: 1_000})
	r.RecordJob("ask", "completed", u)
	if got := r.cacheHitRatio(); got != 0.6 {
		t.Fatalf("ratio = %v, want 300 cached of 500 prompt tokens", got)
	}
}

func TestConcurrentRecording(t *testing.T) {
	r := New(gauges(1, 1, 1))
	var wg sync.WaitGroup
	scrapes := make([]string, 8)
	for i := range scrapes {
		wg.Go(func() {
			for range 50 {
				r.RecordJob("review", "completed", review())
				r.RecordDrop("queue_full")
				scrapes[i] = r.exposition()
			}
		})
	}
	wg.Wait()
	for _, scrape := range scrapes {
		parse(t, scrape)
	}
	for _, s := range parse(t, r.exposition()) {
		if s.name == "forgejo_claude_jobs_total" && s.value != 400 {
			t.Fatalf("jobs = %v, want 400", s.value)
		}
	}
}

func TestServeHTTP(t *testing.T) {
	r := New(gauges(2.25, 0, 1))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body, _ := io.ReadAll(rec.Body)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/plain; version=0.0.4; charset=utf-8" {
		t.Fatalf("status %d, content type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if !strings.Contains(string(body), "\nforgejo_claude_budget_spent_today_usd 2.25\n") {
		t.Fatalf("body =\n%s", body)
	}
	parse(t, string(body))
}
