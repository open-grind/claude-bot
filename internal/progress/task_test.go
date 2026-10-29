package progress

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func latest(t *testing.T, f *fakeForge) string {
	t.Helper()
	synctest.Wait()
	edits := f.recorded()
	if len(edits) == 0 {
		t.Fatal("no edits")
	}
	return edits[len(edits)-1].body
}

func checkLatest(t *testing.T, f *fakeForge, lines ...string) {
	t.Helper()
	want := "⏳ Working on `review` for @alice\n\n" + strings.Join(lines, "\n")
	if got := latest(t, f); got != want {
		t.Fatalf("progress =\n%s\nwant\n%s", got, want)
	}
}

func TestConcurrentTasks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		tr := start(t, f)
		tr.Phase("Uploading 2 files (1.5 KB)")
		synctest.Wait()
		time.Sleep(2 * time.Second)
		first := tr.Begin("Shard 1/3: cmd")
		synctest.Wait()
		second := tr.Begin("Shard 2/3: internal/api")
		checkLatest(t, f,
			"- [x] Queued",
			"- [x] Uploading 2 files (1.5 KB)",
			"- [ ] **Shard 1/3: cmd** ⏳",
			"- [ ] **Shard 2/3: internal/api** ⏳")

		second.Step("Checking tests")
		synctest.Wait()
		if got := current(latest(t, f)); got != "Shard 1/3: cmd" {
			t.Fatalf("a shard step went out inside the throttle window: %q", got)
		}
		time.Sleep(interval)
		checkLatest(t, f,
			"- [x] Queued",
			"- [x] Uploading 2 files (1.5 KB)",
			"- [ ] **Shard 1/3: cmd** ⏳",
			"- [ ] **Shard 2/3: internal/api · Checking tests** ⏳")

		time.Sleep(58 * time.Second)
		first.Done()
		synctest.Wait()
		third := tr.Begin("Shard 3/3: web")
		checkLatest(t, f,
			"- [x] Queued",
			"- [x] Uploading 2 files (1.5 KB)",
			"- [x] Shard 1/3: cmd · 1m 1s",
			"- [ ] **Shard 2/3: internal/api · Checking tests** ⏳",
			"- [ ] **Shard 3/3: web** ⏳")

		time.Sleep(45 * time.Second)
		third.Fail()
		synctest.Wait()
		time.Sleep(12 * time.Second)
		second.Done()
		synctest.Wait()
		tr.Phase("Synthesizing")
		checkLatest(t, f,
			"- [x] Queued",
			"- [x] Uploading 2 files (1.5 KB)",
			"- [x] Shard 1/3: cmd · 1m 1s",
			"- [x] Shard 2/3: internal/api · 1m 58s",
			"- [ ] Shard 3/3: web · failed · 45s",
			"- [ ] **Synthesizing** ⏳")

		time.Sleep(30 * time.Second)
		if err := tr.Complete(context.Background(), "<sub>3 shards</sub>"); err != nil {
			t.Fatal(err)
		}
		want := "✅ Completed in 2m 30s\n\n<details><summary>Log · 6 steps</summary>\n\n" +
			"- [x] Queued · 0s\n" +
			"- [x] Uploading 2 files (1.5 KB) · 2s\n" +
			"- [x] Shard 1/3: cmd · 1m 1s\n" +
			"- [x] Shard 2/3: internal/api · 1m 58s\n" +
			"- [ ] Shard 3/3: web · failed · 45s\n" +
			"- [x] Synthesizing · 30s\n" +
			"</details>\n\n<sub>3 shards</sub>"
		edits := f.recorded()
		if got := edits[len(edits)-1].body; got != want {
			t.Fatalf("final =\n%s\nwant\n%s", got, want)
		}
		wantTimes(t, edits, 0, 2*time.Second, 2*time.Second, 5*time.Second, 63*time.Second, 63*time.Second,
			108*time.Second, 120*time.Second, 120*time.Second, 150*time.Second)
	})
}

func TestTaskStepsAreCoalesced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		tr := start(t, f)
		a := tr.Begin("Shard 1/2: cmd")
		b := tr.Begin("Shard 2/2: web")
		synctest.Wait()
		before := len(f.recorded())
		for i := range 5 {
			a.Step(fmt.Sprintf("cmd step %d", i))
			b.Step(fmt.Sprintf("web step %d", i))
			time.Sleep(400 * time.Millisecond)
		}
		synctest.Wait()
		if got := len(f.recorded()); got != before {
			t.Fatalf("shard steps edited %d times inside the throttle window", got-before)
		}
		time.Sleep(time.Minute)
		edits := f.recorded()
		if len(edits) != before+1 {
			t.Fatalf("edits = %d, want one trailing edit after %d", len(edits), before)
		}
		last := edits[len(edits)-1]
		if last.at != interval || !strings.Contains(last.body, "**Shard 1/2: cmd · cmd step 4** ⏳") || !strings.Contains(last.body, "**Shard 2/2: web · web step 4** ⏳") {
			t.Fatalf("trailing edit at %v =\n%s", last.at, last.body)
		}
		_ = tr.Complete(context.Background(), "")
	})
}

func TestConcurrentTasksNeverGoBackwards(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		f.latency = 700 * time.Millisecond
		tr := start(t, f)
		tr.Phase("Uploading")
		var wg sync.WaitGroup
		for shard := range 4 {
			wg.Go(func() {
				task := tr.Begin(fmt.Sprintf("Shard %d/4: dir%d", shard+1, shard))
				for i := range 15 {
					task.Step(fmt.Sprintf("step %d", i))
					time.Sleep(time.Duration(300+shard*170) * time.Millisecond)
				}
				task.Done()
			})
		}
		wg.Wait()
		tr.Phase("Synthesizing")
		if err := tr.Complete(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
		edits := f.recorded()
		lines, done := 0, 0
		for i, e := range edits {
			l, d := stepTotal(t, e.body), strings.Count(e.body, "- [x] Shard ")
			if l < lines || d < done {
				t.Fatalf("edit %d has %d lines and %d finished shards after an edit with %d and %d", i, l, d, lines, done)
			}
			lines, done = l, d
		}
		final := edits[len(edits)-1].body
		if !strings.HasPrefix(final, "✅ Completed in ") || done != 4 || !strings.Contains(final, "<summary>Log · 7 steps</summary>") {
			t.Fatalf("final =\n%s", final)
		}
		if f.maxInFlight != 1 {
			t.Fatalf("max concurrent edits = %d, want 1", f.maxInFlight)
		}
	})
}

func TestFailureLeavesRunningTasksUnchecked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		tr := start(t, f)
		a := tr.Begin("Shard 1/2: cmd")
		tr.Begin("Shard 2/2: web")
		time.Sleep(4 * time.Second)
		a.Done()
		time.Sleep(6 * time.Second)
		if err := tr.Fail(context.Background(), "timed out after 30m", ""); err != nil {
			t.Fatal(err)
		}
		want := "❌ Failed: timed out after 30m\n\n<details><summary>Log · 3 steps</summary>\n\n" +
			"- [x] Queued · 0s\n- [x] Shard 1/2: cmd · 4s\n- [ ] Shard 2/2: web · 10s\n</details>"
		edits := f.recorded()
		if got := edits[len(edits)-1].body; got != want {
			t.Fatalf("final =\n%s\nwant\n%s", got, want)
		}
	})
}

func TestTasksAfterFinishAreIgnored(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		tr := start(t, f)
		running := tr.Begin("Shard 1/2: cmd")
		synctest.Wait()
		if err := tr.Complete(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
		count := len(f.recorded())
		late := tr.Begin("Shard 2/2: web")
		late.Step("late")
		late.Done()
		running.Step("late")
		running.Fail()
		time.Sleep(time.Minute)
		edits := f.recorded()
		if len(edits) != count || !strings.Contains(edits[count-1].body, "- [ ] Shard 1/2: cmd · 0s\n") || strings.Contains(edits[count-1].body, "web") {
			t.Fatalf("edits = %+v", edits)
		}
	})
}

func TestFinishedTaskIgnoresLaterUpdates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		tr := start(t, f)
		task := tr.Begin("Shard 1/2: cmd")
		time.Sleep(time.Second)
		task.Fail()
		time.Sleep(time.Second)
		task.Done()
		task.Step("after the end")
		time.Sleep(time.Minute)
		if body := latest(t, f); !strings.HasSuffix(body, "- [ ] Shard 1/2: cmd · failed · 1s") {
			t.Fatalf("progress =\n%s", body)
		}
		_ = tr.Complete(context.Background(), "")
	})
}

func TestRenderTasks(t *testing.T) {
	origin := time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC)
	at := func(seconds int) time.Time { return origin.Add(time.Duration(seconds) * time.Second) }
	steps := []step{
		{title: "Uploading", start: at(0), end: at(5)},
		{title: "Shard 1/3: cmd", start: at(5), end: at(70), task: true},
		{title: "Shard 2/3: internal/api", detail: "Running go test", start: at(5), task: true},
		{title: "Shard 3/3: web", start: at(70), end: at(95), task: true, failed: true},
	}
	want := "⏳ Working on `review` for @alice\n\n" +
		"- [x] Uploading\n" +
		"- [x] Shard 1/3: cmd · 1m 5s\n" +
		"- [ ] **Shard 2/3: internal/api · Running go test** ⏳\n" +
		"- [ ] Shard 3/3: web · failed · 25s"
	if got := running("review", "alice", steps); got != want {
		t.Fatalf("running =\n%s\nwant\n%s", got, want)
	}
	steps[2].end, steps[2].unfinished = at(100), true
	for _, failure := range []string{"", "shutdown"} {
		got := final(failure, 100*time.Second, steps, "")
		want := "\n- [x] Uploading · 5s\n- [x] Shard 1/3: cmd · 1m 5s\n- [ ] Shard 2/3: internal/api · 1m 35s\n- [ ] Shard 3/3: web · failed · 25s\n</details>"
		if !strings.HasSuffix(got, want) {
			t.Fatalf("final with failure %q =\n%s\nwant suffix\n%s", failure, got, want)
		}
	}
}
