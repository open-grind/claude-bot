package agent

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"

	"git.opengrind.org/open-grind/claude-bot/internal/usage"
)

const (
	maxAttempts       = 3
	maxPauses         = 10
	initialRetryDelay = 2 * time.Second
	unnamedContainer  = "unnamed"
)

type Config struct {
	Model     string
	Effort    string
	MaxTokens int64
	MaxTurns  int
	Fallbacks bool
}

func DefaultConfig() Config {
	return Config{Model: "claude-opus-5-5", Effort: "xhigh", MaxTokens: 64000, MaxTurns: 60, Fallbacks: true}
}

var ErrContainerGone = errors.New("container is gone")

type Agent struct {
	client        *anthropic.Client
	cfg           Config
	retryDelay    time.Duration
	conversations atomic.Int64
}

func New(client *anthropic.Client, cfg Config) *Agent {
	return &Agent{client: client, cfg: cfg, retryDelay: initialRetryDelay}
}

type Request struct {
	System        string
	Prefix        string
	Prompt        string
	Files         []string
	Container     string
	Tools         []Tool
	CodeExecution bool
	Citations     bool
	OnStart       func()
	OnTurn        func(Turn)
}

type Turn struct {
	Number          int
	Attempt         int
	Model           string
	Container       string
	StopReason      string
	Duration        time.Duration
	Usage           usage.Report
	Fallback        bool
	DeclinedModel   string
	DeclineCategory string
	Err             error
}

type Passage struct {
	Text    string
	Sources []string
}

type Result struct {
	Passages  []Passage
	Container string
}

type RefusalError struct {
	Category string
}

func (e *RefusalError) Error() string {
	if e.Category == "" {
		return "claude declined the request"
	}
	return "claude declined the request (" + e.Category + ")"
}

type conversation struct {
	req         Request
	tools       map[string]Tool
	toolSpecs   []anthropic.BetaToolUnionParam
	first       anthropic.BetaMessageParam
	exchanges   []exchange
	container   string
	placeholder string
}

func (a *Agent) Run(ctx context.Context, req Request) (Result, error) {
	c := &conversation{
		req:         req,
		tools:       make(map[string]Tool, len(req.Tools)),
		toolSpecs:   toolParams(req.Tools, req.CodeExecution),
		first:       firstMessage(req),
		container:   req.Container,
		placeholder: unnamedContainer + "-" + strconv.FormatInt(a.conversations.Add(1), 10),
	}
	for _, t := range req.Tools {
		c.tools[t.Name] = t
	}
	pauses := 0
	for turn := 1; turn <= a.cfg.MaxTurns; turn++ {
		if err := context.Cause(ctx); err != nil {
			return Result{}, err
		}
		msg, err := a.turn(ctx, c, turn)
		if err != nil && turn == 1 && req.Container != "" && containerGone(err) {
			return Result{}, fmt.Errorf("%w: %w", ErrContainerGone, err)
		}
		if err != nil {
			return Result{}, err
		}
		c.adoptContainer(msg)
		switch msg.StopReason {
		case anthropic.BetaStopReasonEndTurn, anthropic.BetaStopReasonStopSequence:
			return Result{Passages: answer(msg.Content), Container: c.container}, nil
		case anthropic.BetaStopReasonToolUse:
			calls := clientCalls(msg.Content)
			if len(calls) == 0 {
				return Result{}, errors.New("claude stopped for tool use without calling a client tool")
			}
			if err := context.Cause(ctx); err != nil {
				return Result{}, err
			}
			c.exchanges = append(c.exchanges, exchange{reply: msg, results: c.runTools(ctx, calls)})
			pauses = 0
		case anthropic.BetaStopReasonPauseTurn:
			if pauses++; pauses > maxPauses {
				return Result{}, fmt.Errorf("claude paused %d times in a row", maxPauses)
			}
			c.exchanges = append(c.exchanges, exchange{reply: msg})
		case anthropic.BetaStopReasonRefusal:
			return Result{}, &RefusalError{Category: string(msg.StopDetails.Category)}
		case anthropic.BetaStopReasonMaxTokens:
			return Result{}, fmt.Errorf("claude hit max_tokens (%d)", a.cfg.MaxTokens)
		case anthropic.BetaStopReasonModelContextWindowExceeded:
			return Result{}, errors.New("claude ran out of context window")
		default:
			return Result{}, fmt.Errorf("claude stopped with unexpected reason %q", msg.StopReason)
		}
	}
	return Result{}, fmt.Errorf("claude did not finish within %d turns", a.cfg.MaxTurns)
}

func firstMessage(req Request) anthropic.BetaMessageParam {
	blocks := make([]anthropic.BetaContentBlockParamUnion, 0, len(req.Files)+2)
	for _, id := range req.Files {
		blocks = append(blocks, anthropic.NewBetaContainerUploadBlock(id))
	}
	if req.Prefix != "" {
		blocks = append(blocks, anthropic.BetaContentBlockParamUnion{OfText: &anthropic.BetaTextBlockParam{
			Text:         req.Prefix,
			CacheControl: anthropic.NewBetaCacheControlEphemeralParam(),
		}})
	}
	return anthropic.NewBetaUserMessage(append(blocks, anthropic.NewBetaTextBlock(req.Prompt))...)
}

func (c *conversation) requestContainer() string {
	if c.container == "" && len(c.req.Files) > 0 {
		return c.placeholder
	}
	return c.container
}

func (c *conversation) started() {
	if c.req.OnStart != nil {
		c.req.OnStart()
	}
}

func (c *conversation) observe(t Turn) {
	if c.req.OnTurn != nil {
		c.req.OnTurn(t)
	}
}

func (c *conversation) adoptContainer(msg *anthropic.BetaMessage) {
	if msg.Container.ID != "" {
		c.container = msg.Container.ID
	}
}

func (a *Agent) params(c *conversation) anthropic.BetaMessageNewParams {
	params := anthropic.BetaMessageNewParams{
		Model:        a.cfg.Model,
		MaxTokens:    a.cfg.MaxTokens,
		System:       []anthropic.BetaTextBlockParam{{Text: c.req.System, CacheControl: anthropic.NewBetaCacheControlEphemeralParam()}},
		CacheControl: anthropic.NewBetaCacheControlEphemeralParam(),
		Thinking:     anthropic.BetaThinkingConfigParamUnion{OfAdaptive: &anthropic.BetaThinkingConfigAdaptiveParam{}},
		OutputConfig: anthropic.BetaOutputConfigParam{Effort: anthropic.BetaOutputConfigEffort(a.cfg.Effort)},
		Tools:        c.toolSpecs,
		Messages:     c.messages(),
	}
	if c.container != "" {
		params.Container = anthropic.BetaMessageNewParamsContainerUnion{OfString: anthropic.String(c.container)}
	}
	if a.cfg.Fallbacks {
		params.Fallbacks = anthropic.BetaFallbacksParamOfDefault()
		params.Betas = []anthropic.AnthropicBeta{anthropic.AnthropicBetaServerSideFallback2026_07_01}
	}
	return params
}
