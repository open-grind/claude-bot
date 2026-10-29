package job

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"git.opengrind.org/open-grind/claude-bot/internal/agent"
	"git.opengrind.org/open-grind/claude-bot/internal/claudetest"
	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
)

func checkHidesAddress(t *testing.T, got, addr string) {
	t.Helper()
	_, port, _ := net.SplitHostPort(addr)
	for _, leak := range []string{"127.0.0.1", ":" + port, "http", "dial", "tcp"} {
		if strings.Contains(got, leak) {
			t.Fatalf("Describe = %q leaks %q", got, leak)
		}
	}
}

func TestDescribeUnreachableForgejo(t *testing.T) {
	addr := claudetest.ClosedAddress(t)
	_, err := forgejo.New("http://"+addr, "bot-token", "test").Issue(context.Background(), "owner1", "pub", 5)
	if err == nil {
		t.Fatal("a closed port answered")
	}
	got := Describe(fmt.Errorf("fetch thread: %w", err))
	if want := "fetch thread: forgejo GET /repos/owner1/pub/issues/5: couldn't reach Forgejo"; got != want {
		t.Fatalf("Describe = %q, want %q (from %v)", got, want, err)
	}
	checkHidesAddress(t, got, addr)
}

func TestDescribeForgejoStreamCutDuringUpload(t *testing.T) {
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "1048576")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, strings.Repeat("x", 1024))
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	}))
	defer forge.Close()
	archive, _, err := forgejo.New(forge.URL, "bot-token", "test").Archive(context.Background(), "owner1", "pub", "abc")
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	files := claudetest.New(t)
	var out map[string]any
	err = agent.NewClient(files.URL, "sk-ant-test").Post(context.Background(), "v1/files", nil, &out, option.WithRequestBody("application/gzip", archive), option.WithMaxRetries(0))
	if err == nil {
		t.Fatal("the upload of a cut stream succeeded")
	}
	got := Describe(fmt.Errorf("prepare sandbox: upload forgejo-claude-1a2b3c4d-archive.tar.gz: %w", err))
	if want := "prepare sandbox: upload forgejo-claude-1a2b3c4d-archive.tar.gz: couldn't reach Forgejo"; got != want {
		t.Fatalf("Describe = %q, want %q (from %v)", got, want, err)
	}
	checkHidesAddress(t, got, strings.TrimPrefix(forge.URL, "http://"))
}
