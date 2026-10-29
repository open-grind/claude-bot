package progress

import (
	"fmt"
	"strings"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/render"
)

const (
	liveHead = 5
	liveTail = 20
	logHead  = 100
	logTail  = 400
	gap      = -1
)

type step struct {
	title      string
	detail     string
	start      time.Time
	end        time.Time
	task       bool
	failed     bool
	unfinished bool
}

func (s step) live() string {
	if s.detail == "" {
		return s.title
	}
	return s.title + " · " + s.detail
}

func (s step) took() string {
	return render.Duration(s.end.Sub(s.start))
}

func (s step) checked(completed bool) bool {
	return !s.unfinished || (completed && !s.task)
}

func (s step) logged(checked bool) string {
	switch {
	case s.failed:
		return "- [ ] " + s.title + " · failed · " + s.took()
	case checked:
		return "- [x] " + s.title + " · " + s.took()
	}
	return "- [ ] " + s.title + " · " + s.took()
}

type window struct {
	head int
	tail int
}

func running(command, requester string, steps []step) string {
	w := window{head: liveHead, tail: liveTail}
	last := len(steps) - 1
	lines := make([]string, 0, w.head+w.tail+1)
	for _, i := range w.visible(len(steps)) {
		if i == gap {
			lines = append(lines, w.omitted(len(steps)))
			continue
		}
		switch s := steps[i]; {
		case s.task && s.end.IsZero(), !s.task && i == last:
			lines = append(lines, fmt.Sprintf("- [ ] **%s** ⏳", s.live()))
		case s.task:
			lines = append(lines, s.logged(true))
		default:
			lines = append(lines, "- [x] "+s.title)
		}
	}
	return fmt.Sprintf("⏳ Working on `%s` for @%s\n\n", command, requester) + strings.Join(lines, "\n")
}

func final(failure string, elapsed time.Duration, steps []step, footer string) string {
	w := window{head: logHead, tail: logTail}
	var b strings.Builder
	b.WriteString(headline(failure, elapsed))
	fmt.Fprintf(&b, "\n\n<details><summary>Log · %s</summary>\n\n", render.Plural(len(steps), "step"))
	for _, i := range w.visible(len(steps)) {
		if i == gap {
			b.WriteString(w.omitted(len(steps)) + "\n")
			continue
		}
		b.WriteString(steps[i].logged(steps[i].checked(failure == "")) + "\n")
	}
	b.WriteString("</details>")
	if footer != "" {
		b.WriteString("\n\n" + footer)
	}
	return b.String()
}

func (w window) visible(n int) []int {
	indexes := make([]int, 0, min(n, w.head+w.tail+1))
	for i := range n {
		switch {
		case n <= w.head+w.tail+1, i < w.head, i >= n-w.tail:
			indexes = append(indexes, i)
		case i == w.head:
			indexes = append(indexes, gap)
		}
	}
	return indexes
}

func (w window) omitted(total int) string {
	return "- … " + render.Plural(total-w.head-w.tail, "more step")
}

func headline(failure string, elapsed time.Duration) string {
	if failure == "" {
		return "✅ Completed in " + render.Duration(elapsed)
	}
	return "❌ Failed: " + failure
}
