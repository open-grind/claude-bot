package queue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/crash"
)

const CancelGrace = 90 * time.Second

var ErrShutdown = errors.New("queue shut down")

type Task interface {
	Run(ctx context.Context)
	Abandon()
}

type Queue struct {
	mu       sync.Mutex
	ready    *sync.Cond
	pending  []Task
	reserved int
	active   int
	capacity int
	closed   bool
	ctx      context.Context
	cancel   context.CancelCauseFunc
	workers  sync.WaitGroup
	log      *slog.Logger
}

type Slot struct {
	queue *Queue
	used  bool
}

func New(workers, capacity int, log *slog.Logger) *Queue {
	ctx, cancel := context.WithCancelCause(context.Background())
	q := &Queue{capacity: capacity, ctx: ctx, cancel: cancel, log: log}
	q.ready = sync.NewCond(&q.mu)
	for range workers {
		q.workers.Go(q.work)
	}
	return q
}

func (q *Queue) Reserve() (*Slot, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed || q.reserved+len(q.pending) >= q.capacity {
		return nil, false
	}
	q.reserved++
	return &Slot{queue: q}, true
}

func (s *Slot) Submit(t Task) {
	q := s.queue
	q.mu.Lock()
	if !s.release() || q.closed {
		q.mu.Unlock()
		t.Abandon()
		return
	}
	q.pending = append(q.pending, t)
	q.ready.Signal()
	q.mu.Unlock()
}

func (s *Slot) Release() {
	s.queue.mu.Lock()
	defer s.queue.mu.Unlock()
	s.release()
}

func (s *Slot) release() bool {
	if s.used {
		return false
	}
	s.used = true
	s.queue.reserved--
	return true
}

func (q *Queue) Shutdown(ctx context.Context) error {
	q.mu.Lock()
	q.closed = true
	abandoned := q.pending
	q.pending = nil
	q.active += len(abandoned)
	q.ready.Broadcast()
	q.mu.Unlock()

	var finishing sync.WaitGroup
	for _, t := range abandoned {
		finishing.Go(func() {
			crash.Guard(q.log, "abandoned task panicked", t.Abandon)
			q.done()
		})
	}
	finishing.Go(q.workers.Wait)
	finished := make(chan struct{})
	go func() {
		finishing.Wait()
		close(finished)
	}()
	select {
	case <-finished:
		return nil
	case <-ctx.Done():
	}
	q.cancel(ErrShutdown)
	select {
	case <-finished:
		return nil
	case <-time.After(CancelGrace):
	}
	return fmt.Errorf("%d running task(s) did not stop within %s of cancellation", q.Active(), CancelGrace)
}

func (q *Queue) work() {
	for {
		t, ok := q.next()
		if !ok {
			return
		}
		crash.Guard(q.log, "task panicked", func() { t.Run(q.ctx) })
		q.done()
	}
}

func (q *Queue) next() (Task, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for len(q.pending) == 0 && !q.closed {
		q.ready.Wait()
	}
	if q.closed {
		return nil, false
	}
	t := q.pending[0]
	q.pending[0] = nil
	q.pending = q.pending[1:]
	q.active++
	return t, true
}

func (q *Queue) done() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.active--
}

func (q *Queue) Active() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.active
}

func (q *Queue) Pending() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.pending)
}
