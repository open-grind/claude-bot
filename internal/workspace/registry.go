package workspace

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/anthropics/anthropic-sdk-go/v2"
)

type Registry struct {
	api  *anthropic.Client
	mu   sync.Mutex
	jobs map[string][]string
}

func NewRegistry(api *anthropic.Client) *Registry {
	return &Registry{api: api, jobs: map[string][]string{}}
}

func (r *Registry) add(job, fileID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.jobs[job] = append(r.jobs[job], fileID)
}

func (r *Registry) Release(ctx context.Context, job string) error {
	r.mu.Lock()
	ids := r.jobs[job]
	delete(r.jobs, job)
	r.mu.Unlock()
	return r.delete(ctx, job, ids)
}

func (r *Registry) Drain(ctx context.Context) error {
	r.mu.Lock()
	jobs := r.jobs
	r.jobs = map[string][]string{}
	r.mu.Unlock()
	var errs []error
	for job, ids := range jobs {
		errs = append(errs, r.delete(ctx, job, ids))
	}
	return errors.Join(errs...)
}

func (r *Registry) delete(ctx context.Context, job string, ids []string) error {
	var errs []error
	for _, id := range ids {
		_, err := r.api.Files.Delete(ctx, id, anthropic.FileDeleteParams{})
		if err == nil || statusOf(err) == http.StatusNotFound {
			continue
		}
		r.add(job, id)
		errs = append(errs, fmt.Errorf("delete %s for job %s: %s", id, job, describe(err)))
	}
	return errors.Join(errs...)
}

func describe(err error) string {
	var apierr *anthropic.Error
	if errors.As(err, &apierr) {
		return fmt.Sprintf("status %d %s (request %s)", apierr.StatusCode, apierr.Type(), apierr.RequestID)
	}
	return err.Error()
}
