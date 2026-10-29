package workspace

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"testing"

	"git.opengrind.org/open-grind/claude-bot/internal/claudetest"
	"git.opengrind.org/open-grind/claude-bot/internal/memory"
)

var memoryFiles = []memory.File{
	{Name: "memory/global/style.md", Content: []byte("Prefer early returns.\n")},
	{Name: "memory/owner/team.md", Content: []byte("Owner-wide rules.\n")},
	{Name: "memory/repo/review.md", Content: []byte("Check the greet package.\n")},
}

func uploadNamed(t *testing.T, h harness, name string) claudetest.Upload {
	t.Helper()
	for _, up := range h.srv.Uploads() {
		if up.Name == name {
			return up
		}
	}
	t.Fatalf("no upload named %q", name)
	return claudetest.Upload{}
}

func TestPrepareUploadsTheMemory(t *testing.T) {
	p, h := newPreparer(t, newForge())
	target := pullTarget()
	target.Memory = memoryFiles
	ph := &phases{}
	ws, err := p.Prepare(context.Background(), "1a2b3c4d", target, ph)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"Fetching archive", "Uploading 3 files (40 KB+)"}; !slices.Equal(ph.titles, want) {
		t.Fatalf("phases = %q, want %q", ph.titles, want)
	}
	kinds := make([]Kind, len(ws.Files))
	for i, f := range ws.Files {
		kinds[i] = f.Kind
	}
	if !slices.Equal(kinds, []Kind{Archive, Diff, Memory}) || ws.Note != "" {
		t.Fatalf("workspace = %+v", ws)
	}
	mem := ws.Files[2]
	if mem.Name != "forgejo-claude-1a2b3c4d-memory.tar.gz" || mem.ID == "" {
		t.Fatalf("memory file = %+v", mem)
	}
	up := uploadNamed(t, h, mem.Name)
	if !up.Chunked || up.ContentType != "application/gzip" || up.ID != mem.ID {
		t.Fatalf("memory upload = chunked %v, type %q, id %q", up.Chunked, up.ContentType, up.ID)
	}
	want := []entry{
		{name: "memory/global/style.md", mode: 0o644, content: "Prefer early returns.\n"},
		{name: "memory/owner/team.md", mode: 0o644, content: "Owner-wide rules.\n"},
		{name: "memory/repo/review.md", mode: 0o644, content: "Check the greet package.\n"},
	}
	if got := untar(t, up.Content); !slices.Equal(got, want) {
		t.Fatalf("memory entries = %+v, want %+v", got, want)
	}
	if err := h.registry.Release(context.Background(), "1a2b3c4d"); err != nil {
		t.Fatal(err)
	}
	if deleted := h.srv.Deleted(); !slices.Contains(deleted, mem.ID) || len(deleted) != 3 || len(h.srv.Stored()) != 0 {
		t.Fatalf("deleted = %q, stored = %q, want every upload of the job released", deleted, h.srv.Stored())
	}
}

func TestPrepareWithoutMemoryUploadsNone(t *testing.T) {
	p, h := newPreparer(t, newForge())
	target := pullTarget()
	target.Memory = []memory.File{}
	ws, err := p.Prepare(context.Background(), "job", target, &phases{})
	if err != nil {
		t.Fatal(err)
	}
	if len(ws.Files) != 2 || len(h.srv.Uploads()) != 2 || slices.ContainsFunc(ws.Files, func(f File) bool { return f.Kind == Memory }) {
		t.Fatalf("files = %+v", ws.Files)
	}
}

func TestMemoryUploadSendsTheSameBytesOnEveryAttempt(t *testing.T) {
	open := memoryUpload("job", memoryFiles).source.Open
	read := func() []byte {
		t.Helper()
		body, size, err := open(context.Background())
		if err != nil || size != -1 {
			t.Fatalf("open = size %d, err %v", size, err)
		}
		defer body.Close()
		data, err := io.ReadAll(body)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	if first, second := read(), read(); !bytes.Equal(first, second) || len(untar(t, first)) != len(memoryFiles) {
		t.Fatal("a retried memory upload differs from the first attempt")
	}
}

func TestPrepareFailureLeavesTheMemoryUploadForRelease(t *testing.T) {
	forge := newForge()
	p, h := newPreparer(t, forge)
	forge.archiveBody = func() io.ReadCloser { return io.NopCloser(afterRegistration{t: t, registry: h.registry, job: "job"}) }
	target := Target{Owner: "owner1", Repo: "pub", SHA: head, Memory: memoryFiles}
	if _, err := p.Prepare(context.Background(), "job", target, &phases{}); !errors.Is(err, errSizeMismatch) {
		t.Fatalf("err = %v, want the archive failure", err)
	}
	stored := h.srv.Stored()
	if len(stored) != 1 || uploadNamed(t, h, "forgejo-claude-job-memory.tar.gz").ID != stored[0] {
		t.Fatalf("stored = %q, want the memory upload that made it", stored)
	}
	if err := h.registry.Release(context.Background(), "job"); err != nil {
		t.Fatal(err)
	}
	if got := h.srv.Deleted(); !slices.Equal(got, stored) || len(h.srv.Stored()) != 0 {
		t.Fatalf("deleted = %q, want the memory upload %q", got, stored)
	}
}
