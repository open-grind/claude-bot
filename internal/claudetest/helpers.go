package claudetest

import (
	"bytes"
	"net"
	"regexp"
	"sync"
	"testing"
	"time"
)

var (
	ShardMarker = regexp.MustCompile(`Your shard: shard (\d+) of (\d+)`)
	LensMarker  = regexp.MustCompile(`Your lens: (\w+)\.`)
	UploadName  = regexp.MustCompile(`^forgejo-claude-([0-9a-f]{8})-(archive\.tar\.gz|diff\.patch|memory\.tar\.gz|base\.tar\.gz)$`)
)

type SyncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *SyncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *SyncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func ClosedAddress(t testing.TB) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func Eventually(cond func() bool) bool {
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
	return true
}
