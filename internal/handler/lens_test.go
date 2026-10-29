package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/agent"
	"git.opengrind.org/open-grind/claude-bot/internal/claudetest"
	"git.opengrind.org/open-grind/claude-bot/internal/command"
	"git.opengrind.org/open-grind/claude-bot/internal/config"
	"git.opengrind.org/open-grind/claude-bot/internal/job"
	"git.opengrind.org/open-grind/claude-bot/internal/prompt"
	"git.opengrind.org/open-grind/claude-bot/internal/queue"
	"git.opengrind.org/open-grind/claude-bot/internal/review"
	"git.opengrind.org/open-grind/claude-bot/internal/usage"
)

const (
	synthesisUnit       = "synthesis"
	lensSynthesisMarker = synthesisTask + "multi-lens pull request review"
	correctnessFinding  = `{"severity":"high","file":"internal/greet/greet.go","line":7,"end_line":9,"comment":"An empty name now returns \"Hello, \"; keep the ` + "`world`" + ` default."}`
	correctnessReport   = `{"findings":[` + correctnessFinding + `]}`
	securityReport      = `{"findings":[]}`
	conventionsReport   = `{"findings":[{"severity":"low","file":"internal/greet/greet.go","line":4,"end_line":4,"comment":"Remove comment"}]}`
	testsReport         = `{"findings":[{"severity":"medium","file":"internal/greet/greet_test.go","line":20,"end_line":20,"comment":"Add the empty-name case to the table."}],"unverified":["go test: no Go toolchain"]}`
)

var lensItem = map[string]string{"correctness": "Bugs", "security": "Security vulnerabilities", "conventions": "Overengineering", "tests": "tests that would pass without the change"}

func unitOf(text []byte) string {
	if bytes.Contains(text, []byte(lensSynthesisMarker)) {
		return synthesisUnit
	}
	lens := claudetest.LensMarker.FindSubmatch(text)
	if lens == nil {
		return ""
	}
	if shard := claudetest.ShardMarker.FindSubmatch(text); shard != nil {
		return string(shard[1]) + "/" + string(lens[1])
	}
	return string(lens[1])
}

func isUnit(unit string) func(agent.Request) bool {
	return func(req agent.Request) bool {
		return unitOf([]byte(req.System+req.Prompt)) == unit
	}
}

type lensScript struct {
	units     map[string][]claudetest.Reply
	synthesis []claudetest.Reply
	hold      func(ctx context.Context, unit string, index int)

	mu   sync.Mutex
	seen map[string]int
}

func (s *lensScript) respond(ctx context.Context, r claudetest.Request) claudetest.Reply {
	unit := unitOf(r.Body)
	s.mu.Lock()
	if s.seen == nil {
		s.seen = map[string]int{}
	}
	index := s.seen[unit]
	s.seen[unit]++
	s.mu.Unlock()
	if s.hold != nil {
		s.hold(ctx, unit, index)
	}
	replies := s.units[unit]
	if unit == synthesisUnit {
		replies = s.synthesis
	}
	if index >= len(replies) {
		return claudetest.Unscripted()
	}
	return replies[index]
}

func lensTurns(unit, report string) []claudetest.Reply {
	id := strings.ReplaceAll(unit, "/", "_")
	container := "container_" + id
	return []claudetest.Reply{
		claudetest.SSE(claudetest.Message("msg_"+id+"_1", model, claudetest.Usage{Input: 1000, Output: 100, CacheWrite: 2000}).
			ServerToolUse("srvtoolu_"+id, "grep -rn Hello repo/internal").
			BashResult("srvtoolu_"+id, "repo/internal/greet/greet.go:7:x\n").
			ToolUse("toolu_"+id, "report_progress", `{"step":"Checking the `+id+` items"}`).
			Container(container).
			Stop("tool_use")),
		claudetest.SSE(claudetest.Message("msg_"+id+"_2", model, claudetest.Usage{Input: 200, Output: 300, CacheRead: 3000}).
			Text(report).
			Container(container).
			Stop("end_turn")),
	}
}

func oneShardUnits() map[string][]claudetest.Reply {
	return map[string][]claudetest.Reply{
		"correctness": lensTurns("correctness", correctnessReport),
		"security":    lensTurns("security", securityReport),
		"conventions": lensTurns("conventions", conventionsReport),
		"tests":       lensTurns("tests", testsReport),
	}
}

func lensFixture(t *testing.T, sc *lensScript, maxShards, parallel int) shardedFixture {
	t.Helper()
	settings := config.Default().Review
	settings.ShardLines, settings.MaxShards, settings.Parallel = 100, maxShards, parallel
	return newFixture(t, sc.respond, settings)
}

func oneShardFixture(t *testing.T, sc *lensScript) shardedFixture {
	t.Helper()
	fx := lensFixture(t, sc, 3, 6)
	fx.forge.files, fx.forge.diff = nil, ""
	return fx
}

type unitRequest struct {
	unit  string
	index int
	body  map[string]any
}

func (fx shardedFixture) unitRequests(t *testing.T) []unitRequest {
	t.Helper()
	var out []unitRequest
	seen := map[string]int{}
	for _, r := range fx.srv.Requests() {
		unit := unitOf(r.Body)
		out = append(out, unitRequest{unit: unit, index: seen[unit], body: r.JSON(t)})
		seen[unit]++
	}
	return out
}

func syntheses(requests []unitRequest) []unitRequest {
	var out []unitRequest
	for _, r := range requests {
		if r.unit == synthesisUnit {
			out = append(out, r)
		}
	}
	return out
}

func logged(logs string, fragments ...string) bool {
	for line := range strings.Lines(logs) {
		if !slices.ContainsFunc(fragments, func(f string) bool { return !strings.Contains(line, f) }) {
			return true
		}
	}
	return false
}

func reportLabels(reports []prompt.ShardReport) []string {
	labels := make([]string, len(reports))
	for i, r := range reports {
		labels[i] = fmt.Sprintf("%d %s %s %s %s", r.Shard, r.Label, r.Lens, r.Status, r.Error)
	}
	return labels
}

func checkUnitRequests(t *testing.T, requests []unitRequest, tail func(unit string) string) map[string]bool {
	t.Helper()
	lenses := review.Plan{Lenses: review.Lenses()}
	system := systemBlock(t, rendered(t)(prompt.ShardSystem(prompt.Sandbox{Memory: memoryArchive}, lenses)))
	var prefix string
	units := map[string]bool{}
	for _, r := range requests {
		if r.unit == synthesisUnit || r.index > 0 {
			continue
		}
		units[r.unit] = true
		lens := r.unit[strings.LastIndex(r.unit, "/")+1:]
		content := firstContent(t, r.body)
		if got := uploadsIn(t, r.body); !slices.Equal(got, sandboxFiles) {
			t.Fatalf("%s uploads = %q, want %q", r.unit, got, sandboxFiles)
		}
		if _, ok := r.body["container"]; ok {
			t.Fatalf("%s first request names a container: %v", r.unit, r.body["container"])
		}
		shared := claudetest.Encode(t, content[len(sandboxFiles)])
		if prefix == "" {
			prefix = shared
		}
		if shared != prefix || !strings.Contains(shared, `"cache_control":{"type":"ephemeral"}`) || !strings.Contains(shared, "one per lens (correctness, security, conventions, tests)") {
			t.Fatalf("%s shared context = %s, want the same cached block for every reviewer", r.unit, shared)
		}
		if got := claudetest.Encode(t, r.body["system"]); got != system {
			t.Fatalf("%s system = %s, want the one shard system prompt for every reviewer", r.unit, got)
		}
		block := content[len(sandboxFiles)+1].(map[string]any)
		text := block["text"].(string)
		if _, cached := block["cache_control"]; cached || !strings.HasPrefix(text, tail(r.unit)+"\nYour lens: "+lens+". Check each file of your shard for these per-file items only: ") {
			t.Fatalf("%s request ends with %s, want its own uncached assignment", r.unit, claudetest.Encode(t, block))
		}
		for other, item := range lensItem {
			if strings.Contains(text, item) != (other == lens) {
				t.Errorf("%s request mentions %q = %v:\n%s", r.unit, item, other == lens, text)
			}
		}
		if strings.Contains(text, "do step 3") != (lens == "correctness") || strings.Contains(text, "skip step 3") == (lens == "correctness") {
			t.Errorf("%s request gets the earlier inline comments = %v:\n%s", r.unit, strings.Contains(text, "do step 3"), text)
		}
	}
	return units
}

func TestLensReviewOfOneShard(t *testing.T) {
	fx := oneShardFixture(t, &lensScript{units: oneShardUnits(), synthesis: synthesisAnswering("container_correctness", reviewJSON)})
	result, err := fx.review(t)
	if err != nil {
		t.Fatal(err)
	}
	if result.Review == nil || !reflect.DeepEqual(*result.Review, reviewPosted) || result.Body != reviewEverything {
		t.Fatalf("review = %+v\nbody =\n%s", result.Review, result.Body)
	}
	footer := regexp.MustCompile(`^<sub>claude-opus-5-5 · 36,900 input · 2,300 output · 18,000 cached · container ~\d+s · 4 reviewers</sub>$`)
	if cost := fmt.Sprintf("%.2f", result.Spent.Cost().USD); !footer.MatchString(result.Footer) || cost != "0.15" {
		t.Fatalf("footer = %q, cost $%s, want four reviewers and the synthesis summed, without a shard count", result.Footer, cost)
	}

	requests := fx.unitRequests(t)
	if len(requests) != 10 {
		t.Fatalf("requests = %d, want 2 per reviewer and 2 for the synthesis", len(requests))
	}
	units := checkUnitRequests(t, requests, func(string) string {
		return "Your shard: the whole pull request, every changed file listed above.\n"
	})
	if want := map[string]bool{"correctness": true, "security": true, "conventions": true, "tests": true}; !reflect.DeepEqual(units, want) {
		t.Fatalf("reviewers = %v, want one per lens", units)
	}
	synthesis := syntheses(requests)
	if len(synthesis) != 2 || synthesis[0].index != 0 || requests[8].unit != synthesisUnit {
		t.Fatalf("the synthesis must run after every reviewer: %d synthesis requests, request 8 is %q", len(synthesis), requests[8].unit)
	}
	if got := claudetest.Encode(t, synthesis[0].body["container"]); got != `"container_correctness"` || !slices.Equal(uploadsIn(t, synthesis[0].body), sandboxFiles) {
		t.Fatalf("synthesis container = %s, uploads = %q, want the first reviewer's container with fresh copies", got, uploadsIn(t, synthesis[0].body))
	}
	if got, want := claudetest.Encode(t, synthesis[0].body["system"]), systemBlock(t, rendered(t)(prompt.SynthesisSystem(prompt.Sandbox{Memory: memoryArchive, BaseUnmoved: true}, review.Plan{Lenses: review.Lenses()}))); got != want {
		t.Fatalf("synthesis system = %s", got)
	}
	text := promptText(t, synthesis[0].body)
	reports := shardReports(t, text)
	want := []string{"1 internal/greet correctness reported ", "1 internal/greet security reported ", "1 internal/greet conventions reported ", "1 internal/greet tests reported "}
	if got := reportLabels(reports); !slices.Equal(got, want) {
		t.Fatalf("synthesis reports = %q, want %q", got, want)
	}
	if f := reports[0].Findings; len(f) != 1 || f[0].Line != 7 || f[0].EndLine != 9 || len(reports[1].Findings) != 0 || reports[3].Unverified[0] != "go test: no Go toolchain" {
		t.Fatalf("synthesis reports = %+v", reports)
	}
	if !strings.Contains(text, "\n- tests: Tests, and tests that would pass without the change or never reach the changed code\n") {
		t.Fatalf("synthesis request does not list the lenses:\n%s", text)
	}
	checkSteps(t, fx.forge, "Queued", "Reading thread", "Fetching archive", "Uploading 2 files (1.5 KB)",
		"Correctness review", "Security review", "Conventions review", "Tests review", "Synthesizing")
	for _, lens := range review.Lenses() {
		if !logged(fx.logs.String(), `"msg":"shard reported"`, `"shard":"1/1","lens":"`+string(lens)+`"`) {
			t.Errorf("no report logged for the %s reviewer", lens)
		}
	}
}

func TestLensReviewOfManyShards(t *testing.T) {
	units := map[string][]claudetest.Reply{}
	for _, shard := range []string{"1", "2"} {
		for _, lens := range review.Lenses() {
			unit := shard + "/" + string(lens)
			units[unit] = lensTurns(unit, shardThree)
		}
	}
	units["1/correctness"] = lensTurns("1/correctness", shardOne)
	units["2/security"] = lensTurns("2/security", shardTwo)
	gone := claudetest.Error(http.StatusNotFound, "not_found_error", "Container container_1_correctness not found")
	sc := &lensScript{units: units, synthesis: append([]claudetest.Reply{gone}, synthesisTurns("container_fresh")...)}
	fx := lensFixture(t, sc, 2, 3)
	var arrivals atomic.Int32
	var stalled atomic.Bool
	sc.hold = func(_ context.Context, unit string, index int) {
		if unit == synthesisUnit || unit == "1/correctness" && index == 0 || arrivals.Add(1) > 3 {
			return
		}
		if !claudetest.Eventually(func() bool { return arrivals.Load() >= 3 }) {
			stalled.Store(true)
		}
	}
	result, err := fx.review(t)
	if err != nil {
		t.Fatal(err)
	}
	checkFinal(t, result)
	if stalled.Load() {
		t.Fatal("three reviewers never ran at once")
	}
	if got := fx.srv.MaxInFlight(); got != 3 {
		t.Fatalf("max concurrent requests = %d, want review.parallel 3", got)
	}
	if !strings.HasSuffix(result.Footer, " · 2 shards · 8 reviewers</sub>") {
		t.Fatalf("footer = %q", result.Footer)
	}

	requests := fx.unitRequests(t)
	if len(requests) != 19 {
		t.Fatalf("requests = %d, want 2 per reviewer and 3 for the synthesis", len(requests))
	}
	headers := map[string]string{
		"1": "Your shard: shard 1 of 2 (\"cmd/app +1 dir\"). Its files:\n- \"cmd/app/main.go\"\n- \"web/app.ts\"\n",
		"2": "Your shard: shard 2 of 2 (\"internal/api\"). Its files:\n- \"internal/api/handler.go\"\n",
	}
	seen := checkUnitRequests(t, requests, func(unit string) string {
		shard, _, _ := strings.Cut(unit, "/")
		return headers[shard]
	})
	if len(seen) != 8 || !seen["2/tests"] || seen["3/tests"] {
		t.Fatalf("reviewers = %v, want 2 shards (max_shards) x 4 lenses", seen)
	}
	synthesis := syntheses(requests)
	if len(synthesis) != 3 || claudetest.Encode(t, synthesis[0].body["container"]) != `"container_1_correctness"` || synthesis[1].body["container"] != nil || claudetest.Encode(t, synthesis[2].body["container"]) != `"container_fresh"` {
		t.Fatalf("synthesis requests = %d, want the gone container of the first reviewer, then a fresh one", len(synthesis))
	}
	reports := shardReports(t, promptText(t, synthesis[1].body))
	var got []string
	for _, r := range reports {
		got = append(got, fmt.Sprintf("%d %s %s %d", r.Shard, r.Label, r.Lens, len(r.Findings)))
	}
	want := []string{
		"1 cmd/app +1 dir correctness 1", "1 cmd/app +1 dir security 0", "1 cmd/app +1 dir conventions 0", "1 cmd/app +1 dir tests 0",
		"2 internal/api correctness 0", "2 internal/api security 1", "2 internal/api conventions 0", "2 internal/api tests 0",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("synthesis reports = %q, want %q", got, want)
	}
	var steps []string
	for _, shard := range []string{"1/2: cmd/app +1 dir", "2/2: internal/api"} {
		for _, lens := range []string{"Correctness", "Security", "Conventions", "Tests"} {
			steps = append(steps, lens+" review of shard "+shard)
		}
	}
	checkSteps(t, fx.forge, slices.Concat([]string{"Queued", "Reading thread", "Fetching archive", "Uploading 2 files (1.5 KB)"}, steps, []string{"Synthesizing"})...)
}

func TestLensReviewReportsFailedReviewersWithTheirLens(t *testing.T) {
	units := oneShardUnits()
	units["security"] = []claudetest.Reply{failure("prompt is too long")}
	fx := oneShardFixture(t, &lensScript{units: units, synthesis: synthesisAnswering("container_correctness", reviewJSON)})
	fx.deps.Claude = panicking{Claude: fx.deps.Claude, when: isUnit("tests")}
	result, err := fx.review(t)
	if err != nil {
		t.Fatal(err)
	}
	if result.Review == nil || !reflect.DeepEqual(*result.Review, reviewPosted) {
		t.Fatalf("review = %+v", result.Review)
	}
	synthesis := syntheses(fx.unitRequests(t))
	want := []string{
		"1 internal/greet correctness reported ",
		"1 internal/greet security failed claude turn 1: 400 invalid_request_error: prompt is too long",
		"1 internal/greet conventions reported ",
		"1 internal/greet tests failed internal error",
	}
	if got := reportLabels(shardReports(t, promptText(t, synthesis[0].body))); !slices.Equal(got, want) {
		t.Fatalf("synthesis reports = %q, want %q", got, want)
	}
	final := fx.forge.edits[len(fx.forge.edits)-1]
	for _, want := range []string{"\n- [x] Correctness review · ", "\n- [ ] Security review · failed · ", "\n- [x] Conventions review · ", "\n- [ ] Tests review · failed · ", "\n- [x] Synthesizing · "} {
		if !strings.Contains(final, want) {
			t.Errorf("progress lacks %q:\n%s", want, final)
		}
	}
	logs := fx.logs.String()
	if !logged(logs, `"msg":"shard panicked"`, `"shard":"1/1","lens":"tests"`) || !logged(logs, `"msg":"shard failed"`, `"shard":"1/1","lens":"security"`) {
		t.Fatalf("logs =\n%s\nwant the failed and the panicked reviewer logged with their lens", logs)
	}
}

func TestLensReviewWithoutSynthesisPostsEveryReviewersFindings(t *testing.T) {
	units := oneShardUnits()
	units["security"] = []claudetest.Reply{proseIn("msg_security", "container_security", "internal/greet/greet.go takes no untrusted input.")}
	units["conventions"] = lensTurns("conventions", strings.Replace(conventionsReport, `"findings":[`, `"findings":[`+correctnessFinding+`,`, 1))
	units["tests"] = []claudetest.Reply{failure("tests broke")}
	fx := oneShardFixture(t, &lensScript{units: units, synthesis: []claudetest.Reply{failure("prompt is too long")}})
	result, err := fx.review(t)
	if err != nil {
		t.Fatalf("a failed synthesis must not fail the job: %v", err)
	}
	want := "Not re-verified: the synthesis failed (claude turn 1: 400 invalid_request_error: prompt is too long), so these are the reviewers' findings as reported.\n\n" +
		"- [internal/greet/greet.go:7-9](" + greetSource + "greet.go#L7-L9): An empty name now returns \"Hello, \"; keep the `world` default.\n" +
		"- [internal/greet/greet.go:4](" + greetSource + "greet.go#L4): Remove comment\n" +
		"- Couldn't verify: the tests review produced no usable report: claude turn 1: 400 invalid_request_error: tests broke\n\n" +
		"### Raw output of the security review\n\ninternal/greet/greet.go takes no untrusted input."
	if result.Body != want || result.Review != nil {
		t.Fatalf("body =\n%s\nwant\n%s", result.Body, want)
	}
	if !strings.HasSuffix(result.Footer, " · 4 reviewers</sub>") {
		t.Fatalf("footer = %q", result.Footer)
	}
}

func TestLensReviewWithoutSynthesisClaimsNothingOverAnUnfinishedReviewer(t *testing.T) {
	const failed = "Not re-verified: the synthesis failed (claude turn 1: 400 invalid_request_error: prompt is too long), so these are the reviewers' findings as reported.\n\n"
	tests := []struct {
		name     string
		security []claudetest.Reply
		want     string
	}{
		{"answered in prose", []claudetest.Reply{proseIn("msg_security", "container_security", "internal/greet/greet.go logs the API token at line 7.")},
			failed + "### Raw output of the security review\n\ninternal/greet/greet.go logs the API token at line 7."},
		{"failed", []claudetest.Reply{failure("security broke")},
			failed + "- Couldn't verify: the security review produced no usable report: claude turn 1: 400 invalid_request_error: security broke"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			units := map[string][]claudetest.Reply{"security": tt.security}
			for _, lens := range []string{"correctness", "conventions", "tests"} {
				units[lens] = lensTurns(lens, `{"findings":[]}`)
			}
			fx := oneShardFixture(t, &lensScript{units: units, synthesis: []claudetest.Reply{failure("prompt is too long")}})
			result, err := fx.review(t)
			if err != nil {
				t.Fatalf("a failed synthesis must not fail the job: %v", err)
			}
			if result.Body != tt.want || strings.Contains(result.Body, "No issues found.") || result.Review != nil {
				t.Fatalf("body =\n%s\nwant\n%s", result.Body, tt.want)
			}
		})
	}
}

func TestLensReviewFailsWhenEveryReviewerFails(t *testing.T) {
	units := map[string][]claudetest.Reply{}
	for _, lens := range review.Lenses() {
		units[string(lens)] = []claudetest.Reply{failure(string(lens) + " broke")}
	}
	fx := oneShardFixture(t, &lensScript{units: units})
	_, err := fx.review(t)
	if err == nil || !strings.HasPrefix(err.Error(), "every reviewer failed; the correctness review: claude turn 1: POST ") || !strings.Contains(err.Error(), `"message":"correctness broke"`) {
		t.Fatalf("err = %v, want the correctness reviewer's error", err)
	}
	if len(syntheses(fx.unitRequests(t))) != 0 {
		t.Fatal("synthesis ran without any report")
	}
	if final := fx.forge.edits[len(fx.forge.edits)-1]; strings.Count(final, " · failed · ") != 4 {
		t.Fatalf("progress =\n%s", final)
	}
}

func TestLensReviewKeepsFindingsWhenTheJobStops(t *testing.T) {
	reports := map[string]string{"1/correctness": shardOne, "2/security": strings.Replace(shardTwo, `"unverified":[]`, `"unverified":["go vet: toolchain too old"]`, 1)}
	findings := tokenFinding + flagFinding + "- Couldn't verify: go vet: toolchain too old"
	tests := []struct {
		name     string
		holds    func(agent.Request) bool
		spends   bool
		shutdown bool
		reason   string
		missed   string
		line     string
		outcome  string
	}{
		{"timeout during the synthesis", isSynthesis, false, false, "the synthesis was interrupted (timed out after 30m)", "",
			"\n- [ ] Synthesizing · 30m\n</details>", "review timeout"},
		{"shutdown during the synthesis", isSynthesis, false, true, "the synthesis was interrupted (bot is restarting)", "",
			"\n- [ ] Synthesizing · 1m\n</details>", "review shutdown"},
		{"timeout during the last reviewer", isUnit("2/tests"), false, false, "the synthesis never ran (timed out after 30m)", "; the tests review of shard 2/2 (internal/api) was interrupted before it reported",
			"\n- [ ] Tests review of shard 2/2: internal/api · 30m\n</details>", "review timeout"},
		{"job budget during the last reviewer", isUnit("2/tests"), true, false, "the synthesis never ran (job budget of $15.00 reached)", "; the tests review of shard 2/2 (internal/api) was interrupted before it reported",
			"\n- [ ] Tests review of shard 2/2: internal/api · 1m 20s\n</details>", "review budget"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := pullForge()
				f.files = threeDirectories()
				ws := pullWorkspace()
				var turns atomic.Int64
				claude := &fakeClaude{run: func(ctx context.Context, req agent.Request) (agent.Result, error) {
					switch {
					case tt.holds(req) && tt.spends:
						return agent.Result{}, turnsUntilStopped(ctx, req, 1, &turns)
					case tt.holds(req):
						<-ctx.Done()
						return agent.Result{}, fmt.Errorf("claude turn 1: %w", ctx.Err())
					}
					spend(req, model, dollars(1))
					unit := unitOf([]byte(req.Prompt))
					report, ok := reports[unit]
					if !ok {
						report = shardThree
					}
					return agent.Result{Passages: []agent.Passage{{Text: report}}, Container: "container_" + unit}, nil
				}}
				d := deps(f, claude, ws)
				d.Review = config.Default().Review
				d.Review.ShardLines, d.Review.MaxShards = 100, 2
				logs := &claudetest.SyncBuffer{}
				d.Logger = slog.New(slog.NewJSONHandler(logs, nil))
				j := commandJob(command.Review, "review", true)
				ctx, cancel := context.WithCancelCause(context.Background())
				defer cancel(nil)
				if tt.shutdown {
					go func() {
						time.Sleep(time.Minute)
						cancel(queue.ErrShutdown)
					}()
				}
				recorded := &outcomes{}
				opts := job.Options{Forge: f, Uploads: ws, Handlers: job.Handlers{command.Review: Review(d)}, Budget: usage.NewBudget(15, 150, time.Now), Metrics: recorded, Timeout: 30 * time.Minute, Logger: d.Logger}
				job.NewRunner(opts, j, startTracker(t, f, j, 3*time.Second)).Run(ctx)
				if got := recorded.list(); !slices.Equal(got, []string{tt.outcome}) {
					t.Fatalf("outcomes = %q, want [%q]", got, tt.outcome)
				}
				want := "@maint\n\nNot re-verified: " + tt.reason + ", so these are the reviewers' findings as reported.\n\n" + findings + tt.missed
				if len(f.posted) != 2 || f.posted[1] != want || len(f.reviewed) != 0 {
					t.Fatalf("comments = %d, result =\n%s\nwant\n%s", len(f.posted), f.posted[len(f.posted)-1], want)
				}
				final := f.edits[len(f.edits)-1]
				if !strings.HasPrefix(final, "✅ Completed in ") || !strings.Contains(final, tt.line) || !strings.HasSuffix(final, " · 2 shards · 8 reviewers</sub>") {
					t.Fatalf("progress =\n%s\nwant %q and the reviewer count", final, tt.line)
				}
				if got := logs.String(); !strings.Contains(got, `"msg":"review interrupted; posting the shard findings unverified"`) {
					t.Fatalf("logs =\n%s\nwant the interruption logged", got)
				}
			})
		})
	}
}

func (c *fakeClaude) units() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	units := make([]string, len(c.requests))
	for i, req := range c.requests {
		units[i] = unitOf([]byte(req.System + req.Prompt))
	}
	return units
}

func TestLaterReviewersStartOnceTheFirstCanShareItsCache(t *testing.T) {
	tests := []struct {
		name   string
		signal func(agent.Request)
	}{
		{"its first response begins", func(req agent.Request) { req.OnStart() }},
		{"its first turn fails before any response", func(req agent.Request) {
			req.OnTurn(agent.Turn{Number: 1, Attempt: 1, Err: errors.New("529 overloaded_error")})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				begin, finish := make(chan struct{}), make(chan struct{})
				claude := &fakeClaude{run: func(ctx context.Context, req agent.Request) (agent.Result, error) {
					unit := unitOf([]byte(req.System + req.Prompt))
					if unit == "correctness" {
						<-begin
						tt.signal(req)
						<-finish
					}
					spend(req, model, dollars(0.1))
					text := shardThree
					if unit == synthesisUnit {
						text = reviewJSON
					}
					return agent.Result{Passages: []agent.Passage{{Text: text}}, Container: "container_" + unit}, nil
				}}
				f := pullForge()
				d := deps(f, claude, pullWorkspace())
				d.Review = config.Default().Review
				j := commandJob(command.Review, "review", true)
				tracker := startTracker(t, f, j, time.Hour)
				done := make(chan error, 1)
				go func() {
					_, err := Review(d)(context.Background(), j, tracker, unlimited())
					done <- err
				}()
				synctest.Wait()
				if got := claude.units(); !slices.Equal(got, []string{"correctness"}) {
					t.Fatalf("reviewers started = %q, want only the first until it can share the cached prefix", got)
				}
				close(begin)
				synctest.Wait()
				started := claude.units()
				slices.Sort(started[1:])
				if !slices.Equal(started, []string{"correctness", "conventions", "security", "tests"}) {
					t.Fatalf("reviewers started = %q, want the other three alongside the still running first", started)
				}
				close(finish)
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				if err := tracker.Complete(context.Background(), ""); err != nil {
					t.Fatal(err)
				}
				if got := claude.units(); len(got) != 5 || got[4] != synthesisUnit {
					t.Fatalf("requests = %q, want the synthesis after the four reviewers", got)
				}
			})
		})
	}
}

func TestReviewersShareThePullRequestListings(t *testing.T) {
	claude := &fakeClaude{run: func(ctx context.Context, req agent.Request) (agent.Result, error) {
		if _, err := tool(t, req, "get_pr_meta").Run(ctx, json.RawMessage(`{}`)); err != nil {
			return agent.Result{}, err
		}
		text := shardThree
		if unitOf([]byte(req.System+req.Prompt)) == synthesisUnit {
			text = reviewJSON
		}
		return agent.Result{Passages: []agent.Passage{{Text: text}}}, nil
	}}
	f := pullForge()
	d := deps(f, claude, pullWorkspace())
	d.Review = config.Default().Review
	if _, err := execute(t, f, Review(d), commandJob(command.Review, "review", true)); err != nil {
		t.Fatal(err)
	}
	if calls := len(claude.requests); calls != 5 || f.listings != 1 || f.commitListings != 1 || f.pullGets != 1+calls {
		t.Fatalf("%d get_pr_meta calls made %d file listings, %d commit listings and %d pull request reads, want one listing of each and a live read per call", calls, f.listings, f.commitListings, f.pullGets)
	}
}

func TestReviewersWaitingForTheFirstStopWithTheJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		claude := &fakeClaude{run: func(ctx context.Context, req agent.Request) (agent.Result, error) {
			<-ctx.Done()
			return agent.Result{}, fmt.Errorf("claude turn 1: %w", ctx.Err())
		}}
		f := pullForge()
		d := deps(f, claude, pullWorkspace())
		d.Review = config.Default().Review
		j := commandJob(command.Review, "review", true)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		tracker := startTracker(t, f, j, time.Hour)
		_, err := Review(d)(ctx, j, tracker, unlimited())
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want the job's deadline", err)
		}
		if err := tracker.Complete(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
		if got := claude.units(); !slices.Equal(got, []string{"correctness"}) {
			t.Fatalf("reviewers started = %q, want the queued ones never started", got)
		}
	})
}
