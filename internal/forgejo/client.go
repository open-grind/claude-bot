package forgejo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/reach"
)

const (
	service             = "Forgejo"
	requestTimeout      = 30 * time.Second
	streamHeaderTimeout = 5 * time.Minute
	maxResponseBytes    = 16 << 20
	pageLimit           = 50
	maxPages            = 100
)

type Client struct {
	api       string
	token     string
	userAgent string
	http      *http.Client
	reviewing keyedLock
}

func New(baseURL, token, userAgent string) *Client {
	return &Client{
		api:       strings.TrimRight(baseURL, "/") + "/api/v1",
		token:     token,
		userAgent: userAgent,
		http: &http.Client{
			Transport: &http.Transport{
				DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
				TLSHandshakeTimeout:   10 * time.Second,
				ResponseHeaderTimeout: streamHeaderTimeout,
				IdleConnTimeout:       90 * time.Second,
				MaxIdleConnsPerHost:   8,
				ForceAttemptHTTP2:     true,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

type request struct {
	method string
	path   string
	query  url.Values
	body   any
}

func (c *Client) get(ctx context.Context, path string, out any) error {
	return c.send(ctx, request{method: http.MethodGet, path: path}, out)
}

func list[T any](ctx context.Context, c *Client, path string, maxItems int) ([]T, error) {
	items, _, err := listCounted[T](ctx, c, path, nil, maxItems)
	return items, err
}

func listCounted[T any](ctx context.Context, c *Client, path string, filter url.Values, maxItems int) ([]T, int, error) {
	var all []T
	for page := 1; page <= maxPages; page++ {
		query := url.Values{"page": {strconv.Itoa(page)}, "limit": {strconv.Itoa(pageLimit)}}
		maps.Copy(query, filter)
		var batch []T
		header, err := c.do(ctx, request{method: http.MethodGet, path: path, query: query}, &batch)
		if err != nil {
			return nil, 0, err
		}
		all = append(all, batch...)
		total, err := strconv.Atoi(header.Get("X-Total-Count"))
		counted := err == nil
		if len(batch) == 0 || len(all) >= maxItems || (counted && len(all) >= total) {
			if !counted {
				total = len(all)
			}
			return all[:min(len(all), maxItems)], max(total, len(all)), nil
		}
	}
	return nil, 0, fmt.Errorf("forgejo GET %s: more than %d pages", path, maxPages)
}

func (c *Client) send(ctx context.Context, r request, out any) error {
	_, err := c.do(ctx, r, out)
	return err
}

var errRequestTimeout = errors.New("forgejo request timed out")

func withRequestTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, timeout, errRequestTimeout)
}

func (c *Client) do(ctx context.Context, r request, out any) (http.Header, error) {
	ctx, cancel := withRequestTimeout(ctx, requestTimeout)
	defer cancel()
	resp, err := c.open(ctx, r)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body := io.LimitReader(resp.Body, maxResponseBytes)
	if out == nil || resp.StatusCode == http.StatusNoContent {
		_, _ = io.Copy(io.Discard, body)
		return resp.Header, nil
	}
	if err := json.NewDecoder(body).Decode(out); err != nil {
		return nil, fmt.Errorf("forgejo %s %s: decode response: %w", r.method, r.path, err)
	}
	return resp.Header, nil
}

func (c *Client) stream(ctx context.Context, r request) (io.ReadCloser, int64, error) {
	resp, err := c.open(ctx, r)
	if err != nil {
		return nil, 0, err
	}
	return resp.Body, resp.ContentLength, nil
}

func (c *Client) open(ctx context.Context, r request) (*http.Response, error) {
	req, err := c.newRequest(ctx, r)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("forgejo %s %s: %w", r.method, r.path, unreachable(ctx, err))
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		defer resp.Body.Close()
		return nil, newError(r, resp.StatusCode, resp.Body)
	}
	resp.Body = &reach.Body{ReadCloser: resp.Body, Mark: func(err error) error {
		if errors.Is(err, io.EOF) {
			return err
		}
		return unreachable(ctx, err)
	}}
	return resp, nil
}

func unreachable(ctx context.Context, err error) error {
	if ctx.Err() != nil && !errors.Is(context.Cause(ctx), errRequestTimeout) {
		return err
	}
	return &reach.Error{Service: service, Err: err}
}

func (c *Client) newRequest(ctx context.Context, r request) (*http.Request, error) {
	var body io.Reader
	if r.body != nil {
		data, err := json.Marshal(r.body)
		if err != nil {
			return nil, fmt.Errorf("forgejo %s %s: encode request: %w", r.method, r.path, err)
		}
		body = bytes.NewReader(data)
	}
	target := c.api + r.path
	if len(r.query) > 0 {
		target += "?" + r.query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, r.method, target, body)
	if err != nil {
		return nil, fmt.Errorf("forgejo %s %s: %w", r.method, r.path, err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if r.body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "token "+c.token)
	return req, nil
}

func endpoint(segments ...string) string {
	var b strings.Builder
	for _, s := range segments {
		b.WriteByte('/')
		b.WriteString(url.PathEscape(s))
	}
	return b.String()
}

func id(n int64) string {
	return strconv.FormatInt(n, 10)
}
