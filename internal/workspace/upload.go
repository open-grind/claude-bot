package workspace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strconv"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"git.opengrind.org/open-grind/claude-bot/internal/crash"
	"git.opengrind.org/open-grind/claude-bot/internal/retry"
)

const (
	maxAttempts    = 3
	initialBackoff = time.Second
	minExpiry      = time.Hour
	maxExpiry      = 90 * 24 * time.Hour
	expiryMargin   = 10 * time.Minute
)

var (
	errTooLarge     = errors.New("file exceeds the Files API size limit")
	errUploadEnded  = errors.New("upload ended")
	errSizeMismatch = errors.New("source size changed")
)

type Opener func(ctx context.Context) (io.ReadCloser, int64, error)

type Source struct {
	Name        string
	ContentType string
	Open        Opener
}

type File struct {
	ID   string
	Name string
	Kind Kind
}

type Uploader struct {
	api        *anthropic.Client
	registry   *Registry
	expires    string
	retryDelay time.Duration
}

func NewUploader(api *anthropic.Client, registry *Registry, jobTimeout time.Duration) *Uploader {
	return &Uploader{
		api:        api,
		registry:   registry,
		expires:    strconv.FormatInt(int64(expiry(jobTimeout)/time.Second), 10),
		retryDelay: initialBackoff,
	}
}

func expiry(jobTimeout time.Duration) time.Duration {
	return min(max(minExpiry, jobTimeout+expiryMargin), maxExpiry)
}

func (u *Uploader) Upload(ctx context.Context, job string, src Source) (File, error) {
	meta, err := u.retrying(ctx, src)
	switch {
	case statusOf(err) == http.StatusRequestEntityTooLarge:
		return File{}, fmt.Errorf("upload %s: %w", src.Name, errTooLarge)
	case err != nil:
		return File{}, fmt.Errorf("upload %s: %w", src.Name, err)
	}
	u.registry.add(job, meta.ID)
	return File{ID: meta.ID, Name: src.Name}, nil
}

func (u *Uploader) retrying(ctx context.Context, src Source) (anthropic.FileMetadata, error) {
	for attempt := 1; ; attempt++ {
		meta, err := u.send(ctx, src)
		if err == nil || attempt == maxAttempts || !retryable(ctx, err) {
			return meta, err
		}
		if err := retry.Backoff(ctx, u.retryDelay, attempt); err != nil {
			return meta, err
		}
	}
}

func (u *Uploader) send(ctx context.Context, src Source) (anthropic.FileMetadata, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	body, size, err := src.Open(ctx)
	if err != nil {
		return anthropic.FileMetadata{}, permanent(fmt.Errorf("open source: %w", err))
	}
	pr, pw := io.Pipe()
	stop := func() {
		pr.CloseWithError(errUploadEnded)
		body.Close()
	}
	defer context.AfterFunc(ctx, stop)()
	form := multipart.NewWriter(pw)
	produced := make(chan struct{})
	go func() {
		defer close(produced)
		pw.CloseWithError(crash.Catch(func() error { return u.writeForm(form, src, body, size) }))
	}()
	var meta anthropic.FileMetadata
	err = u.api.Post(ctx, "v1/files", nil, &meta, option.WithRequestBody(form.FormDataContentType(), pr), option.WithMaxRetries(0))
	stop()
	<-produced
	return meta, err
}

func (u *Uploader) writeForm(form *multipart.Writer, src Source, content io.Reader, size int64) error {
	if err := form.WriteField("expires_in_seconds", u.expires); err != nil {
		return err
	}
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": "file", "filename": src.Name}))
	header.Set("Content-Type", src.ContentType)
	part, err := form.CreatePart(header)
	if err != nil {
		return err
	}
	if err := copyExact(part, content, size); err != nil {
		return err
	}
	return form.Close()
}

func copyExact(dst io.Writer, src io.Reader, size int64) error {
	if size < 0 {
		_, err := io.Copy(dst, src)
		return err
	}
	n, err := io.CopyN(dst, src, size)
	if errors.Is(err, io.EOF) {
		return permanent(fmt.Errorf("%w: ended after %d of %d bytes", errSizeMismatch, n, size))
	}
	if err != nil {
		return err
	}
	var probe [1]byte
	extra, err := io.ReadFull(src, probe[:])
	if extra > 0 {
		return permanent(fmt.Errorf("%w: longer than %d bytes", errSizeMismatch, size))
	}
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

type permanentError struct {
	err error
}

func permanent(err error) error {
	return &permanentError{err}
}

func (e *permanentError) Error() string {
	return e.err.Error()
}

func (e *permanentError) Unwrap() error {
	return e.err
}

func retryable(ctx context.Context, err error) bool {
	var final *permanentError
	var panicked *crash.Error
	if ctx.Err() != nil || errors.As(err, &final) || errors.As(err, &panicked) {
		return false
	}
	var apierr *anthropic.Error
	if errors.As(err, &apierr) {
		s := apierr.StatusCode
		return s == http.StatusRequestTimeout || s == http.StatusConflict || s == http.StatusTooManyRequests || s >= http.StatusInternalServerError
	}
	return true
}

func statusOf(err error) int {
	var apierr *anthropic.Error
	if errors.As(err, &apierr) {
		return apierr.StatusCode
	}
	return 0
}
