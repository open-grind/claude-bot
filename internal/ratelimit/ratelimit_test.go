package ratelimit

import (
	"testing"
	"time"
)

func at(offset time.Duration) time.Time {
	return time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC).Add(offset)
}

func TestUserLimitSlidesOverOneHour(t *testing.T) {
	l := New(2, 100)
	if !l.Allow("alice", 1, at(0)) || !l.Allow("alice", 2, at(10*time.Minute)) {
		t.Fatal("first two calls denied")
	}
	if l.Allow("alice", 3, at(59*time.Minute)) {
		t.Fatal("third call within the hour allowed")
	}
	if !l.Allow("bob", 1, at(59*time.Minute)) {
		t.Fatal("other user denied")
	}
	if !l.Allow("alice", 1, at(time.Hour)) {
		t.Fatal("call allowed after the first hit expired was denied")
	}
	if l.Allow("alice", 1, at(time.Hour+time.Minute)) {
		t.Fatal("window must still hold the hits from 10m and 60m")
	}
}

func TestUserKeyIsCaseInsensitive(t *testing.T) {
	l := New(1, 100)
	if !l.Allow("Alice", 1, at(0)) {
		t.Fatal("first call denied")
	}
	if l.Allow("alice", 1, at(0)) {
		t.Fatal("same login with different case allowed")
	}
}

func TestRepoLimitSlidesOverOneDay(t *testing.T) {
	l := New(100, 2)
	if !l.Allow("a", 7, at(0)) || !l.Allow("b", 7, at(time.Hour)) {
		t.Fatal("first two calls denied")
	}
	if l.Allow("c", 7, at(23*time.Hour)) {
		t.Fatal("third call within the day allowed")
	}
	if !l.Allow("c", 8, at(23*time.Hour)) {
		t.Fatal("other repo denied")
	}
	if !l.Allow("c", 7, at(24*time.Hour)) {
		t.Fatal("call after the first hit expired was denied")
	}
}

func TestDeniedCallsConsumeNothing(t *testing.T) {
	l := New(1, 2)
	if !l.Allow("alice", 1, at(0)) {
		t.Fatal("first call denied")
	}
	for range 5 {
		if l.Allow("alice", 1, at(0)) {
			t.Fatal("user over limit allowed")
		}
	}
	if !l.Allow("bob", 1, at(0)) {
		t.Fatal("denied user calls consumed the repo budget")
	}
	if l.Allow("carol", 1, at(0)) {
		t.Fatal("repo over limit allowed")
	}
	if !l.Allow("carol", 2, at(0)) {
		t.Fatal("denied repo call consumed the user budget")
	}
}

func TestSweepDropsExpiredEntries(t *testing.T) {
	l := New(10, 10)
	l.Allow("alice", 1, at(0))
	l.Allow("bob", 2, at(0))
	l.Allow("carol", 3, at(25*time.Hour))
	if _, ok := l.users.hits["alice"]; ok {
		t.Error("expired user entry kept")
	}
	if _, ok := l.repos.hits[1]; ok {
		t.Error("expired repo entry kept")
	}
	if len(l.users.hits) != 1 || len(l.repos.hits) != 1 {
		t.Errorf("users = %d, repos = %d entries, want 1 each", len(l.users.hits), len(l.repos.hits))
	}
}
