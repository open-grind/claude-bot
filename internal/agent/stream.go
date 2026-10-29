package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"git.opengrind.org/open-grind/claude-bot/internal/retry"
)

const streamIdleTimeout = 5 * time.Minute

var (
	errTruncated = errors.New("stream ended before message_stop")
	errIdle      = fmt.Errorf("stream sent no event for %s", streamIdleTimeout)
)

func (a *Agent) turn(ctx context.Context, c *conversation, number int) (*anthropic.BetaMessage, error) {
	params := a.params(c)
	for attempt := 1; ; attempt++ {
		started := time.Now()
		msg, err := a.stream(ctx, params, c.started)
		elapsed := time.Since(started)
		container := cmp.Or(msg.Container.ID, c.requestContainer())
		declined, category := firstDecline(msg.Content)
		c.observe(Turn{
			Number:          number,
			Attempt:         attempt,
			Model:           string(msg.Model),
			Container:       container,
			StopReason:      string(msg.StopReason),
			Duration:        elapsed,
			Usage:           turnUsage(msg, elapsed, container),
			Fallback:        declined != "" || servedByFallback(msg.Usage.Iterations),
			DeclinedModel:   declined,
			DeclineCategory: category,
			Err:             err,
		})
		if err == nil {
			return msg, nil
		}
		if attempt == maxAttempts || !retryable(ctx, err) {
			return nil, fmt.Errorf("claude turn %d: %w", number, err)
		}
		if err := retry.Backoff(ctx, a.retryDelay, attempt); err != nil {
			return nil, fmt.Errorf("claude turn %d: %w", number, err)
		}
	}
}

func (a *Agent) stream(ctx context.Context, params anthropic.BetaMessageNewParams, started func()) (*anthropic.BetaMessage, error) {
	ctx, abort := context.WithCancelCause(ctx)
	defer abort(nil)
	idle := time.AfterFunc(streamIdleTimeout, func() { abort(errIdle) })
	defer idle.Stop()
	s := a.client.Beta.Messages.NewStreaming(ctx, params, option.WithMiddleware(keepAlive(idle)))
	defer s.Close()
	msg := &anthropic.BetaMessage{}
	stopped := false
	for s.Next() {
		event := s.Current()
		if err := msg.Accumulate(event); err != nil {
			return msg, fmt.Errorf("accumulate stream: %w", err)
		}
		if event.Type == "message_start" {
			started()
		}
		stopped = stopped || event.Type == "message_stop"
	}
	if err := s.Err(); err != nil {
		if errors.Is(context.Cause(ctx), errIdle) {
			return msg, errIdle
		}
		var apierr *anthropic.Error
		if errors.As(err, &apierr) && apierr.StatusCode == http.StatusOK {
			return msg, fmt.Errorf("stream error: %w", err)
		}
		return msg, err
	}
	if !stopped {
		return msg, errTruncated
	}
	return msg, nil
}

func retryable(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	var apierr *anthropic.Error
	if !errors.As(err, &apierr) {
		return true
	}
	switch status := apierr.StatusCode; {
	case status == http.StatusOK:
		return apierr.Type() == anthropic.ErrorTypeOverloadedError || apierr.Type() == anthropic.ErrorTypeAPIError
	case status == http.StatusRequestTimeout, status == http.StatusConflict, status >= http.StatusInternalServerError:
		return true
	}
	return false
}

func keepAlive(idle *time.Timer) option.Middleware {
	return func(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
		res, err := next(req)
		if err == nil {
			idle.Reset(streamIdleTimeout)
			res.Body = &activeBody{ReadCloser: res.Body, idle: idle}
		}
		return res, err
	}
}

type activeBody struct {
	io.ReadCloser
	idle *time.Timer
}

func (b *activeBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.idle.Reset(streamIdleTimeout)
	}
	return n, err
}

func containerGone(err error) bool {
	var apierr *anthropic.Error
	if !errors.As(err, &apierr) {
		return false
	}
	switch apierr.StatusCode {
	case http.StatusNotFound, http.StatusGone:
		return true
	case http.StatusBadRequest:
		return strings.Contains(strings.ToLower(apierr.RawJSON()), "container")
	}
	return false
}
