package progress

import (
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/render"
)

type Task struct {
	tracker *Tracker
	index   int
}

func (k *Task) Step(detail string) {
	k.update(false, func(s *step) {
		s.detail = render.Inline(detail)
	})
}

func (k *Task) Done() {
	k.update(true, func(s *step) {
		s.end = time.Now()
	})
}

func (k *Task) Fail() {
	k.update(true, func(s *step) {
		s.end = time.Now()
		s.failed = true
	})
}

func (k *Task) update(urgent bool, change func(*step)) {
	t := k.tracker
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.finished || !t.steps[k.index].end.IsZero() {
		return
	}
	change(&t.steps[k.index])
	t.changed(urgent)
}
