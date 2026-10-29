package lru

import (
	"fmt"
	"sync"
	"testing"
)

func TestAddReportsNewKeys(t *testing.T) {
	s := New(4)
	if !s.Add("a") {
		t.Fatal("first Add(a) = false")
	}
	if s.Add("a") {
		t.Fatal("second Add(a) = true")
	}
	if !s.Add("b") {
		t.Fatal("Add(b) = false")
	}
}

func TestEvictsLeastRecentlyUsed(t *testing.T) {
	s := New(3)
	for _, k := range []string{"a", "b", "c"} {
		s.Add(k)
	}
	s.Add("a")
	s.Add("d")
	for _, k := range []string{"a", "c", "d"} {
		if s.Add(k) {
			t.Fatalf("%s was evicted", k)
		}
	}
	if !s.Add("b") {
		t.Fatal("b should have been evicted as least recently used")
	}
}

func TestConcurrentAddCountsEachKeyOnce(t *testing.T) {
	s := New(1000)
	var wg sync.WaitGroup
	var mu sync.Mutex
	fresh := 0
	for range 8 {
		wg.Go(func() {
			for i := range 100 {
				if s.Add(fmt.Sprint(i)) {
					mu.Lock()
					fresh++
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	if fresh != 100 {
		t.Fatalf("fresh = %d, want 100", fresh)
	}
}
