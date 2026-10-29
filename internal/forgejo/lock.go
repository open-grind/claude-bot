package forgejo

import (
	"context"
	"sync"
)

type keyedLock struct {
	mu    sync.Mutex
	slots map[string]*slot
}

type slot struct {
	held  chan struct{}
	users int
}

func (l *keyedLock) lock(ctx context.Context, key string) (func(), error) {
	s := l.join(key)
	select {
	case s.held <- struct{}{}:
		return func() {
			<-s.held
			l.leave(key, s)
		}, nil
	case <-ctx.Done():
		l.leave(key, s)
		return nil, context.Cause(ctx)
	}
}

func (l *keyedLock) join(key string) *slot {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.slots == nil {
		l.slots = map[string]*slot{}
	}
	s, ok := l.slots[key]
	if !ok {
		s = &slot{held: make(chan struct{}, 1)}
		l.slots[key] = s
	}
	s.users++
	return s
}

func (l *keyedLock) leave(key string, s *slot) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s.users--
	if s.users == 0 {
		delete(l.slots, key)
	}
}
