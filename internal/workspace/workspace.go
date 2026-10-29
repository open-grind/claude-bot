package workspace

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"

	"git.opengrind.org/open-grind/claude-bot/internal/crash"
	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
	"git.opengrind.org/open-grind/claude-bot/internal/memory"
	"git.opengrind.org/open-grind/claude-bot/internal/render"
)

var errOverLimit = errors.New("archive exceeds the upload limit")

const (
	MaxFileSize       = 500_000_000
	partialFileLimit  = 2_000_000
	partialTotalLimit = 100_000_000
	MaxChangedFiles   = 3000
	namePrefix        = "forgejo-claude-"
)

type Kind string

const (
	Archive Kind = "archive"
	Diff    Kind = "diff"
	Partial Kind = "partial"
	Memory  Kind = "memory"
	Base    Kind = "base"
)

type Forge interface {
	Archive(ctx context.Context, owner, repo, sha string) (io.ReadCloser, int64, error)
	PullDiff(ctx context.Context, owner, repo string, index int64) (io.ReadCloser, int64, error)
	Raw(ctx context.Context, owner, repo, path, ref string) (io.ReadCloser, int64, error)
	GitTree(ctx context.Context, owner, repo, sha string) ([]forgejo.TreeEntry, error)
	PullRequestFiles(ctx context.Context, owner, repo string, index int64, maxFiles int) ([]forgejo.ChangedFile, error)
}

type Phaser interface {
	Phase(title string)
}

type Target struct {
	Owner   string
	Repo    string
	SHA     string
	Pull    int64
	Base    string
	Changed []forgejo.ChangedFile
	Memory  []memory.File
}

type Workspace struct {
	Files       []File
	Note        string
	BaseSkipped string
	BaseError   error
}

func (w Workspace) IDs() []string {
	ids := make([]string, len(w.Files))
	for i, f := range w.Files {
		ids[i] = f.ID
	}
	return ids
}

func (w Workspace) Without(kind Kind) Workspace {
	w.Files = slices.DeleteFunc(slices.Clone(w.Files), func(f File) bool { return f.Kind == kind })
	return w
}

type Preparer struct {
	forge      Forge
	uploader   *Uploader
	limit      int64
	fileLimit  int64
	totalLimit int64
}

func NewPreparer(forge Forge, uploader *Uploader) *Preparer {
	return &Preparer{forge: forge, uploader: uploader, limit: MaxFileSize, fileLimit: partialFileLimit, totalLimit: partialTotalLimit}
}

type pending struct {
	kind   Kind
	source Source
	size   int64
	note   string
}

type uploaded struct {
	file File
	note string
	base skippedBase
}

type skippedBase struct {
	reason string
	err    error
}

func (s skippedBase) record(ws *Workspace) {
	if s.reason == "" {
		return
	}
	ws.BaseSkipped = "the base branch archive " + s.reason
	ws.BaseError = s.err
}

type baseArchive struct {
	archive *pending
	skipped skippedBase
	err     error
}

func (p *Preparer) Prepare(ctx context.Context, job string, t Target, ph Phaser) (Workspace, error) {
	ph.Phase("Fetching archive")
	baseCtx, stopBase := context.WithCancel(ctx)
	defer stopBase()
	fetching := p.fetchBase(baseCtx, job, t)
	repository, err := p.repository(ctx, job, t)
	if err != nil {
		stopBase()
		if base := <-fetching; base.archive != nil {
			base.archive.discard()
		}
		return Workspace{}, err
	}
	base := <-fetching
	if base.err != nil {
		repository.discard()
		return Workspace{}, base.err
	}
	uploads := []pending{repository}
	if t.Pull > 0 {
		uploads = append(uploads, p.diff(job, t))
	}
	if len(t.Memory) > 0 {
		uploads = append(uploads, memoryUpload(job, t.Memory))
	}
	if base.archive != nil {
		uploads = append(uploads, *base.archive)
	}
	ph.Phase(uploadingTitle(uploads))
	ws, err := p.upload(ctx, job, t, uploads)
	if err != nil {
		return Workspace{}, err
	}
	base.skipped.record(&ws)
	return ws, nil
}

func (p *Preparer) repository(ctx context.Context, job string, t Target) (pending, error) {
	up, err := p.archive(ctx, job, t, Archive, t.SHA)
	switch {
	case errors.Is(err, errOverLimit):
		return p.partial(ctx, job, t)
	case err != nil:
		return pending{}, fmt.Errorf("fetch archive: %w", err)
	}
	return up, nil
}

func (p *Preparer) fetchBase(ctx context.Context, job string, t Target) <-chan baseArchive {
	fetched := make(chan baseArchive, 1)
	go func() {
		var b baseArchive
		b.err = crash.Catch(func() error {
			b.archive, b.skipped = p.base(ctx, job, t)
			return nil
		})
		fetched <- b
	}()
	return fetched
}

func (p *Preparer) base(ctx context.Context, job string, t Target) (*pending, skippedBase) {
	if t.Base == "" {
		return nil, skippedBase{}
	}
	up, err := p.archive(ctx, job, t, Base, t.Base)
	switch {
	case errors.Is(err, errOverLimit):
		return nil, skippedBase{reason: fmt.Sprintf("(%s) exceeds the %s upload limit and was not uploaded", render.Bytes(up.size), render.Bytes(p.limit))}
	case err != nil:
		return nil, skippedBase{reason: "could not be downloaded", err: err}
	}
	return &up, skippedBase{}
}

func (p *Preparer) archive(ctx context.Context, job string, t Target, kind Kind, sha string) (pending, error) {
	body, size, err := p.forge.Archive(ctx, t.Owner, t.Repo, sha)
	if err != nil {
		return pending{}, err
	}
	if size > p.limit {
		body.Close()
		return pending{kind: kind, size: size}, errOverLimit
	}
	return pending{kind: kind, size: size, source: Source{
		Name:        fileName(job, string(kind)+".tar.gz"),
		ContentType: "application/gzip",
		Open: primed(body, size, func(ctx context.Context) (io.ReadCloser, int64, error) {
			return p.forge.Archive(ctx, t.Owner, t.Repo, sha)
		}),
	}}, nil
}

func (up pending) discard() {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if body, _, err := up.source.Open(ctx); err == nil {
		body.Close()
	}
}

func (p *Preparer) diff(job string, t Target) pending {
	return pending{kind: Diff, size: -1, source: Source{
		Name:        fileName(job, "diff.patch"),
		ContentType: "text/plain",
		Open: func(ctx context.Context) (io.ReadCloser, int64, error) {
			return p.forge.PullDiff(ctx, t.Owner, t.Repo, t.Pull)
		},
	}}
}

func memoryUpload(job string, files []memory.File) pending {
	return pending{kind: Memory, size: -1, source: Source{
		Name:        fileName(job, "memory.tar.gz"),
		ContentType: "application/gzip",
		Open: streamed(func(_ context.Context, w io.Writer) error {
			return writeMemory(w, files)
		}),
	}}
}

func writeMemory(w io.Writer, files []memory.File) error {
	return writeTarGz(w, func(tw *tar.Writer) error {
		for _, f := range files {
			if err := writeEntry(tw, f.Name, f.Content); err != nil {
				return err
			}
		}
		return nil
	})
}

func (p *Preparer) upload(ctx context.Context, job string, t Target, uploads []pending) (Workspace, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	results := make([]uploaded, len(uploads))
	var wg sync.WaitGroup
	for i, up := range uploads {
		wg.Go(func() {
			err := crash.Catch(func() error {
				var err error
				results[i], err = p.uploadOne(ctx, job, t, up)
				return err
			})
			if err != nil {
				cancel(err)
			}
		})
	}
	wg.Wait()
	if err := context.Cause(ctx); err != nil {
		return Workspace{}, err
	}
	var ws Workspace
	for _, r := range results {
		if r.base.reason != "" {
			r.base.record(&ws)
			continue
		}
		ws.Files = append(ws.Files, r.file)
		ws.Note += r.note
	}
	return ws, nil
}

func (p *Preparer) uploadOne(ctx context.Context, job string, t Target, up pending) (uploaded, error) {
	f, err := p.uploader.Upload(ctx, job, up.source)
	switch {
	case up.kind == Archive && errors.Is(err, errTooLarge):
		partial, err := p.partial(ctx, job, t)
		if err != nil {
			return uploaded{}, err
		}
		return p.uploadOne(ctx, job, t, partial)
	case up.kind == Base && err != nil && ctx.Err() == nil:
		return uploaded{base: failedBaseUpload(err)}, nil
	}
	f.Kind = up.kind
	return uploaded{file: f, note: up.note}, err
}

func failedBaseUpload(err error) skippedBase {
	if errors.Is(err, errTooLarge) {
		return skippedBase{reason: "exceeds the Files API upload limit and was not uploaded"}
	}
	return skippedBase{reason: "could not be uploaded", err: err}
}

func uploadingTitle(uploads []pending) string {
	var known int64
	var atLeast string
	for _, up := range uploads {
		if up.size < 0 {
			atLeast = "+"
			continue
		}
		known += up.size
	}
	title := "Uploading " + render.Plural(len(uploads), "file")
	if known > 0 {
		title += " (" + render.Bytes(known) + atLeast + ")"
	}
	return title
}

func fileName(job, suffix string) string {
	return namePrefix + job + "-" + suffix
}

func streamed(write func(ctx context.Context, w io.Writer) error) Opener {
	return func(ctx context.Context) (io.ReadCloser, int64, error) {
		pr, pw := io.Pipe()
		go func() {
			pw.CloseWithError(crash.Catch(func() error { return write(ctx, pw) }))
		}()
		return pr, -1, nil
	}
}

func primed(body io.ReadCloser, size int64, reopen Opener) Opener {
	var mu sync.Mutex
	return func(ctx context.Context) (io.ReadCloser, int64, error) {
		mu.Lock()
		first := body
		body = nil
		mu.Unlock()
		if first != nil {
			return first, size, nil
		}
		return reopen(ctx)
	}
}
