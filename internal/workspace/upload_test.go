package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/agent"
	"git.opengrind.org/open-grind/claude-bot/internal/claudetest"
	"git.opengrind.org/open-grind/claude-bot/internal/crash"
)

type harness struct {
	srv      *claudetest.Server
	registry *Registry
	uploader *Uploader
}

func newHarness(t *testing.T, jobTimeout time.Duration) harness {
	t.Helper()
	srv := claudetest.New(t)
	api := agent.NewClient(srv.URL, "sk-ant-test")
	registry := NewRegistry(api)
	uploader := NewUploader(api, registry, jobTimeout)
	uploader.retryDelay = time.Millisecond
	return harness{srv: srv, registry: registry, uploader: uploader}
}

type pattern struct {
	n   int64
	off int64
}

func (p *pattern) Read(b []byte) (int, error) {
	if p.off >= p.n {
		return 0, io.EOF
	}
	n := int(min(int64(len(b)), p.n-p.off))
	for i := range n {
		b[i] = byte((p.off + int64(i)) % 251)
	}
	p.off += int64(n)
	return n, nil
}

func patternBytes(n int64) []byte {
	data, _ := io.ReadAll(&pattern{n: n})
	return data
}

type opener struct {
	opens  atomic.Int32
	closes atomic.Int32
	open   func(attempt int) (io.Reader, int64, error)
}

func (o *opener) source(name string) Source {
	return Source{Name: name, ContentType: "application/gzip", Open: func(context.Context) (io.ReadCloser, int64, error) {
		r, size, err := o.open(int(o.opens.Add(1)))
		if err != nil {
			return nil, 0, err
		}
		return closer{Reader: r, closes: &o.closes}, size, nil
	}}
}

type closer struct {
	io.Reader
	closes *atomic.Int32
}

func (c closer) Close() error {
	c.closes.Add(1)
	return nil
}

func fixed(data []byte, size int64) *opener {
	return &opener{open: func(int) (io.Reader, int64, error) { return bytes.NewReader(data), size, nil }}
}

func TestUploadStreamsTheSource(t *testing.T) {
	tests := []struct {
		name       string
		jobTimeout time.Duration
		size       int64
		expires    string
	}{
		{"short job keeps the one hour minimum", 30 * time.Minute, 1 << 20, "3600"},
		{"long job outlives its timeout", 2 * time.Hour, 1 << 20, "7800"},
		{"huge job timeout is capped at the API maximum", 2200 * time.Hour, 1 << 20, "7776000"},
		{"unknown size", time.Minute, -1, "3600"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, tt.jobTimeout)
			data := patternBytes(1 << 20)
			src := fixed(data, tt.size)
			f, err := h.uploader.Upload(context.Background(), "job1", src.source("forgejo-claude-job1-archive.tar.gz"))
			if err != nil {
				t.Fatal(err)
			}
			uploads := h.srv.Uploads()
			if len(uploads) != 1 {
				t.Fatalf("uploads = %d", len(uploads))
			}
			up := uploads[0]
			if f.ID != up.ID || f.Name != "forgejo-claude-job1-archive.tar.gz" || up.Size != int64(len(data)) {
				t.Fatalf("file = %+v, upload = %+v", f, up)
			}
			if up.Name != f.Name || up.ContentType != "application/gzip" || up.Expires != tt.expires || !bytes.Equal(up.Content, data) {
				t.Fatalf("upload = name %q type %q expires %q, %d bytes", up.Name, up.ContentType, up.Expires, len(up.Content))
			}
			if !up.Chunked {
				t.Fatal("upload was not streamed")
			}
			if src.opens.Load() != 1 || src.closes.Load() != 1 {
				t.Fatalf("opens = %d, closes = %d", src.opens.Load(), src.closes.Load())
			}
		})
	}
}

func TestUploadRetriesByReopeningTheSource(t *testing.T) {
	h := newHarness(t, time.Minute)
	h.srv.FailUploads(http.StatusInternalServerError, 529)
	data := patternBytes(70_000)
	src := fixed(data, int64(len(data)))
	if _, err := h.uploader.Upload(context.Background(), "job1", src.source("a.tar.gz")); err != nil {
		t.Fatal(err)
	}
	uploads := h.srv.Uploads()
	if len(uploads) != 3 || src.opens.Load() != 3 || src.closes.Load() != 3 {
		t.Fatalf("uploads = %d, opens = %d, closes = %d", len(uploads), src.opens.Load(), src.closes.Load())
	}
	for i, up := range uploads {
		if up.Size != int64(len(data)) || !bytes.Equal(up.Content, data) {
			t.Fatalf("attempt %d sent %d of %d bytes", i+1, up.Size, len(data))
		}
	}
}

func TestUploadRetryPolicy(t *testing.T) {
	tests := []struct {
		name     string
		failures []int
		attempts int
		fails    bool
	}{
		{"rate limited then accepted", []int{http.StatusTooManyRequests}, 2, false},
		{"timeouts and conflicts are retried", []int{http.StatusRequestTimeout, http.StatusConflict}, 3, false},
		{"bounded", slices.Repeat([]int{http.StatusInternalServerError}, maxAttempts+1), maxAttempts, true},
		{"client error is final", []int{http.StatusBadRequest}, 1, true},
		{"auth error is final", []int{http.StatusUnauthorized}, 1, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, time.Minute)
			h.srv.FailUploads(tt.failures...)
			src := fixed([]byte("data"), 4)
			_, err := h.uploader.Upload(context.Background(), "job1", src.source("a.tar.gz"))
			if (err != nil) != tt.fails || int(src.opens.Load()) != tt.attempts || len(h.srv.Uploads()) != tt.attempts {
				t.Fatalf("err = %v after %d opens and %d uploads, want %d attempts", err, src.opens.Load(), len(h.srv.Uploads()), tt.attempts)
			}
		})
	}
}

func TestUploadTooLarge(t *testing.T) {
	h := newHarness(t, time.Minute)
	h.srv.LimitUploads(100)
	_, err := h.uploader.Upload(context.Background(), "job1", fixed(patternBytes(101), 101).source("a.tar.gz"))
	if !errors.Is(err, errTooLarge) || len(h.srv.Uploads()) != 1 {
		t.Fatalf("err = %v after %d uploads, want errTooLarge without retries", err, len(h.srv.Uploads()))
	}
}

func TestUploadSizeMismatchIsNotRetried(t *testing.T) {
	for _, tt := range []struct {
		name string
		data []byte
		want string
	}{
		{"shorter", patternBytes(90), "ended after 90 of 100 bytes"},
		{"longer", patternBytes(110), "longer than 100 bytes"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, time.Minute)
			src := fixed(tt.data, 100)
			_, err := h.uploader.Upload(context.Background(), "job1", src.source("a.tar.gz"))
			if !errors.Is(err, errSizeMismatch) || !strings.Contains(err.Error(), tt.want) || src.opens.Load() != 1 {
				t.Fatalf("err = %v after %d opens", err, src.opens.Load())
			}
		})
	}
}

func TestUploadOpenFailureIsNotRetried(t *testing.T) {
	h := newHarness(t, time.Minute)
	src := &opener{open: func(int) (io.Reader, int64, error) { return nil, 0, errors.New("forgejo GET /archive: status 404") }}
	_, err := h.uploader.Upload(context.Background(), "job1", src.source("a.tar.gz"))
	if err == nil || !strings.Contains(err.Error(), "open source: forgejo GET /archive: status 404") || src.opens.Load() != 1 || len(h.srv.Uploads()) != 0 {
		t.Fatalf("err = %v after %d opens", err, src.opens.Load())
	}
}

type panicking struct{}

func (panicking) Read([]byte) (int, error) {
	var chunks [][]byte
	return len(chunks[1]), nil
}

func TestUploadPanicIsAFinalError(t *testing.T) {
	tests := []struct {
		name string
		open func(opens *atomic.Int32) Opener
	}{
		{"reading the source", func(opens *atomic.Int32) Opener {
			return func(context.Context) (io.ReadCloser, int64, error) {
				opens.Add(1)
				return io.NopCloser(panicking{}), 10, nil
			}
		}},
		{"streaming the source", func(opens *atomic.Int32) Opener {
			return streamed(func(_ context.Context, w io.Writer) error {
				opens.Add(1)
				_, err := io.Copy(w, panicking{})
				return err
			})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, time.Minute)
			var opens atomic.Int32
			_, err := h.uploader.Upload(context.Background(), "job1", Source{Name: "a.tar.gz", ContentType: "application/gzip", Open: tt.open(&opens)})
			var panicked *crash.Error
			if !errors.As(err, &panicked) || !strings.HasPrefix(err.Error(), "upload a.tar.gz: ") || opens.Load() != 1 {
				t.Fatalf("err = %v after %d opens, want the panic as an error without a retry", err, opens.Load())
			}
			if attrs := panicked.Attrs(); attrs[1] != "runtime error: index out of range [1] with length 0" {
				t.Fatalf("panic = %q", attrs[1])
			}
		})
	}
}

type stalling struct {
	sent    bool
	once    sync.Once
	closed  chan struct{}
	started chan struct{}
}

func (s *stalling) Read(p []byte) (int, error) {
	if !s.sent {
		s.sent = true
		close(s.started)
		return copy(p, "partial"), nil
	}
	<-s.closed
	return 0, errors.New("read on closed body")
}

func (s *stalling) Close() error {
	s.once.Do(func() { close(s.closed) })
	return nil
}

func TestCancelledUploadStopsTheStream(t *testing.T) {
	h := newHarness(t, time.Minute)
	body := &stalling{closed: make(chan struct{}), started: make(chan struct{})}
	src := Source{Name: "a.tar.gz", ContentType: "application/gzip", Open: func(context.Context) (io.ReadCloser, int64, error) {
		return body, -1, nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := h.uploader.Upload(ctx, "job1", src)
		done <- err
	}()
	<-body.started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want cancellation", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cancelled upload did not return")
	}
	select {
	case <-body.closed:
	default:
		t.Fatal("source was not closed")
	}
	if err := h.registry.Drain(context.Background()); err != nil || len(h.srv.Deleted()) != 0 {
		t.Fatalf("drain = %v, deleted %v: a cancelled upload registers nothing", err, h.srv.Deleted())
	}
}

func TestUploadErrorNamesTheFile(t *testing.T) {
	h := newHarness(t, time.Minute)
	h.srv.FailUploads(http.StatusBadRequest)
	_, err := h.uploader.Upload(context.Background(), "job1", fixed([]byte("x"), 1).source("forgejo-claude-job1-diff.patch"))
	if want := fmt.Sprintf("upload %s: ", "forgejo-claude-job1-diff.patch"); err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Fatalf("err = %v", err)
	}
}
