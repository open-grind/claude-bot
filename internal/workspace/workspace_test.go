package workspace

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/crash"
	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
)

const (
	head     = "125f766f10dceb04f97c56841d0d4ff33f1cac51"
	mainHead = "ce9cbce83d5e1a0f6c3e2b6f4a1d1c3b5e7f9a0b"
)

type repoFile struct {
	mode    string
	kind    string
	content string
}

type fakeForge struct {
	archive     []byte
	archiveBody func() io.ReadCloser
	archiveErr  error
	base        []byte
	baseSize    int64
	baseErr     error
	diffGate    <-chan struct{}
	diff        string
	diffErr     error
	diffPanics  bool
	files       map[string]repoFile
	changed     []forgejo.ChangedFile

	mu           sync.Mutex
	archiveOpens int
	baseOpens    int
	baseCloses   atomic.Int32
	archived     []string
	listings     int
	raws         []string
}

func newForge() *fakeForge {
	return &fakeForge{
		archive: patternBytes(40_000),
		diff:    "diff --git a/internal/greet/greet.go b/internal/greet/greet.go\n+\tname = strings.TrimSpace(name)\n",
		files: map[string]repoFile{
			"README.md":                    {content: "# pub\n"},
			"CLAUDE.md":                    {content: "No comments in code.\n"},
			".claude/rules/go.md":          {content: "Wrap errors.\n"},
			".claude/rules/nested/deep.md": {content: "not a rules file\n"},
			".editorconfig":                {content: "indent_style = tab\n"},
			"cmd/hello/go.mod":             {content: "module example.com/hello\n"},
			"go.mod":                       {content: "module example.com/pub\n"},
			"link":                         {mode: "120000", content: "README.md"},
			"vendor-lib":                   {kind: "commit"},
			"cmd/hello/main.go":            {content: "package main\n"},
			"docs/a.md":                    {content: "a\n"},
			"docs/new.md":                  {content: "new\n"},
			"internal/greet/greet.go":      {content: "package greet\n\nfunc Hello(name string) string { return name }\n"},
			"internal/greet/greet_test.go": {content: "package greet\n"},
			"internal/greet/big.bin":       {content: string(patternBytes(5000))},
			"internal/greet/gen.sh":        {mode: "100755", content: "#!/bin/sh\n"},
		},
		changed: []forgejo.ChangedFile{
			{Filename: "docs/new.md", Status: "added"},
			{Filename: "docs/usage.md", Status: "deleted"},
			{Filename: "internal/greet/greet.go", Status: "changed"},
		},
	}
}

func (f *fakeForge) Archive(_ context.Context, _, _, sha string) (io.ReadCloser, int64, error) {
	f.mu.Lock()
	f.archived = append(f.archived, sha)
	if sha == mainHead {
		f.baseOpens++
		f.mu.Unlock()
		if f.baseErr != nil {
			return nil, 0, f.baseErr
		}
		return closer{Reader: bytes.NewReader(f.base), closes: &f.baseCloses}, cmp.Or(f.baseSize, int64(len(f.base))), nil
	}
	f.archiveOpens++
	f.mu.Unlock()
	if f.archiveErr != nil {
		return nil, 0, f.archiveErr
	}
	if f.archiveBody != nil {
		return f.archiveBody(), int64(len(f.archive)), nil
	}
	return io.NopCloser(bytes.NewReader(f.archive)), int64(len(f.archive)), nil
}

func (f *fakeForge) PullDiff(context.Context, string, string, int64) (io.ReadCloser, int64, error) {
	if f.diffGate != nil {
		<-f.diffGate
	}
	if f.diffErr != nil {
		return nil, 0, f.diffErr
	}
	if f.diffPanics {
		var hunks []string
		return io.NopCloser(strings.NewReader(hunks[0])), -1, nil
	}
	return io.NopCloser(strings.NewReader(f.diff)), -1, nil
}

func (f *fakeForge) Raw(_ context.Context, _, _, p, ref string) (io.ReadCloser, int64, error) {
	f.mu.Lock()
	f.raws = append(f.raws, p+"@"+ref)
	f.mu.Unlock()
	file, ok := f.files[p]
	if !ok {
		return nil, 0, &forgejo.Error{StatusCode: http.StatusNotFound}
	}
	return io.NopCloser(strings.NewReader(file.content)), int64(len(file.content)), nil
}

func (f *fakeForge) GitTree(context.Context, string, string, string) ([]forgejo.TreeEntry, error) {
	dirs := map[string]bool{}
	var tree []forgejo.TreeEntry
	for p, file := range f.files {
		for d := path.Dir(p); d != "."; d = path.Dir(d) {
			dirs[d] = true
		}
		mode, kind := cmp.Or(file.mode, "100644"), cmp.Or(file.kind, "blob")
		if kind == "commit" {
			mode = "160000"
		}
		tree = append(tree, forgejo.TreeEntry{Path: p, Mode: mode, Type: kind, Size: int64(len(file.content))})
	}
	for d := range dirs {
		tree = append(tree, forgejo.TreeEntry{Path: d, Mode: "040000", Type: "tree"})
	}
	slices.SortFunc(tree, func(a, b forgejo.TreeEntry) int { return strings.Compare(a.Path, b.Path) })
	return tree, nil
}

func (f *fakeForge) PullRequestFiles(context.Context, string, string, int64, int) ([]forgejo.ChangedFile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listings++
	return f.changed, nil
}

type phases struct {
	mu     sync.Mutex
	titles []string
}

func (p *phases) Phase(title string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.titles = append(p.titles, title)
}

func newPreparer(t *testing.T, forge *fakeForge) (*Preparer, harness) {
	t.Helper()
	h := newHarness(t, 30*time.Minute)
	p := NewPreparer(forge, h.uploader)
	p.fileLimit = 4000
	return p, h
}

func pullTarget() Target {
	return Target{Owner: "owner1", Repo: "pub", SHA: head, Pull: 4}
}

func TestPreparePullUploadsArchiveAndDiff(t *testing.T) {
	forge := newForge()
	p, h := newPreparer(t, forge)
	ph := &phases{}
	ws, err := p.Prepare(context.Background(), "1a2b3c4d", pullTarget(), ph)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"Fetching archive", "Uploading 2 files (40 KB+)"}; !slices.Equal(ph.titles, want) {
		t.Fatalf("phases = %q, want %q", ph.titles, want)
	}
	if ws.Note != "" || len(ws.Files) != 2 {
		t.Fatalf("workspace = %+v", ws)
	}
	archive, diff := ws.Files[0], ws.Files[1]
	if archive.Kind != Archive || archive.Name != "forgejo-claude-1a2b3c4d-archive.tar.gz" {
		t.Fatalf("archive = %+v", archive)
	}
	if diff.Kind != Diff || diff.Name != "forgejo-claude-1a2b3c4d-diff.patch" {
		t.Fatalf("diff = %+v", diff)
	}
	if !slices.Equal(ws.IDs(), []string{archive.ID, diff.ID}) {
		t.Fatalf("ids = %q", ws.IDs())
	}
	if forge.archiveOpens != 1 {
		t.Fatalf("archive opened %d times, want the size probe reused for the upload", forge.archiveOpens)
	}
	for _, up := range h.srv.Uploads() {
		switch up.Name {
		case archive.Name:
			if !up.Chunked || up.ContentType != "application/gzip" || !bytes.Equal(up.Content, forge.archive) {
				t.Fatalf("archive upload = chunked %v, type %q, %d bytes", up.Chunked, up.ContentType, up.Size)
			}
		case diff.Name:
			if !up.Chunked || up.ContentType != "text/plain" || string(up.Content) != forge.diff {
				t.Fatalf("diff upload = chunked %v, type %q, %q", up.Chunked, up.ContentType, up.Content)
			}
		default:
			t.Fatalf("unexpected upload %q", up.Name)
		}
	}
}

func TestPrepareIssueUploadsArchiveOnly(t *testing.T) {
	p, _ := newPreparer(t, newForge())
	ph := &phases{}
	ws, err := p.Prepare(context.Background(), "job", Target{Owner: "owner1", Repo: "pub", SHA: head}, ph)
	if err != nil {
		t.Fatal(err)
	}
	if len(ws.Files) != 1 || ws.Files[0].Kind != Archive || !slices.Equal(ph.titles, []string{"Fetching archive", "Uploading 1 file (40 KB)"}) {
		t.Fatalf("workspace = %+v, phases = %q", ws, ph.titles)
	}
}

type entry struct {
	name    string
	mode    int64
	content string
}

func untar(t *testing.T, data []byte) []entry {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var entries []entry
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return entries
		}
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Typeflag != tar.TypeReg || !hdr.ModTime.Equal(time.Unix(0, 0)) {
			t.Fatalf("entry %q has type %c and mtime %v, want a regular file with a fixed mtime", hdr.Name, hdr.Typeflag, hdr.ModTime)
		}
		content, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, entry{name: hdr.Name, mode: hdr.Mode, content: string(content)})
	}
}

func names(entries []entry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.name
	}
	return out
}

func partialUpload(t *testing.T, h harness) []entry {
	t.Helper()
	for _, up := range h.srv.Uploads() {
		if strings.HasSuffix(up.Name, "-partial.tar.gz") && up.Status == http.StatusOK {
			if !up.Chunked || up.ContentType != "application/gzip" {
				t.Fatalf("partial upload = chunked %v, type %q", up.Chunked, up.ContentType)
			}
			return untar(t, up.Content)
		}
	}
	t.Fatal("no partial upload")
	return nil
}

func TestPrepareFallsBackToChangedFilesAndSiblings(t *testing.T) {
	forge := newForge()
	p, h := newPreparer(t, forge)
	p.limit = 39_999
	ph := &phases{}
	ws, err := p.Prepare(context.Background(), "job", pullTarget(), ph)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ph.titles, []string{"Fetching archive", "Uploading 2 files"}) {
		t.Fatalf("phases = %q", ph.titles)
	}
	if len(ws.Files) != 2 || ws.Files[0].Kind != Partial || ws.Files[0].Name != "forgejo-claude-job-partial.tar.gz" || ws.Files[1].Kind != Diff {
		t.Fatalf("files = %+v", ws.Files)
	}
	if want := "archive exceeded the 40 KB upload limit; only convention files, changed files and their siblings were uploaded (left out: 1 file over 4 KB)"; ws.Note != want {
		t.Fatalf("note = %q, want %q", ws.Note, want)
	}
	if forge.listings != 1 {
		t.Fatalf("changed files listed %d times, want once", forge.listings)
	}
	entries := partialUpload(t, h)
	want := []string{
		"pub/.claude/rules/go.md",
		"pub/.editorconfig",
		"pub/CLAUDE.md",
		"pub/go.mod",
		"pub/docs/new.md",
		"pub/internal/greet/greet.go",
		"pub/docs/a.md",
		"pub/internal/greet/gen.sh",
		"pub/internal/greet/greet_test.go",
		"pub/forgejo-claude-tree.txt",
	}
	if !slices.Equal(names(entries), want) {
		t.Fatalf("entries = %q, want %q", names(entries), want)
	}
	if entries[5].content != forge.files["internal/greet/greet.go"].content || entries[5].mode != 0o644 || entries[7].mode != 0o755 {
		t.Fatalf("entries = %+v", entries[:8])
	}
	wantTree := ".claude/\n.claude/rules/\n.claude/rules/go.md\n.claude/rules/nested/\n.claude/rules/nested/deep.md\n.editorconfig\nCLAUDE.md\nREADME.md\n" +
		"cmd/\ncmd/hello/\ncmd/hello/go.mod\ncmd/hello/main.go\ndocs/\ndocs/a.md\ndocs/new.md\ngo.mod\ninternal/\ninternal/greet/\n" +
		"internal/greet/big.bin\ninternal/greet/gen.sh\ninternal/greet/greet.go\ninternal/greet/greet_test.go\nlink\nvendor-lib\n"
	if got := entries[len(entries)-1].content; got != wantTree {
		t.Fatalf("tree listing =\n%s\nwant\n%s", got, wantTree)
	}
	for _, raw := range forge.raws {
		if !strings.HasSuffix(raw, "@"+head) {
			t.Fatalf("raw fetch %q is not pinned to the head sha", raw)
		}
	}
}

func TestPrepareFallbackReusesTheCallersChangedFiles(t *testing.T) {
	forge := newForge()
	p, h := newPreparer(t, forge)
	p.limit = 39_999
	target := pullTarget()
	target.Changed = []forgejo.ChangedFile{{Filename: "cmd/hello/main.go", Status: "changed"}}
	if _, err := p.Prepare(context.Background(), "job", target, &phases{}); err != nil {
		t.Fatal(err)
	}
	if forge.listings != 0 {
		t.Fatalf("changed files listed %d times, want the caller's list reused", forge.listings)
	}
	want := []string{"pub/.claude/rules/go.md", "pub/.editorconfig", "pub/CLAUDE.md", "pub/go.mod", "pub/cmd/hello/main.go", "pub/cmd/hello/go.mod", "pub/forgejo-claude-tree.txt"}
	if got := names(partialUpload(t, h)); !slices.Equal(got, want) {
		t.Fatalf("entries = %q, want %q", got, want)
	}
}

func TestPrepareIssueFallbackUsesRootFiles(t *testing.T) {
	p, h := newPreparer(t, newForge())
	p.limit = 100
	ws, err := p.Prepare(context.Background(), "job", Target{Owner: "owner1", Repo: "pub", SHA: head}, &phases{})
	if err != nil {
		t.Fatal(err)
	}
	if want := "archive exceeded the 100 B upload limit; only convention files and root-level files were uploaded"; ws.Note != want || len(ws.Files) != 1 {
		t.Fatalf("workspace = %+v", ws)
	}
	want := []string{"pub/.claude/rules/go.md", "pub/.editorconfig", "pub/CLAUDE.md", "pub/go.mod", "pub/README.md", "pub/forgejo-claude-tree.txt"}
	if got := names(partialUpload(t, h)); !slices.Equal(got, want) {
		t.Fatalf("entries = %q, want %q: conventions, then regular root files, no symlink or submodule", got, want)
	}
}

func TestPrepareFallbackResolvesSymlinkedConventions(t *testing.T) {
	forge := newForge()
	forge.files["AGENTS.md"] = repoFile{content: "Shared agent rules.\n"}
	forge.files["CLAUDE.md"] = repoFile{mode: "120000", content: "AGENTS.md"}
	forge.files[".claude/rules/usage.md"] = repoFile{mode: "120000", content: "../../docs/a.md"}
	forge.files[".editorconfig"] = repoFile{mode: "120000", content: "/go.mod"}
	forge.files["CONTRIBUTING.md"] = repoFile{mode: "120000", content: "../pub/AGENTS.md"}
	forge.files["REVIEW.md"] = repoFile{mode: "120000", content: "CLAUDE.md"}
	forge.files["rustfmt.toml"] = repoFile{mode: "120000", content: "missing.toml"}
	forge.files["clippy.toml"] = repoFile{mode: "120000", content: strings.Repeat("a/", maxLinkSize)}
	p, h := newPreparer(t, forge)
	p.limit = 100
	if _, err := p.Prepare(context.Background(), "job", Target{Owner: "owner1", Repo: "pub", SHA: head}, &phases{}); err != nil {
		t.Fatal(err)
	}
	entries := partialUpload(t, h)
	want := []entry{
		{name: "pub/.claude/rules/go.md", mode: 0o644, content: "Wrap errors.\n"},
		{name: "pub/.claude/rules/usage.md", mode: 0o644, content: "a\n"},
		{name: "pub/CLAUDE.md", mode: 0o644, content: "Shared agent rules.\n"},
		{name: "pub/go.mod", mode: 0o644, content: "module example.com/pub\n"},
		{name: "pub/AGENTS.md", mode: 0o644, content: "Shared agent rules.\n"},
		{name: "pub/README.md", mode: 0o644, content: "# pub\n"},
	}
	if got := entries[:len(entries)-1]; !slices.Equal(got, want) {
		t.Fatalf("entries = %+v, want %+v: links inside the tree to regular files carry their target, absolute, escaping, chained, dangling and oversized links are left out", got, want)
	}
	if slices.Contains(forge.raws, "clippy.toml@"+head) {
		t.Fatalf("raw fetches = %q, want no read of an oversized link", forge.raws)
	}
}

func TestPrepareFallsBackWhenTheAPIRejectsTheSize(t *testing.T) {
	forge := newForge()
	p, h := newPreparer(t, forge)
	h.srv.LimitUploads(int64(len(forge.archive)) - 1)
	ws, err := p.Prepare(context.Background(), "job", pullTarget(), &phases{})
	if err != nil {
		t.Fatal(err)
	}
	if len(ws.Files) != 2 || ws.Files[0].Kind != Partial || ws.Files[1].Kind != Diff || !strings.HasPrefix(ws.Note, "archive exceeded the 500 MB upload limit") {
		t.Fatalf("workspace = %+v", ws)
	}
	rejected := 0
	for _, up := range h.srv.Uploads() {
		if up.Status == http.StatusRequestEntityTooLarge {
			rejected++
		}
	}
	if rejected != 1 || len(partialUpload(t, h)) != 10 {
		t.Fatalf("uploads = %+v", h.srv.Uploads())
	}
}

func TestPrepareFailsWhenThePartialArchiveIsRejectedToo(t *testing.T) {
	forge := newForge()
	p, h := newPreparer(t, forge)
	h.srv.LimitUploads(int64(len(forge.diff)))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := p.Prepare(ctx, "job", pullTarget(), &phases{}); !errors.Is(err, errTooLarge) {
		t.Fatalf("err = %v, want the rejected partial archive", err)
	}
	attempts := map[string]int{}
	for _, up := range h.srv.Uploads() {
		attempts[strings.TrimPrefix(up.Name, "forgejo-claude-job-")]++
	}
	if attempts["archive.tar.gz"] != 1 || attempts["partial.tar.gz"] != 1 {
		t.Fatalf("upload attempts = %v, want one archive and one partial archive", attempts)
	}
}

func TestPrepareFallbackIncludesTheDirectoryARenameLeft(t *testing.T) {
	forge := newForge()
	p, h := newPreparer(t, forge)
	p.limit = 39_999
	target := pullTarget()
	target.Changed = []forgejo.ChangedFile{{Filename: "cmd/hello/main.go", PreviousFilename: "docs/usage.md", Status: "renamed"}}
	if _, err := p.Prepare(context.Background(), "job", target, &phases{}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"pub/.claude/rules/go.md", "pub/.editorconfig", "pub/CLAUDE.md", "pub/go.mod",
		"pub/cmd/hello/main.go", "pub/cmd/hello/go.mod", "pub/docs/a.md", "pub/docs/new.md",
		"pub/forgejo-claude-tree.txt",
	}
	if got := names(partialUpload(t, h)); !slices.Equal(got, want) {
		t.Fatalf("entries = %q, want %q: the siblings of the old path too", got, want)
	}
}

type afterRegistration struct {
	t        *testing.T
	registry *Registry
	job      string
}

func (a afterRegistration) Read([]byte) (int, error) {
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		a.registry.mu.Lock()
		registered := len(a.registry.jobs[a.job])
		a.registry.mu.Unlock()
		if registered > 0 {
			return 0, io.EOF
		}
		time.Sleep(time.Millisecond)
	}
	a.t.Error("the sibling upload never registered")
	return 0, io.EOF
}

func TestPrepareFailureLeavesUploadsForRelease(t *testing.T) {
	forge := newForge()
	p, h := newPreparer(t, forge)
	forge.archiveBody = func() io.ReadCloser { return io.NopCloser(afterRegistration{t: t, registry: h.registry, job: "job"}) }
	if _, err := p.Prepare(context.Background(), "job", pullTarget(), &phases{}); err == nil || !errors.Is(err, errSizeMismatch) {
		t.Fatalf("err = %v, want the archive failure", err)
	}
	stored := h.srv.Stored()
	if len(stored) != 1 {
		t.Fatalf("stored = %q, want the diff that made it", stored)
	}
	if err := h.registry.Release(context.Background(), "job"); err != nil {
		t.Fatal(err)
	}
	if got := h.srv.Deleted(); !slices.Equal(got, stored) {
		t.Fatalf("deleted = %q, want %q", got, stored)
	}
}

func TestFailedUploadCancelsItsSibling(t *testing.T) {
	forge := newForge()
	body := &stalling{closed: make(chan struct{}), started: make(chan struct{})}
	forge.archiveBody = func() io.ReadCloser { return body }
	forge.diffGate = body.started
	forge.diffErr = errors.New("forgejo GET /pulls/4.diff: status 500")
	p, h := newPreparer(t, forge)
	done := make(chan error, 1)
	go func() {
		_, err := p.Prepare(context.Background(), "job", pullTarget(), &phases{})
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "status 500") {
			t.Fatalf("err = %v, want the diff failure", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the stalled archive upload was not cancelled")
	}
	select {
	case <-body.closed:
	default:
		t.Fatal("the archive source was not closed")
	}
	if stored := h.srv.Stored(); len(stored) != 0 {
		t.Fatalf("stored = %q, want nothing from a cancelled upload", stored)
	}
}

func TestPanickingUploadFailsThePreparation(t *testing.T) {
	forge := newForge()
	forge.diffPanics = true
	p, _ := newPreparer(t, forge)
	_, err := p.Prepare(context.Background(), "job", pullTarget(), &phases{})
	var panicked *crash.Error
	if !errors.As(err, &panicked) {
		t.Fatalf("err = %v, want the diff upload's panic", err)
	}
	if attrs := panicked.Attrs(); attrs[1] != "runtime error: index out of range [0] with length 0" || !strings.Contains(attrs[3].(string), "workspace_test.go") {
		t.Fatalf("panic = %q, want the diff source's runtime error and its stack", attrs[1])
	}
}

func TestChoose(t *testing.T) {
	agents := forgejo.TreeEntry{Path: "AGENTS.md", Mode: "100644", Type: "blob", Size: 20}
	tree := []forgejo.TreeEntry{
		{Path: ".claude/rules/style.md", Mode: "100644", Type: "blob", Size: 5},
		agents,
		{Path: "CLAUDE.md", Mode: "100644", Type: "blob", Size: 30},
		{Path: "REVIEW.md", Mode: "120000", Type: "blob", Size: 9},
		{Path: "a.go", Mode: "100644", Type: "blob", Size: 10},
		{Path: "forgejo-claude-tree.txt", Mode: "100644", Type: "blob", Size: 1},
		{Path: "pkg", Mode: "040000", Type: "tree"},
		{Path: "pkg/big.bin", Mode: "100644", Type: "blob", Size: 500},
		{Path: "pkg/one.go", Mode: "100644", Type: "blob", Size: 40},
		{Path: "pkg/sub", Mode: "040000", Type: "tree"},
		{Path: "pkg/sub/deep.go", Mode: "100644", Type: "blob", Size: 1},
		{Path: "pkg/three.go", Mode: "100644", Type: "blob", Size: 40},
		{Path: "pkg/two.go", Mode: "100755", Type: "blob", Size: 40},
		{Path: "rustfmt.toml", Mode: "120000", Type: "blob", Size: 12},
	}
	links := map[string]forgejo.TreeEntry{"REVIEW.md": agents}
	tests := []struct {
		name      string
		changed   []string
		total     int64
		want      []string
		oversized int
		overTotal int
	}{
		{"conventions, then changed, then siblings", []string{"pkg/two.go"}, 1000, []string{".claude/rules/style.md", "CLAUDE.md", "REVIEW.md <- AGENTS.md", "pkg/two.go", "pkg/one.go", "pkg/three.go"}, 1, 0},
		{"stops before the total", []string{"pkg/two.go"}, 140, []string{".claude/rules/style.md", "CLAUDE.md", "REVIEW.md <- AGENTS.md", "pkg/two.go", "pkg/one.go"}, 1, 1},
		{"conventions count against the total", []string{"pkg/two.go"}, 20, []string{".claude/rules/style.md"}, 0, 6},
		{"a linked convention counts its target against the total", []string{"pkg/two.go"}, 50, []string{".claude/rules/style.md", "CLAUDE.md"}, 0, 5},
		{"root files for issues", nil, 1000, []string{".claude/rules/style.md", "CLAUDE.md", "REVIEW.md <- AGENTS.md", "AGENTS.md", "a.go"}, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := choose(tree, links, tt.changed, 100, tt.total)
			var got []string
			for _, m := range s.files {
				if m.path != m.blob.Path {
					got = append(got, m.path+" <- "+m.blob.Path)
					continue
				}
				got = append(got, m.path)
			}
			if !slices.Equal(got, tt.want) || s.oversized != tt.oversized || s.overTotal != tt.overTotal || s.rootOnly != (tt.changed == nil) {
				t.Fatalf("selection = %q, oversized %d, over total %d", got, s.oversized, s.overTotal)
			}
		})
	}
}

func reviewTarget() Target {
	t := pullTarget()
	t.Base = mainHead
	return t
}

func TestPrepareUploadsTheBaseBranchArchive(t *testing.T) {
	forge := newForge()
	forge.base = patternBytes(30_000)
	p, h := newPreparer(t, forge)
	ph := &phases{}
	ws, err := p.Prepare(context.Background(), "1a2b3c4d", reviewTarget(), ph)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"Fetching archive", "Uploading 3 files (70 KB+)"}; !slices.Equal(ph.titles, want) {
		t.Fatalf("phases = %q, want %q", ph.titles, want)
	}
	if len(ws.Files) != 3 || ws.Note != "" || ws.BaseSkipped != "" {
		t.Fatalf("workspace = %+v", ws)
	}
	base := ws.Files[2]
	if base.Kind != Base || base.Name != "forgejo-claude-1a2b3c4d-base.tar.gz" {
		t.Fatalf("base = %+v", base)
	}
	if !slices.Equal(slices.Sorted(slices.Values(forge.archived)), []string{head, mainHead}) || forge.baseOpens != 1 || forge.archiveOpens != 1 {
		t.Fatalf("archive requests = %q, base opens %d, head opens %d: want each archive opened once and its first response streamed into the upload", forge.archived, forge.baseOpens, forge.archiveOpens)
	}
	for _, up := range h.srv.Uploads() {
		if up.Name == base.Name && (!up.Chunked || up.ContentType != "application/gzip" || !bytes.Equal(up.Content, forge.base)) {
			t.Fatalf("base upload = chunked %v, type %q, %d bytes", up.Chunked, up.ContentType, up.Size)
		}
	}
	if err := h.registry.Release(context.Background(), "1a2b3c4d"); err != nil {
		t.Fatal(err)
	}
	if stored := h.srv.Stored(); len(stored) != 0 {
		t.Fatalf("files left after release: %q", stored)
	}
}

func TestPrepareSkipsAnOversizedBaseArchive(t *testing.T) {
	forge := newForge()
	forge.base = patternBytes(10)
	forge.baseSize = 600_000_000
	p, h := newPreparer(t, forge)
	ph := &phases{}
	ws, err := p.Prepare(context.Background(), "job", reviewTarget(), ph)
	if err != nil {
		t.Fatal(err)
	}
	want := "the base branch archive (600 MB) exceeds the 500 MB upload limit and was not uploaded"
	if len(ws.Files) != 2 || ws.Files[0].Kind != Archive || ws.BaseSkipped != want {
		t.Fatalf("workspace = %+v", ws)
	}
	if ph.titles[1] != "Uploading 2 files (40 KB+)" || forge.baseOpens != 1 || len(h.srv.Uploads()) != 2 {
		t.Fatalf("phases = %q, base opens = %d, uploads = %d", ph.titles, forge.baseOpens, len(h.srv.Uploads()))
	}
}

func TestPrepareSkipsABaseArchiveTheAPIRejects(t *testing.T) {
	forge := newForge()
	forge.base = patternBytes(50_000)
	p, h := newPreparer(t, forge)
	h.srv.LimitUploads(int64(len(forge.archive)))
	ws, err := p.Prepare(context.Background(), "job", reviewTarget(), &phases{})
	if err != nil {
		t.Fatal(err)
	}
	want := "the base branch archive exceeds the Files API upload limit and was not uploaded"
	if len(ws.Files) != 2 || ws.Files[0].Kind != Archive || ws.Files[1].Kind != Diff || ws.BaseSkipped != want || ws.Note != "" {
		t.Fatalf("workspace = %+v", ws)
	}
}

func TestPrepareSkipsABaseArchiveThatCannotBeFetched(t *testing.T) {
	forge := newForge()
	failure := &forgejo.Error{Method: "GET", Path: "/repos/owner1/pub/archive/" + mainHead + ".tar.gz", StatusCode: http.StatusBadGateway}
	forge.baseErr = failure
	p, h := newPreparer(t, forge)
	ph := &phases{}
	ws, err := p.Prepare(context.Background(), "job", reviewTarget(), ph)
	if err != nil {
		t.Fatal(err)
	}
	want := "the base branch archive could not be downloaded"
	if len(ws.Files) != 2 || ws.Files[0].Kind != Archive || ws.Files[1].Kind != Diff || ws.BaseSkipped != want || !errors.Is(ws.BaseError, failure) {
		t.Fatalf("workspace = %+v", ws)
	}
	if ph.titles[1] != "Uploading 2 files (40 KB+)" || len(h.srv.Uploads()) != 2 {
		t.Fatalf("phases = %q, uploads = %d", ph.titles, len(h.srv.Uploads()))
	}
}

func TestPrepareSkipsABaseArchiveThatFailsToUpload(t *testing.T) {
	forge := newForge()
	forge.base = patternBytes(10)
	forge.baseSize = 20
	p, h := newPreparer(t, forge)
	ws, err := p.Prepare(context.Background(), "job", reviewTarget(), &phases{})
	if err != nil {
		t.Fatal(err)
	}
	want := "the base branch archive could not be uploaded"
	if len(ws.Files) != 2 || ws.Files[0].Kind != Archive || ws.Files[1].Kind != Diff || ws.BaseSkipped != want || !errors.Is(ws.BaseError, errSizeMismatch) {
		t.Fatalf("workspace = %+v", ws)
	}
	if err := h.registry.Release(context.Background(), "job"); err != nil {
		t.Fatal(err)
	}
	if stored := h.srv.Stored(); len(stored) != 0 {
		t.Fatalf("files left after release: %q", stored)
	}
}

func TestPrepareClosesTheBaseArchiveWhenTheHeadArchiveFails(t *testing.T) {
	forge := newForge()
	forge.base = patternBytes(30_000)
	failure := &forgejo.Error{Method: "GET", Path: "/repos/owner1/pub/archive/" + head + ".tar.gz", StatusCode: http.StatusBadGateway}
	forge.archiveErr = failure
	p, h := newPreparer(t, forge)
	if _, err := p.Prepare(context.Background(), "job", reviewTarget(), &phases{}); !errors.Is(err, failure) {
		t.Fatalf("err = %v, want the head archive's failure", err)
	}
	if opens, closes := forge.baseOpens, forge.baseCloses.Load(); opens != 1 || closes != 1 {
		t.Fatalf("base archive opened %d times and closed %d, want its response closed once the head archive failed", opens, closes)
	}
	if uploads := h.srv.Uploads(); len(uploads) != 0 {
		t.Fatalf("uploads = %d, want none", len(uploads))
	}
}

func TestPrepareFailsWhenTheJobEndsWhileTheBaseArchiveIsFetched(t *testing.T) {
	forge := newForge()
	forge.baseErr = context.Canceled
	p, h := newPreparer(t, forge)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Prepare(ctx, "job", reviewTarget(), &phases{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the job's cancellation instead of a skipped base", err)
	}
	if stored := h.srv.Stored(); len(stored) != 0 {
		t.Fatalf("files stored after the job ended: %q", stored)
	}
}

func TestWorkspaceWithout(t *testing.T) {
	ws := Workspace{Files: []File{{ID: "a", Kind: Archive}, {ID: "d", Kind: Diff}, {ID: "b", Kind: Base}, {ID: "m", Kind: Memory}}, Note: "n"}
	shard := ws.Without(Base)
	if !slices.Equal(shard.IDs(), []string{"a", "d", "m"}) || shard.Note != "n" || !slices.Equal(ws.IDs(), []string{"a", "d", "b", "m"}) {
		t.Fatalf("without base = %q, original = %q", shard.IDs(), ws.IDs())
	}
}
