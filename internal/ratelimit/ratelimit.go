package ratelimit

import (
	"strings"
	"sync"
	"time"
)

const sweepInterval = time.Hour

type Limiter struct {
	mu    sync.Mutex
	users window[string]
	repos window[int64]
	swept time.Time
}

func New(userPerHour, repoPerDay int) *Limiter {
	return &Limiter{
		users: newWindow[string](userPerHour, time.Hour),
		repos: newWindow[int64](repoPerDay, 24*time.Hour),
	}
}

func (l *Limiter) Allow(user string, repo int64, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweep(now)
	login := strings.ToLower(user)
	if l.users.full(login, now) || l.repos.full(repo, now) {
		return false
	}
	l.users.record(login, now)
	l.repos.record(repo, now)
	return true
}

func (l *Limiter) sweep(now time.Time) {
	if now.Sub(l.swept) < sweepInterval {
		return
	}
	l.swept = now
	l.users.sweep(now)
	l.repos.sweep(now)
}

type window[K comparable] struct {
	limit  int
	length time.Duration
	hits   map[K][]time.Time
}

func newWindow[K comparable](limit int, length time.Duration) window[K] {
	return window[K]{limit: limit, length: length, hits: make(map[K][]time.Time)}
}

func (w window[K]) full(key K, now time.Time) bool {
	return len(w.prune(key, now)) >= w.limit
}

func (w window[K]) record(key K, now time.Time) {
	w.hits[key] = append(w.hits[key], now)
}

func (w window[K]) sweep(now time.Time) {
	for key := range w.hits {
		w.prune(key, now)
	}
}

func (w window[K]) prune(key K, now time.Time) []time.Time {
	hits := w.hits[key]
	cutoff := now.Add(-w.length)
	expired := 0
	for expired < len(hits) && !hits[expired].After(cutoff) {
		expired++
	}
	if expired == len(hits) {
		delete(w.hits, key)
		return nil
	}
	hits = hits[expired:]
	w.hits[key] = hits
	return hits
}
