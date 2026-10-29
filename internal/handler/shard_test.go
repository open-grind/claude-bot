package handler

import (
	"bufio"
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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/agent"
	"git.opengrind.org/open-grind/claude-bot/internal/claudetest"
	"git.opengrind.org/open-grind/claude-bot/internal/command"
	"git.opengrind.org/open-grind/claude-bot/internal/config"
	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
	"git.opengrind.org/open-grind/claude-bot/internal/job"
	"git.opengrind.org/open-grind/claude-bot/internal/prompt"
	"git.opengrind.org/open-grind/claude-bot/internal/queue"
	"git.opengrind.org/open-grind/claude-bot/internal/review"
	"git.opengrind.org/open-grind/claude-bot/internal/usage"
	"git.opengrind.org/open-grind/claude-bot/internal/workspace"
)

const (
	baseArchive     = "forgejo-claude-job1-base.tar.gz"
	model           = "claude-opus-5-5"
	synthesisTask   = "## Task: synthesize a "
	synthesisMarker = synthesisTask + "sharded pull request review"
	commitURL       = "http://localhost:3300/owner1/pub/src/commit/604c7d08/"
)

var runningShard = regexp.MustCompile(`(?m)^- \[ \] \*\*Shard \d/3: .*\*\* ⏳$`)

func threeDirectoriesDiff() string {
	return addedLines("cmd/app/main.go", 1, 100) + addedLines("internal/api/handler.go", 1, 100) + addedLines("web/app.ts", 1, 100)
}

func threeDirectories() []forgejo.ChangedFile {
	return []forgejo.ChangedFile{
		{Filename: "cmd/app/main.go", Status: "changed", Additions: 80, Deletions: 20},
		{Filename: "internal/api/handler.go", Status: "added", Additions: 100},
		{Filename: "web/app.ts", Status: "changed", Additions: 60, Deletions: 40},
	}
}

const (
	shardOne     = `{"findings":[{"severity":"high","file":"cmd/app/main.go","line":14,"end_line":14,"comment":"` + "`--dry-run`" + ` is parsed but never read; pass ` + "`*dryRun`" + ` to ` + "`run`" + `."}],"unverified":["go vet: toolchain too old"]}`
	shardTwo     = `{"findings":[{"severity":"critical","file":"internal/api/handler.go","line":30,"end_line":30,"comment":"Logs the API token on every request; drop the log line."}],"unverified":[]}`
	shardThree   = `{"findings":[]}`
	finalJSON    = `{"requests":["Fold the fixup! commit 2c40ac9bd8 into the commit it amends."],"findings":[{"severity":"critical","file":"internal/api/handler.go","line":30,"end_line":30,"comment":"Logs the API token on every request; drop the log line."}],"unverified":["go vet: toolchain too old"]}`
	tokenFinding = "- [internal/api/handler.go:30](" + commitURL + "internal/api/handler.go#L30): Logs the API token on every request; drop the log line.\n"
	flagFinding  = "- [cmd/app/main.go:14](" + commitURL + "cmd/app/main.go#L14): `--dry-run` is parsed but never read; pass `*dryRun` to `run`.\n"
	finalBody    = tokenFinding +
		"- Fold the fixup! commit 2c40ac9bd8 into the commit it amends.\n- Couldn't verify: go vet: toolchain too old"
)

var finalReview = forgejo.NewReview{
	CommitID: "604c7d08",
	Body:     "- Fold the fixup! commit 2c40ac9bd8 into the commit it amends.\n- Couldn't verify: go vet: toolchain too old",
	Comments: []forgejo.LineComment{{Path: "internal/api/handler.go", Line: 30, Body: "Logs the API token on every request; drop the log line."}},
}

func checkFinal(t *testing.T, result reply) {
	t.Helper()
	if result.Body != finalBody || result.Review == nil || !reflect.DeepEqual(*result.Review, finalReview) {
		t.Fatalf("body =\n%s\nreview = %+v\nwant\n%s\n%+v", result.Body, result.Review, finalBody, finalReview)
	}
}

type exchange struct {
	shard     int
	synthesis bool
	index     int
}

type script struct {
	shards    map[int][]claudetest.Reply
	synthesis []claudetest.Reply
	hold      func(ctx context.Context, ex exchange)

	mu   sync.Mutex
	seen map[int]int
}

func (s *script) respond(ctx context.Context, r claudetest.Request) claudetest.Reply {
	ex := classify(r.Body)
	s.mu.Lock()
	if s.seen == nil {
		s.seen = map[int]int{}
	}
	ex.index = s.seen[ex.shard]
	s.seen[ex.shard]++
	s.mu.Unlock()
	if s.hold != nil {
		s.hold(ctx, ex)
	}
	replies := s.shards[ex.shard]
	if ex.synthesis {
		replies = s.synthesis
	}
	if ex.index >= len(replies) {
		return claudetest.Unscripted()
	}
	return replies[ex.index]
}

func classify(body []byte) exchange {
	if bytes.Contains(body, []byte(synthesisMarker)) {
		return exchange{synthesis: true}
	}
	m := claudetest.ShardMarker.FindSubmatch(body)
	if m == nil {
		return exchange{}
	}
	n, _ := strconv.Atoi(string(m[1]))
	return exchange{shard: n}
}

func shardTurns(n int, label, report string) []claudetest.Reply {
	container := "container_shard_" + strconv.Itoa(n)
	return []claudetest.Reply{
		claudetest.SSE(claudetest.Message("msg_s"+strconv.Itoa(n)+"_1", model, claudetest.Usage{Input: 1000, Output: 100, CacheWrite: 2000}).
			ServerToolUse("srvtoolu_s"+strconv.Itoa(n), "grep -rn . repo/"+label).
			BashResult("srvtoolu_s"+strconv.Itoa(n), "repo/"+label+"/x:1:x\n").
			ToolUse("toolu_s"+strconv.Itoa(n), "report_progress", `{"step":"Checking `+label+`"}`).
			Container(container).
			Stop("tool_use")),
		claudetest.SSE(claudetest.Message("msg_s"+strconv.Itoa(n)+"_2", model, claudetest.Usage{Input: 200, Output: 300, CacheRead: 3000}).
			Text(report).
			Container(container).
			Stop("end_turn")),
	}
}

func synthesisTurns(container string) []claudetest.Reply {
	return synthesisAnswering(container, finalJSON)
}

func synthesisAnswering(container, report string) []claudetest.Reply {
	return []claudetest.Reply{
		claudetest.SSE(claudetest.Message("msg_syn_1", model, claudetest.Usage{Input: 5000, Output: 200, CacheWrite: 1000}).
			ServerToolUse("srvtoolu_syn", "sed -n 25,35p repo/internal/api/handler.go").
			BashResult("srvtoolu_syn", "\tlog.Printf(\"token=%s\", token)\n").
			ToolUse("toolu_syn", "report_progress", `{"step":"Re-verifying findings"}`).
			Container(container).
			Stop("tool_use")),
		claudetest.SSE(claudetest.Message("msg_syn_2", model, claudetest.Usage{Input: 100, Output: 500, CacheRead: 6000}).
			Text(report).
			Container(container).
			Stop("end_turn")),
	}
}

func failure(message string) claudetest.Reply {
	return claudetest.Error(http.StatusBadRequest, "invalid_request_error", message)
}

type shardedFixture struct {
	forge    *fakeForge
	srv      *claudetest.Server
	deps     Deps
	logs     *claudetest.SyncBuffer
	interval time.Duration
}

func newSharded(t *testing.T, sc *script, parallel int) shardedFixture {
	t.Helper()
	return newFixture(t, sc.respond, config.Review{ShardLines: 100, MaxShards: 6, Parallel: parallel})
}

func newFixture(t *testing.T, respond claudetest.Responder, settings config.Review) shardedFixture {
	t.Helper()
	f := pullForge()
	f.files = threeDirectories()
	f.diff = threeDirectoriesDiff()
	srv := claudetest.NewResponder(t, respond)
	logs := &claudetest.SyncBuffer{}
	d := Deps{
		Forge:     f,
		Claude:    agent.New(agent.NewClient(srv.URL, "sk-ant-test"), agent.Config{Model: model, Effort: "xhigh", MaxTokens: 64000, MaxTurns: 10}),
		Workspace: memoryWorkspace(),
		Memory:    fstest.MapFS{},
		Review:    settings,
		Bot:       "claude-bot",
		Logger:    slog.New(slog.NewJSONHandler(logs, nil)),
	}
	return shardedFixture{forge: f, srv: srv, deps: d, logs: logs, interval: time.Hour}
}

func (fx shardedFixture) review(t *testing.T) (reply, error) {
	t.Helper()
	return executeEvery(context.Background(), t, fx.forge, Review(fx.deps), commandJob(command.Review, "review", true), fx.interval)
}

type sent struct {
	exchange
	body map[string]any
}

func (fx shardedFixture) requests(t *testing.T) []sent {
	t.Helper()
	var out []sent
	seen := map[int]int{}
	for _, r := range fx.srv.Requests() {
		ex := classify(r.Body)
		ex.index = seen[ex.shard]
		seen[ex.shard]++
		out = append(out, sent{exchange: ex, body: r.JSON(t)})
	}
	return out
}

func firstContent(t *testing.T, body map[string]any) []any {
	t.Helper()
	return claudetest.Path(t, body, "messages", 0, "content").([]any)
}

func promptText(t *testing.T, body map[string]any) string {
	t.Helper()
	for _, block := range firstContent(t, body) {
		if claudetest.Path(t, block, "type") == "text" {
			return claudetest.Path(t, block, "text").(string)
		}
	}
	t.Fatal("first message has no text block")
	return ""
}

func uploadsIn(t *testing.T, body map[string]any) []string {
	t.Helper()
	var ids []string
	for _, block := range firstContent(t, body) {
		if claudetest.Path(t, block, "type") == "container_upload" {
			ids = append(ids, claudetest.Path(t, block, "file_id").(string))
		}
	}
	return ids
}

type loggedTurn struct {
	Msg       string `json:"msg"`
	Shard     string `json:"shard"`
	Phase     string `json:"phase"`
	Container string `json:"container"`
}

func turnContainers(t *testing.T, logs string) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	scanner := bufio.NewScanner(strings.NewReader(logs))
	for scanner.Scan() {
		var line loggedTurn
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			t.Fatal(err)
		}
		if line.Msg == "claude turn" {
			key := line.Shard + line.Phase
			out[key] = append(out[key], line.Container)
		}
	}
	return out
}

func (f *fakeForge) everEdited(match func(string) bool) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(f.edits, match)
}

func TestShardedReview(t *testing.T) {
	sc := &script{
		shards: map[int][]claudetest.Reply{
			1: shardTurns(1, "cmd/app", shardOne),
			2: shardTurns(2, "internal/api", shardTwo),
			3: shardTurns(3, "web", shardThree),
		},
		synthesis: synthesisTurns("container_shard_1"),
	}
	fx := newSharded(t, sc, 2)
	fx.interval = 10 * time.Millisecond
	var arrivals atomic.Int32
	var alone, overlapped, synthesisLine atomic.Bool
	sc.hold = func(_ context.Context, ex exchange) {
		if ex.synthesis && ex.index == 1 {
			synthesisLine.Store(claudetest.Eventually(func() bool {
				return fx.forge.everEdited(func(body string) bool {
					return strings.HasSuffix(body, "\n- [ ] **Synthesizing · Re-verifying findings** ⏳") && strings.Count(body, "\n- [x] Shard ") == 3
				})
			}))
		}
		if !ex.synthesis && ex.shard == 1 && ex.index == 0 {
			time.Sleep(50 * time.Millisecond)
			alone.Store(len(fx.srv.Requests()) == 1)
			return
		}
		overlapping := ex.shard == 1 && ex.index == 1 || ex.shard == 2 && ex.index == 0
		if ex.synthesis || !overlapping {
			return
		}
		arrivals.Add(1)
		overlapped.Store(claudetest.Eventually(func() bool {
			return arrivals.Load() == 2 && fx.forge.everEdited(func(body string) bool { return len(runningShard.FindAllString(body, -1)) == 2 })
		}))
	}
	result, err := fx.review(t)
	if err != nil {
		t.Fatal(err)
	}
	checkFinal(t, result)
	if !alone.Load() {
		t.Fatal("another shard started before the first shard's first response began, so it could not read the cached prefix")
	}
	footer := regexp.MustCompile(`^<sub>claude-opus-5-5 · 30,700 input · 1,900 output · 15,000 cached · container ~\d+s · 3 shards</sub>$`)
	if cost := fmt.Sprintf("%.2f", result.Spent.Cost().USD); !footer.MatchString(result.Footer) || cost != "0.12" {
		t.Fatalf("footer = %q, cost $%s, want summed tokens, 3 shards and three containers billed at their 5-minute minimum", result.Footer, cost)
	}
	if !overlapped.Load() {
		t.Fatal("the progress comment never showed two shards running at once")
	}
	if !synthesisLine.Load() {
		t.Fatal("the synthesis's report_progress step never showed on its own line")
	}
	if got := fx.srv.MaxInFlight(); got != 2 {
		t.Fatalf("max concurrent requests = %d, want review.parallel 2", got)
	}

	requests := fx.requests(t)
	if len(requests) != 8 {
		t.Fatalf("requests = %d, want 2 per shard and 2 for the synthesis", len(requests))
	}
	var prefix string
	for _, r := range requests {
		switch {
		case r.synthesis:
			continue
		case r.index == 0:
			if _, ok := r.body["container"]; ok {
				t.Fatalf("shard %d first request names a container: %v", r.shard, r.body["container"])
			}
			if got := uploadsIn(t, r.body); !slices.Equal(got, sandboxFiles) {
				t.Fatalf("shard %d uploads = %q, want %q", r.shard, got, sandboxFiles)
			}
			content := firstContent(t, r.body)
			shared := claudetest.Encode(t, content[len(sandboxFiles)])
			if prefix == "" {
				prefix = shared
			}
			if shared != prefix || !strings.Contains(shared, `"cache_control":{"type":"ephemeral"}`) || !strings.Contains(shared, `\"web/app.ts\" (changed, +60 -40): shard 3`) || !strings.Contains(claudetest.Path(t, content[len(sandboxFiles)], "text").(string), memoryListing) {
				t.Fatalf("shard %d shared context = %s, want the same cached block, listing the memory, for every shard", r.shard, shared)
			}
			if mine := claudetest.Path(t, content[len(sandboxFiles)+1], "text").(string); !strings.HasPrefix(mine, "Your shard: shard "+strconv.Itoa(r.shard)+" of 3") {
				t.Fatalf("shard %d prompt = %s", r.shard, mine)
			}
			if system := claudetest.Encode(t, r.body["system"]); system != systemBlock(t, rendered(t)(prompt.ShardSystem(prompt.Sandbox{Memory: memoryArchive}, review.Plan{}))) {
				t.Fatalf("shard %d system = %s", r.shard, system)
			}
		default:
			if got, want := claudetest.Encode(t, r.body["container"]), `"container_shard_`+strconv.Itoa(r.shard)+`"`; got != want {
				t.Fatalf("shard %d follow-up container = %s, want its own %s", r.shard, got, want)
			}
		}
	}
	synthesis := requests[6]
	if !synthesis.synthesis || !requests[7].synthesis {
		t.Fatalf("the synthesis must run after every shard: %+v", requests)
	}
	if got := claudetest.Encode(t, synthesis.body["container"]); got != `"container_shard_1"` {
		t.Fatalf("synthesis container = %s, want shard 1's", got)
	}
	if got := uploadsIn(t, synthesis.body); !slices.Equal(got, sandboxFiles) {
		t.Fatalf("synthesis uploads = %q, want the files and the memory attached again so the reused container gets fresh copies", got)
	}
	text := promptText(t, synthesis.body)
	for _, want := range []string{
		memoryListing,
		`{"shard":1,"label":"cmd/app","status":"reported","findings":[{"severity":"high","file":"cmd/app/main.go","line":14,"end_line":14,"comment":"` + "`--dry-run`" + ` is parsed`,
		`{"shard":2,"label":"internal/api","status":"reported","findings":[{"severity":"critical"`,
		`{"shard":3,"label":"web","status":"reported"}`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("synthesis request lacks %s:\n%s", want, text)
		}
	}
	if got, want := claudetest.Encode(t, synthesis.body["system"]), systemBlock(t, rendered(t)(prompt.SynthesisSystem(prompt.Sandbox{Memory: memoryArchive, BaseUnmoved: true}, review.Plan{}))); got != want {
		t.Errorf("synthesis system = %s, want the synthesis prompt for a sandbox with memory", got)
	}

	containers := turnContainers(t, fx.logs.String())
	for key, want := range map[string]string{"1/3": "container_shard_1", "2/3": "container_shard_2", "3/3": "container_shard_3", "synthesis": "container_shard_1"} {
		if got := containers[key]; !slices.Equal(got, []string{want, want}) {
			t.Errorf("logged containers for %s = %q, want %s twice", key, got, want)
		}
	}
	checkSteps(t, fx.forge, "Queued", "Reading thread", "Fetching archive", "Uploading 2 files (1.5 KB)",
		"Shard 1/3: cmd/app", "Shard 2/3: internal/api", "Shard 3/3: web", "Synthesizing")
	if final := fx.forge.edits[len(fx.forge.edits)-1]; !strings.HasSuffix(final, "\n- [x] Synthesizing · 0s\n</details>\n\n"+result.Footer) {
		t.Fatalf("progress =\n%s\nwant the synthesis as the last line with its duration", final)
	}
}

func TestShardedReviewSurvivesFailedShards(t *testing.T) {
	recorded := recordedTurns(t, "container_shard_3")
	sc := &script{
		shards: map[int][]claudetest.Reply{
			1: {failure("prompt is too long")},
			2: shardTurns(2, "internal/api", shardTwo),
			3: recorded,
		},
		synthesis: synthesisTurns("container_shard_2"),
	}
	fx := newSharded(t, sc, 4)
	result, err := fx.review(t)
	if err != nil {
		t.Fatal(err)
	}
	checkFinal(t, result)
	requests := fx.requests(t)
	synthesis := requests[slices.IndexFunc(requests, func(r sent) bool { return r.synthesis })]
	if got := claudetest.Encode(t, synthesis.body["container"]); got != `"container_shard_2"` {
		t.Fatalf("synthesis container = %s, want the first shard that reported", got)
	}
	reports := shardReports(t, promptText(t, synthesis.body))
	if len(reports) != 3 {
		t.Fatalf("reports = %+v", reports)
	}
	if r := reports[0]; r.Status != prompt.ShardFailed || r.Label != "cmd/app" || r.Error != "claude turn 1: 400 invalid_request_error: prompt is too long" || r.Findings != nil {
		t.Fatalf("failed shard report = %+v", r)
	}
	if r := reports[1]; r.Status != prompt.ShardReported || len(r.Findings) != 1 {
		t.Fatalf("reported shard = %+v", r)
	}
	if r := reports[2]; r.Status != prompt.ShardUnparsed || !strings.HasPrefix(r.Output, `{"files":[{"path":"/files/input/`) || r.Error != "no review JSON object with findings in the output" {
		t.Fatalf("unparsed shard report = %+v", r)
	}
	final := fx.forge.edits[len(fx.forge.edits)-1]
	for _, want := range []string{"\n- [ ] Shard 1/3: cmd/app · failed · ", "\n- [x] Shard 2/3: internal/api · ", "\n- [ ] Shard 3/3: web · failed · ", "\n- [x] Synthesizing · "} {
		if !strings.Contains(final, want) {
			t.Errorf("progress lacks %q:\n%s", want, final)
		}
	}
	if strings.Contains(final, "Probed sandbox") {
		t.Fatalf("a shard's report_progress became a global step:\n%s", final)
	}
}

type panicking struct {
	Claude
	when func(agent.Request) bool
}

func (c panicking) Run(ctx context.Context, req agent.Request) (agent.Result, error) {
	if c.when(req) {
		var turns []agent.Turn
		req.OnTurn(turns[1])
	}
	return c.Claude.Run(ctx, req)
}

func TestShardPanicFailsOnlyThatShard(t *testing.T) {
	sc := &script{
		shards: map[int][]claudetest.Reply{
			2: shardTurns(2, "internal/api", shardTwo),
			3: shardTurns(3, "web", shardThree),
		},
		synthesis: synthesisTurns("container_shard_2"),
	}
	fx := newSharded(t, sc, 4)
	fx.deps.Claude = panicking{Claude: fx.deps.Claude, when: isShard(1)}
	result, err := fx.review(t)
	if err != nil {
		t.Fatal(err)
	}
	checkFinal(t, result)
	requests := fx.requests(t)
	synthesis := requests[slices.IndexFunc(requests, func(r sent) bool { return r.synthesis })]
	if r := shardReports(t, promptText(t, synthesis.body))[0]; r.Status != prompt.ShardFailed || r.Label != "cmd/app" || r.Error != "internal error" {
		t.Fatalf("panicked shard report = %+v", r)
	}
	if final := fx.forge.edits[len(fx.forge.edits)-1]; !strings.Contains(final, "\n- [ ] Shard 1/3: cmd/app · failed · ") {
		t.Fatalf("progress =\n%s\nwant the panicked shard marked failed", final)
	}
	var panicked string
	for line := range strings.Lines(fx.logs.String()) {
		if strings.Contains(line, `"msg":"shard panicked"`) {
			panicked = line
		}
	}
	for _, want := range []string{`"level":"ERROR"`, `"shard":"1/3"`, `"panic":"runtime error: index out of range [1] with length 0"`, `"stack":"goroutine `, "shard_test.go"} {
		if !strings.Contains(panicked, want) {
			t.Fatalf("panic log = %q, want %q", panicked, want)
		}
	}
}

func recordedTurns(t *testing.T, container string) []claudetest.Reply {
	t.Helper()
	var replies []claudetest.Reply
	for _, message := range claudetest.Recorded(t, "recorded_code_execution.sse") {
		replies = append(replies, claudetest.SSE(strings.ReplaceAll(message, "container_01MCZVQjoNFbVrYaEHobLyPu", container)))
	}
	return replies
}

func shardReports(t *testing.T, text string) []prompt.ShardReport {
	t.Helper()
	_, rest, _ := strings.Cut(text, "<shard_reports>\n")
	lines, _, _ := strings.Cut(rest, "</shard_reports>")
	var out []prompt.ShardReport
	for line := range strings.Lines(lines) {
		var r prompt.ShardReport
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("shard report line %q: %v", line, err)
		}
		out = append(out, r)
	}
	return out
}

func TestShardedReviewFailsWhenEveryShardFails(t *testing.T) {
	sc := &script{shards: map[int][]claudetest.Reply{
		1: {failure("first")},
		2: {failure("second")},
		3: {failure("third")},
	}}
	fx := newSharded(t, sc, 2)
	_, err := fx.review(t)
	if err == nil || !strings.HasPrefix(err.Error(), "every shard failed; shard 1/3 (cmd/app): claude turn 1: POST ") || !strings.Contains(err.Error(), `"message":"first"`) {
		t.Fatalf("err = %v, want shard 1's error", err)
	}
	if slices.ContainsFunc(fx.requests(t), func(r sent) bool { return r.synthesis }) {
		t.Fatal("synthesis ran without any shard report")
	}
	final := fx.forge.edits[len(fx.forge.edits)-1]
	if strings.Count(final, " · failed · ") != 3 {
		t.Fatalf("progress =\n%s", final)
	}
}

func prose(id, text string) claudetest.Reply {
	return proseIn(id, "container_shard_1", text)
}

func proseIn(id, container, text string) claudetest.Reply {
	message := claudetest.Message(id, model, claudetest.Usage{Input: 10, Output: 5}).Text(text)
	if container != "" {
		message = message.Container(container)
	}
	return claudetest.SSE(message.Stop("end_turn"))
}

func TestShardedReviewWithoutSynthesis(t *testing.T) {
	tests := []struct {
		name   string
		web    claudetest.Reply
		reply  claudetest.Reply
		reason string
		tail   string
	}{
		{"error", failure("web shard broke"), failure("prompt is too long"), "claude turn 1: 400 invalid_request_error: prompt is too long",
			"- Couldn't verify: go vet: toolchain too old; shard 3/3 (web) produced no usable report: claude turn 1: 400 invalid_request_error: web shard broke"},
		{"no text", prose("msg_web", "The fetch wrapper drops errors (web/app.ts:12)."),
			claudetest.SSE(claudetest.Message("msg_syn", model, claudetest.Usage{Input: 10, Output: 5}).Container("container_shard_1").Stop("end_turn")),
			"claude returned no text",
			"- Couldn't verify: go vet: toolchain too old\n\n### Raw output of shard 3/3 (web)\n\nThe fetch wrapper drops errors (web/app.ts:12)."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sc := &script{
				shards: map[int][]claudetest.Reply{
					1: shardTurns(1, "cmd/app", shardOne),
					2: shardTurns(2, "internal/api", strings.Replace(shardTwo, `"unverified":[]`, `"unverified":["go vet: toolchain too old"]`, 1)),
					3: {tt.web},
				},
				synthesis: []claudetest.Reply{tt.reply},
			}
			fx := newSharded(t, sc, 3)
			result, err := fx.review(t)
			if err != nil {
				t.Fatalf("a failed synthesis must not fail the job: %v", err)
			}
			want := "Not re-verified: the synthesis failed (" + tt.reason + "), so these are the shards' findings as reported.\n\n" +
				tokenFinding + flagFinding + tt.tail
			if result.Body != want || result.Review != nil {
				t.Fatalf("body =\n%s\nwant\n%s", result.Body, want)
			}
			if !strings.HasSuffix(result.Footer, " · 3 shards</sub>") {
				t.Fatalf("footer = %q", result.Footer)
			}
		})
	}
}

func TestShardedReviewFallsBackOnUnparsableSynthesis(t *testing.T) {
	const text = "## Verdict\n\nNot ready: internal/api/handler.go:30 logs the token. The --dry-run finding is refuted: main.go:20 reads it."
	sc := &script{
		shards: map[int][]claudetest.Reply{
			1: shardTurns(1, "cmd/app", shardOne),
			2: shardTurns(2, "internal/api", shardTwo),
			3: shardTurns(3, "web", shardThree),
		},
		synthesis: []claudetest.Reply{prose("msg_syn", text)},
	}
	fx := newSharded(t, sc, 3)
	result, err := fx.review(t)
	if err != nil {
		t.Fatalf("an unparsable synthesis must not fail the job: %v", err)
	}
	want := "Not re-verified: the synthesis failed (unparsable output: no review JSON object with requests or findings in the output), so these are the shards' findings as reported.\n\n" +
		tokenFinding + flagFinding + "- Couldn't verify: go vet: toolchain too old\n\n" +
		"### Raw output of the synthesis\n\n" + text
	if result.Body != want || result.Review != nil {
		t.Fatalf("body =\n%s\nwant the unverified shard findings and the raw synthesis output:\n%s", result.Body, want)
	}
	if !strings.Contains(fx.logs.String(), `"msg":"synthesis failed; posting the shard findings unverified"`) {
		t.Fatal("synthesis parse failure not logged")
	}
}

func TestShardedReviewFallsBackOnUnparsableSynthesisOfCleanShards(t *testing.T) {
	const (
		text   = "Everything checks out."
		failed = "Not re-verified: the synthesis failed (unparsable output: no review JSON object with requests or findings in the output)"
		raw    = "### Raw output of the synthesis\n\n" + text
	)
	tests := []struct {
		name string
		web  []claudetest.Reply
		want string
	}{
		{"every shard reported", shardTurns(3, "web", shardThree), failed + "; the shards reported no findings.\n\n" + raw},
		{"a shard could not run a check", shardTurns(3, "web", `{"findings":[],"unverified":["npm test: no node_modules"]}`),
			failed + "; the shards reported no findings.\n\n- Couldn't verify: npm test: no node_modules\n\n" + raw},
		{"a shard answered in prose", []claudetest.Reply{prose("msg_web", "The fetch wrapper drops errors (web/app.ts:12).")},
			failed + ", so these are the shards' findings as reported.\n\n### Raw output of shard 3/3 (web)\n\nThe fetch wrapper drops errors (web/app.ts:12).\n\n" + raw},
		{"a shard failed", []claudetest.Reply{failure("web shard broke")},
			failed + ", so these are the shards' findings as reported.\n\n- Couldn't verify: shard 3/3 (web) produced no usable report: claude turn 1: 400 invalid_request_error: web shard broke\n\n" + raw},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sc := &script{
				shards: map[int][]claudetest.Reply{
					1: shardTurns(1, "cmd/app", shardThree),
					2: shardTurns(2, "internal/api", shardThree),
					3: tt.web,
				},
				synthesis: []claudetest.Reply{prose("msg_syn", text)},
			}
			fx := newSharded(t, sc, 3)
			result, err := fx.review(t)
			if err != nil {
				t.Fatal(err)
			}
			if result.Body != tt.want || strings.Contains(result.Body, "No issues found.") {
				t.Fatalf("body =\n%s\nwant\n%s", result.Body, tt.want)
			}
		})
	}
}

func TestShardedReviewNotesFilesPastTheListingLimit(t *testing.T) {
	sc := &script{
		shards: map[int][]claudetest.Reply{
			1: shardTurns(1, "cmd/app", shardOne),
			2: shardTurns(2, "internal/api", shardTwo),
			3: shardTurns(3, "web", shardThree),
		},
		synthesis: synthesisTurns("container_shard_1"),
	}
	fx := newSharded(t, sc, 3)
	fx.forge.changedFiles = 3005
	result, err := fx.review(t)
	if err != nil {
		t.Fatal(err)
	}
	note := "\n\nNote: only the first 3 of the 3005 changed files were split into shards; no shard reviewed the other 3002."
	if result.Body != finalBody+note || result.Review.Body != finalReview.Body+note {
		t.Fatalf("body =\n%s\nreview body =\n%s\nwant both with the note", result.Body, result.Review.Body)
	}
	for _, r := range fx.requests(t) {
		if r.index == 0 && !strings.Contains(claudetest.Encode(t, r.body["messages"]), "The bot split the first 3 of the pull request's 3005 changed files (the other 3002 are past the bot's file listing limit and in no shard) into 3 shards") {
			t.Fatalf("shard %d request does not say which files no shard covers", r.shard)
		}
	}
}

func TestSynthesisRetriesInFreshContainer(t *testing.T) {
	sc := &script{
		shards: map[int][]claudetest.Reply{
			1: shardTurns(1, "cmd/app", shardOne),
			2: shardTurns(2, "internal/api", shardTwo),
			3: shardTurns(3, "web", shardThree),
		},
		synthesis: append([]claudetest.Reply{claudetest.Error(http.StatusNotFound, "not_found_error", "Container container_shard_1 not found")}, synthesisTurns("container_fresh")...),
	}
	fx := newSharded(t, sc, 3)
	result, err := fx.review(t)
	if err != nil {
		t.Fatal(err)
	}
	checkFinal(t, result)
	var synthesis []sent
	for _, r := range fx.requests(t) {
		if r.synthesis {
			synthesis = append(synthesis, r)
		}
	}
	if len(synthesis) != 3 {
		t.Fatalf("synthesis requests = %d, want the failed one, the fresh one and its follow-up", len(synthesis))
	}
	if got := claudetest.Encode(t, synthesis[0].body["container"]); got != `"container_shard_1"` || !slices.Equal(uploadsIn(t, synthesis[0].body), sandboxFiles) {
		t.Fatalf("first synthesis request container = %s, uploads = %q", got, uploadsIn(t, synthesis[0].body))
	}
	if _, ok := synthesis[1].body["container"]; ok {
		t.Fatalf("retry names a container: %v", synthesis[1].body["container"])
	}
	if got := uploadsIn(t, synthesis[1].body); !slices.Equal(got, sandboxFiles) {
		t.Fatalf("retry uploads = %q, want the files attached to the fresh container", got)
	}
	if got := claudetest.Encode(t, synthesis[2].body["container"]); got != `"container_fresh"` {
		t.Fatalf("retry follow-up container = %s", got)
	}
	if !strings.Contains(fx.logs.String(), `"msg":"shard container is gone; synthesizing in a fresh container"`) {
		t.Fatal("retry not logged")
	}
}

func TestOnlyTheSynthesisGetsTheBaseArchive(t *testing.T) {
	sc := &script{
		shards: map[int][]claudetest.Reply{
			1: shardTurns(1, "cmd/app", shardOne),
			2: shardTurns(2, "internal/api", shardTwo),
			3: shardTurns(3, "web", shardThree),
		},
		synthesis: append([]claudetest.Reply{claudetest.Error(http.StatusNotFound, "not_found_error", "Container container_shard_1 not found")}, synthesisTurns("container_fresh")...),
	}
	fx := newSharded(t, sc, 3)
	fx.forge.mergeBase = "6e9df4db"
	ws := memoryWorkspace()
	ws.ws.Files = append(ws.ws.Files, workspace.File{ID: "file_base", Name: baseArchive, Kind: workspace.Base})
	fx.deps.Workspace = ws
	result, err := fx.review(t)
	if err != nil {
		t.Fatal(err)
	}
	checkFinal(t, result)
	withBase := append(slices.Clone(sandboxFiles), "file_base")
	baseListing := "- " + baseArchive + ": the base branch \"main\" at its current head f8e7f868; the pull request's merge base is 6e9df4db\n"
	synthesisSystem := systemBlock(t, rendered(t)(prompt.SynthesisSystem(prompt.Sandbox{Memory: memoryArchive, Base: baseArchive}, review.Plan{})))
	var syntheses int
	for _, r := range fx.requests(t) {
		switch {
		case r.synthesis && r.index < 2:
			syntheses++
			if got := uploadsIn(t, r.body); !slices.Equal(got, withBase) {
				t.Fatalf("synthesis request %d uploads = %q, want %q", r.index, got, withBase)
			}
			if !strings.Contains(promptText(t, r.body), baseListing) || claudetest.Encode(t, r.body["system"]) != synthesisSystem {
				t.Fatalf("synthesis request %d does not describe the base archive", r.index)
			}
		case !r.synthesis && r.index == 0:
			if got := uploadsIn(t, r.body); !slices.Equal(got, sandboxFiles) {
				t.Fatalf("shard %d uploads = %q, want no base archive", r.shard, got)
			}
			if text := claudetest.Encode(t, r.body["messages"]); strings.Contains(text, "base.tar.gz") || strings.Contains(text, "base branch") {
				t.Fatalf("shard %d request mentions the base branch archive it does not get", r.shard)
			}
		}
	}
	if syntheses != 2 {
		t.Fatalf("synthesis requests with uploads = %d, want the first one and its fresh-container retry", syntheses)
	}
}

func TestShardedReviewStopsOnCancellation(t *testing.T) {
	var aborted atomic.Int32
	sc := &script{shards: map[int][]claudetest.Reply{1: shardTurns(1, "cmd/app", shardOne)}, hold: func(ctx context.Context, ex exchange) {
		if ex.shard == 1 && ex.index == 0 {
			return
		}
		<-ctx.Done()
		aborted.Add(1)
	}}
	fx := newSharded(t, sc, 2)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := executeContext(ctx, t, fx.forge, Review(fx.deps), commandJob(command.Review, "review", true))
		done <- err
	}()
	if !claudetest.Eventually(func() bool { return len(fx.srv.Requests()) == 3 }) {
		t.Fatalf("requests = %d, want shard 1's second turn and shard 2 in flight", len(fx.srv.Requests()))
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want the cancellation", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cancellation did not stop the shards")
	}
	if !claudetest.Eventually(func() bool { return aborted.Load() == 2 }) {
		t.Fatalf("aborted requests = %d, want both in-flight shards", aborted.Load())
	}
	if got := len(fx.srv.Requests()); got != 3 || slices.ContainsFunc(fx.requests(t), func(r sent) bool { return r.shard == 3 }) {
		t.Fatalf("requests = %d, want the queued shard never started", got)
	}
	final := fx.forge.edits[len(fx.forge.edits)-1]
	if strings.Contains(final, "failed") || strings.Contains(final, "Shard 3/3") || strings.Count(final, "Shard ") != 2 {
		t.Fatalf("progress =\n%s\nwant the interrupted shards left open for the tracker and the queued shard never begun", final)
	}
}

func TestAcquireAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for range 64 {
		slots := make(chan struct{}, 1)
		if err := acquire(ctx, slots); !errors.Is(err, context.Canceled) || len(slots) != 0 {
			t.Fatalf("acquire with a free slot after cancellation = %v, %d slots taken", err, len(slots))
		}
	}
}

func TestSmallPullReviewsInOneConversation(t *testing.T) {
	sc := &script{}
	fx := newSharded(t, sc, 2)
	fx.forge.files = []forgejo.ChangedFile{
		{Filename: "cmd/app/main.go", Status: "changed", Additions: 30},
		{Filename: "internal/api/handler.go", Status: "changed", Additions: 30},
		{Filename: "go.sum", Status: "changed", Additions: 9000},
	}
	sc.shards = map[int][]claudetest.Reply{0: {claudetest.SSE(claudetest.Message("msg_1", model, claudetest.Usage{Input: 1000, Output: 100}).
		Text(finalJSON).
		Container("container_solo").
		Stop("end_turn"))}}
	result, err := fx.review(t)
	if err != nil {
		t.Fatal(err)
	}
	if result.Body != finalBody || strings.Contains(result.Footer, "shard") {
		t.Fatalf("result = %+v", result)
	}
	requests := fx.requests(t)
	if len(requests) != 1 {
		t.Fatalf("requests = %d", len(requests))
	}
	content := firstContent(t, requests[0].body)
	if !slices.Equal(uploadsIn(t, requests[0].body), sandboxFiles) || !strings.Contains(promptText(t, requests[0].body), memoryListing) {
		t.Fatalf("solo review uploads = %q, want the memory attached and listed", uploadsIn(t, requests[0].body))
	}
	if len(content) != len(sandboxFiles)+1 || claudetest.Encode(t, requests[0].body["system"]) != systemBlock(t, rendered(t)(prompt.ReviewSystem(prompt.Sandbox{Memory: memoryArchive, BaseUnmoved: true}))) {
		t.Fatalf("solo review request = %s", claudetest.Encode(t, requests[0].body))
	}
	checkSteps(t, fx.forge, "Queued", "Reading thread", "Fetching archive", "Uploading 2 files (1.5 KB)", "Reviewing")
}

func TestShardedReviewSynthesizesUnparsedShards(t *testing.T) {
	tests := []struct {
		name      string
		shards    map[int][]claudetest.Reply
		container string
		statuses  []prompt.ShardStatus
	}{
		{"in the first answering shard's container", map[int][]claudetest.Reply{
			1: {failure("cmd shard broke")},
			2: {proseIn("msg_s2", "container_shard_2", "internal/api/handler.go:30 logs the token.")},
			3: {proseIn("msg_s3", "container_shard_3", "web/app.ts looks fine.")},
		}, "container_shard_2", []prompt.ShardStatus{prompt.ShardFailed, prompt.ShardUnparsed, prompt.ShardUnparsed}},
		{"in a fresh container when that shard named none", map[int][]claudetest.Reply{
			1: {proseIn("msg_s1", "", "cmd/app/main.go:14 never reads --dry-run.")},
			2: {proseIn("msg_s2", "container_shard_2", "internal/api/handler.go:30 logs the token.")},
			3: {proseIn("msg_s3", "container_shard_3", "web/app.ts looks fine.")},
		}, "", []prompt.ShardStatus{prompt.ShardUnparsed, prompt.ShardUnparsed, prompt.ShardUnparsed}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fx := newSharded(t, &script{shards: tt.shards, synthesis: synthesisTurns("container_syn")}, 3)
			result, err := fx.review(t)
			if err != nil {
				t.Fatalf("shards that answered without the JSON report must still reach the synthesis: %v", err)
			}
			if result.Body != finalBody {
				t.Fatalf("body =\n%s", result.Body)
			}
			requests := fx.requests(t)
			synthesis := requests[slices.IndexFunc(requests, func(r sent) bool { return r.synthesis })]
			container, named := synthesis.body["container"]
			if named != (tt.container != "") || named && claudetest.Encode(t, container) != `"`+tt.container+`"` || !slices.Equal(uploadsIn(t, synthesis.body), sandboxFiles) {
				t.Fatalf("synthesis container = %v, uploads = %q, want container %q with the uploads attached", container, uploadsIn(t, synthesis.body), tt.container)
			}
			reports := shardReports(t, promptText(t, synthesis.body))
			for i, want := range tt.statuses {
				if r := reports[i]; r.Status != want || (want == prompt.ShardUnparsed) != (r.Output != "") {
					t.Fatalf("shard %d report = %+v, want status %s", i+1, r, want)
				}
			}
		})
	}
}

func systemBlock(t *testing.T, text string) string {
	t.Helper()
	return claudetest.Encode(t, []any{map[string]any{"cache_control": map[string]any{"type": "ephemeral"}, "text": text, "type": "text"}})
}

func isSynthesis(req agent.Request) bool {
	return strings.Contains(req.System, synthesisTask)
}

func isShard(n int) func(agent.Request) bool {
	return func(req agent.Request) bool {
		return shardNumber(req) == n
	}
}

func shardNumber(req agent.Request) int {
	return classify([]byte(req.Prompt)).shard
}

func TestShardedReviewKeepsShardFindingsWhenTheJobStops(t *testing.T) {
	reports := map[int]string{1: shardOne, 2: strings.Replace(shardTwo, `"unverified":[]`, `"unverified":["go vet: toolchain too old"]`, 1), 3: shardThree}
	findings := tokenFinding + flagFinding + "- Couldn't verify: go vet: toolchain too old"
	tests := []struct {
		name        string
		holds       func(agent.Request) bool
		shutdown    bool
		reason      string
		missed      string
		lines       []string
		synthesized bool
		logged      string
		outcome     string
	}{
		{"timeout during the synthesis", isSynthesis, false, "the synthesis was interrupted (timed out after 30m)", "",
			[]string{"✅ Completed in 30m\n", "\n- [x] Shard 3/3: web · 0s\n- [ ] Synthesizing · 30m\n</details>"}, true, "was interrupted", "review timeout"},
		{"shutdown during the synthesis", isSynthesis, true, "the synthesis was interrupted (bot is restarting)", "",
			[]string{"✅ Completed in 1m\n", "\n- [ ] Synthesizing · 1m\n</details>"}, true, "was interrupted", "review shutdown"},
		{"timeout during the last shard", isShard(3), false, "the synthesis never ran (timed out after 30m)", "; shard 3/3 (web) was interrupted before it reported",
			[]string{"✅ Completed in 30m\n", "\n- [x] Shard 2/3: internal/api · 0s\n- [ ] Shard 3/3: web · 30m\n</details>"}, false, "never ran", "review timeout"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := pullForge()
				f.files = threeDirectories()
				ws := pullWorkspace()
				claude := &fakeClaude{run: func(ctx context.Context, req agent.Request) (agent.Result, error) {
					if tt.holds(req) {
						<-ctx.Done()
						return agent.Result{}, fmt.Errorf("claude turn 1: %w", ctx.Err())
					}
					n := shardNumber(req)
					return agent.Result{Passages: []agent.Passage{{Text: reports[n]}}, Container: "container_shard_" + strconv.Itoa(n)}, nil
				}}
				d := deps(f, claude, ws)
				d.Review = config.Review{ShardLines: 100, MaxShards: 6, Parallel: 3}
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

				want := "@maint\n\nNot re-verified: " + tt.reason + ", so these are the shards' findings as reported.\n\n" + findings + tt.missed
				if len(f.posted) != 2 || f.posted[1] != want || len(f.reviewed) != 0 {
					t.Fatalf("comments = %d, result =\n%s\nwant\n%s", len(f.posted), f.posted[len(f.posted)-1], want)
				}
				final := f.edits[len(f.edits)-1]
				for _, line := range tt.lines {
					if !strings.Contains(final, line) {
						t.Fatalf("progress =\n%s\nwant %q", final, line)
					}
				}
				if got := slices.ContainsFunc(claude.requests, isSynthesis); got != tt.synthesized {
					t.Fatalf("synthesis requested = %v, want %v", got, tt.synthesized)
				}
				if got := logs.String(); !strings.Contains(got, `"msg":"review interrupted; posting the shard findings unverified"`) || !strings.Contains(got, `"synthesis":"`+tt.logged+`"`) || strings.Contains(got, "synthesis failed") {
					t.Fatalf("logs =\n%s\nwant the interruption logged as such", got)
				}
			})
		})
	}
}
