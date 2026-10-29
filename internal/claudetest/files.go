package claudetest

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"
)

const keptContent = 16 << 20

type Upload struct {
	ID          string
	Name        string
	ContentType string
	Expires     string
	Size        int64
	Chunked     bool
	Content     []byte
	Status      int
}

type files struct {
	uploads      []Upload
	deleted      []string
	stored       map[string]bool
	failures     []int
	deleteErrors []int
	maxSize      int64
}

func (s *Server) FailUploads(statuses ...int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files.failures = append(s.files.failures, statuses...)
}

func (s *Server) FailDeletes(statuses ...int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files.deleteErrors = append(s.files.deleteErrors, statuses...)
}

func (s *Server) LimitUploads(maxSize int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files.maxSize = maxSize
}

func (s *Server) Uploads() []Upload {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.files.uploads)
}

func (s *Server) Deleted() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.files.deleted)
}

func (s *Server) Stored() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	for _, u := range s.files.uploads {
		if s.files.stored[u.ID] {
			ids = append(ids, u.ID)
		}
	}
	return ids
}

func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	up := Upload{Chunked: slices.Contains(r.TransferEncoding, "chunked")}
	err := readForm(r, &up)
	_, _ = io.Copy(io.Discard, r.Body)
	s.mu.Lock()
	up.Status = s.uploadStatus(up, err)
	if up.Status == http.StatusOK {
		up.ID = fmt.Sprintf("file_claudetest_%d", len(s.files.uploads)+1)
		s.files.stored[up.ID] = true
	}
	s.files.uploads = append(s.files.uploads, up)
	s.mu.Unlock()
	if up.Status != http.StatusOK {
		apiError(w, up.Status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"id":%q,"type":"file","filename":%q,"mime_type":%q,"size_bytes":%d,"created_at":"2026-10-26T10:00:00Z","downloadable":false,"expires_at":"2026-10-26T11:00:00Z"}`,
		up.ID, up.Name, up.ContentType, up.Size)
}

func (s *Server) uploadStatus(up Upload, formErr error) int {
	switch {
	case len(s.files.failures) > 0:
		status := s.files.failures[0]
		s.files.failures = s.files.failures[1:]
		return status
	case formErr != nil:
		return http.StatusBadRequest
	case s.files.maxSize > 0 && up.Size > s.files.maxSize:
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusOK
}

func readForm(r *http.Request, up *Upload) error {
	mr, err := r.MultipartReader()
	if err != nil {
		return err
	}
	var order []string
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		order = append(order, part.FormName())
		switch part.FormName() {
		case "expires_in_seconds":
			value, err := io.ReadAll(part)
			if err != nil {
				return err
			}
			up.Expires = string(value)
		case "file":
			up.Name = part.FileName()
			up.ContentType, _, _ = mime.ParseMediaType(part.Header.Get("Content-Type"))
			if err := readFile(part, up); err != nil {
				return err
			}
		}
	}
	if !slices.Equal(order, []string{"expires_in_seconds", "file"}) {
		return fmt.Errorf("parts = %q, want expires_in_seconds then file", strings.Join(order, ","))
	}
	return nil
}

func readFile(part io.Reader, up *Upload) error {
	var kept bytes.Buffer
	n, err := io.CopyN(&kept, part, keptContent+1)
	if errors.Is(err, io.EOF) {
		up.Size, up.Content = n, kept.Bytes()
		return nil
	}
	if err != nil {
		return err
	}
	rest, err := io.Copy(io.Discard, part)
	up.Size = n + rest
	return err
}

func (s *Server) deleteFile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.Lock()
	s.files.deleted = append(s.files.deleted, id)
	status := http.StatusOK
	switch {
	case len(s.files.deleteErrors) > 0:
		status, s.files.deleteErrors = s.files.deleteErrors[0], s.files.deleteErrors[1:]
	case !s.files.stored[id]:
		status = http.StatusNotFound
	default:
		delete(s.files.stored, id)
	}
	s.mu.Unlock()
	if status != http.StatusOK {
		apiError(w, status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"id":%q,"type":"file_deleted"}`, id)
}

func apiError(w http.ResponseWriter, status int) {
	kind := map[int]string{
		http.StatusBadRequest:            "invalid_request_error",
		http.StatusNotFound:              "not_found_error",
		http.StatusRequestEntityTooLarge: "request_too_large",
		http.StatusTooManyRequests:       "rate_limit_error",
		529:                              "overloaded_error",
	}[status]
	if kind == "" {
		kind = "api_error"
	}
	write(w, Error(status, kind, fmt.Sprintf("claudetest %d", status)))
}
