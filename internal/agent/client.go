package agent

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"git.opengrind.org/open-grind/claude-bot/internal/reach"
)

const (
	responseHeaderTimeout = 10 * time.Minute
	sdkRetries            = 2
	service               = "the Claude API"
)

func NewClient(baseURL, apiKey string) *anthropic.Client {
	client := anthropic.NewClient(
		option.WithoutEnvironmentDefaults(),
		option.WithBaseURL(baseURL),
		option.WithAPIKey(apiKey),
		option.WithHTTPClient(&http.Client{Transport: reachability{base: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: responseHeaderTimeout,
			IdleConnTimeout:       90 * time.Second,
			ForceAttemptHTTP2:     true,
		}}}),
		option.WithMaxRetries(sdkRetries),
		option.WithoutOpenTelemetry(),
	)
	return &client
}

type reachability struct {
	base http.RoundTripper
}

func (t reachability) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	res, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, markUnreachable(ctx, err, connectFailed)
	}
	res.Body = &reach.Body{ReadCloser: res.Body, Mark: func(err error) error {
		return markUnreachable(ctx, err, connectionLost)
	}}
	return res, nil
}

func markUnreachable(ctx context.Context, err error, network func(error) bool) error {
	if ctx.Err() != nil || !network(err) {
		return err
	}
	return &reach.Error{Service: service, Err: err}
}

func connectFailed(err error) bool {
	var dns *net.DNSError
	var op *net.OpError
	return errors.As(err, &dns) || errors.As(err, &op) && (op.Op == "dial" || op.Op == "proxyconnect")
}

func connectionLost(err error) bool {
	var op *net.OpError
	return errors.As(err, &op)
}
