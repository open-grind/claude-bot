package workspace

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func upload(t *testing.T, h harness, job string) string {
	t.Helper()
	f, err := h.uploader.Upload(context.Background(), job, fixed([]byte(job), int64(len(job))).source("forgejo-claude-"+job+"-diff.patch"))
	if err != nil {
		t.Fatal(err)
	}
	return f.ID
}

func TestReleaseDeletesOnlyThatJobsFiles(t *testing.T) {
	h := newHarness(t, time.Minute)
	a1, a2, b := upload(t, h, "a"), upload(t, h, "a"), upload(t, h, "b")
	if err := h.registry.Release(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if got := h.srv.Deleted(); !slices.Equal(got, []string{a1, a2}) {
		t.Fatalf("deleted = %q, want job a's files", got)
	}
	if err := h.registry.Release(context.Background(), "a"); err != nil || len(h.srv.Deleted()) != 2 {
		t.Fatalf("second release = %v, deleted %q", err, h.srv.Deleted())
	}
	if err := h.registry.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := h.srv.Deleted(); !slices.Equal(got, []string{a1, a2, b}) || len(h.srv.Stored()) != 0 {
		t.Fatalf("deleted = %q, stored = %q after drain", got, h.srv.Stored())
	}
}

func TestFailedDeletesStayForTheDrain(t *testing.T) {
	h := newHarness(t, time.Minute)
	id := upload(t, h, "a")
	h.srv.FailDeletes(http.StatusInternalServerError)
	err := h.registry.Release(context.Background(), "a")
	if err == nil || !strings.Contains(err.Error(), "delete "+id+" for job a: status 500 api_error (request req_claudetest)") {
		t.Fatalf("release err = %v", err)
	}
	if strings.Contains(err.Error(), "{") {
		t.Fatalf("release error carries the response body: %v", err)
	}
	if err := h.registry.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := h.srv.Deleted(); !slices.Equal(got, []string{id, id}) || len(h.srv.Stored()) != 0 {
		t.Fatalf("deleted = %q, stored = %q", got, h.srv.Stored())
	}
}

func TestMissingFileCountsAsDeleted(t *testing.T) {
	h := newHarness(t, time.Minute)
	upload(t, h, "a")
	h.srv.FailDeletes(http.StatusNotFound)
	if err := h.registry.Release(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if err := h.registry.Drain(context.Background()); err != nil || len(h.srv.Deleted()) != 1 {
		t.Fatalf("drain = %v, deleted = %q: a 404 needs no retry", err, h.srv.Deleted())
	}
}

func TestRegistryIsConcurrencySafe(t *testing.T) {
	h := newHarness(t, time.Minute)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			job := fmt.Sprintf("job%d", i)
			if _, err := h.uploader.Upload(context.Background(), job, fixed([]byte(job), int64(len(job))).source(job+".patch")); err != nil {
				t.Error(err)
			}
			if err := h.registry.Release(context.Background(), job); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if len(h.srv.Deleted()) != 8 || len(h.srv.Stored()) != 0 {
		t.Fatalf("deleted = %q, stored = %q", h.srv.Deleted(), h.srv.Stored())
	}
}
