package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"

	"git.opengrind.org/open-grind/claude-bot/internal/agent"
	"git.opengrind.org/open-grind/claude-bot/internal/command"
	"git.opengrind.org/open-grind/claude-bot/internal/config"
	"git.opengrind.org/open-grind/claude-bot/internal/dispatch"
	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
	"git.opengrind.org/open-grind/claude-bot/internal/handler"
	"git.opengrind.org/open-grind/claude-bot/internal/job"
	"git.opengrind.org/open-grind/claude-bot/internal/lru"
	"git.opengrind.org/open-grind/claude-bot/internal/metrics"
	"git.opengrind.org/open-grind/claude-bot/internal/progress"
	"git.opengrind.org/open-grind/claude-bot/internal/queue"
	"git.opengrind.org/open-grind/claude-bot/internal/ratelimit"
	"git.opengrind.org/open-grind/claude-bot/internal/usage"
	"git.opengrind.org/open-grind/claude-bot/internal/webhook"
	"git.opengrind.org/open-grind/claude-bot/internal/workspace"
)

const tokenScopes = "public-only,write:issue,write:repository,read:user"

const (
	busyPreferred = "hourglass_flowing_sand"
	busyFallback  = "confused"
	drainTimeout  = 30 * time.Second
	exitMargin    = 5 * time.Second
	mention       = "claude"
	workers       = 4
	queueSize     = 32
	userPerHour   = 10
	repoPerDay    = 50
	jobTimeout    = 45 * time.Minute
	dedupeSize    = 4096
)

func stopTimeout(shutdownTimeout time.Duration) time.Duration {
	return shutdownTimeout + dispatch.CancelGrace + queue.CancelGrace + drainTimeout + exitMargin
}

type server struct {
	shutdownTimeout time.Duration
	log             *slog.Logger
	webhook         *http.Server
	ops             *http.Server
	dispatcher      *dispatch.Dispatcher
	queue           *queue.Queue
	uploads         *workspace.Registry
}

type listeners struct {
	webhook net.Listener
	ops     net.Listener
}

func Serve(ctx context.Context, cfg config.Config, log *slog.Logger, userAgent string) error {
	ln, err := open(cfg, os.Getenv)
	if err != nil {
		return err
	}
	s, err := newServer(ctx, cfg, log, userAgent)
	if err != nil {
		ln.webhook.Close()
		ln.ops.Close()
		return err
	}
	return s.run(ctx, ln)
}

func newServer(ctx context.Context, cfg config.Config, log *slog.Logger, userAgent string) (*server, error) {
	client := forgejo.New(cfg.ForgejoURL, cfg.BotToken, userAgent)
	bot, busy := forgejo.User{}, busyFallback
	if cfg.Smoke {
		log.Warn("startup probe skipped for a smoke run: random in-memory credentials, no request to Forgejo or Anthropic, and no webhook can be signed, so no job runs")
	} else {
		var err error
		if bot, busy, err = probe(ctx, client); err != nil {
			return nil, err
		}
		log.Info("startup probe", "bot", bot.Login, "bot_id", bot.ID, "busy_reaction", busy)
	}
	q := queue.New(workers, queueSize, log)
	api := agent.NewClient(cfg.AnthropicURL, cfg.AnthropicAPIKey)
	uploads := workspace.NewRegistry(api)
	budget := usage.NewBudget(cfg.Budget.JobUSD, cfg.Budget.DailyUSD, time.Now)
	registry := metrics.New(metrics.Gauges{SpentToday: budget.SpentToday, QueueDepth: q.Pending, JobsInFlight: q.Active})
	runnerOpts := job.Options{
		Forge:    client,
		Uploads:  uploads,
		Handlers: handlers(cfg, client, api, uploads, bot.Login, log),
		Budget:   budget,
		Metrics:  registry,
		Bot:      bot,
		Site:     cfg.ForgejoURL,
		Timeout:  jobTimeout,
		Logger:   log,
	}
	d := dispatch.New(dispatch.Options{
		Forge:   client,
		Limiter: ratelimit.New(userPerHour, repoPerDay),
		Budget:  budget,
		Metrics: registry,
		Queue:   q,
		NewTask: func(j job.Job, p *progress.Tracker) queue.Task {
			return job.NewRunner(runnerOpts, j, p)
		},
		BotLogin:         bot.Login,
		BusyReaction:     busy,
		Mention:          mention,
		ProgressInterval: cfg.ProgressInterval,
		Logger:           log,
	})
	hooks := http.NewServeMux()
	hooks.Handle("POST /webhook", webhook.New(webhook.Options{
		Secret:     cfg.WebhookSecret,
		Bot:        bot,
		Mention:    mention,
		Seen:       lru.New(dedupeSize),
		Dispatcher: d,
		Logger:     log,
	}))
	ops := http.NewServeMux()
	ops.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok\n")
	})
	ops.Handle("GET /metrics", registry)
	return &server{
		shutdownTimeout: cfg.ShutdownTimeout,
		log:             log,
		webhook:         httpServer(hooks, log),
		ops:             httpServer(ops, log),
		dispatcher:      d,
		queue:           q,
		uploads:         uploads,
	}, nil
}

func httpServer(handler http.Handler, log *slog.Logger) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
}

func handlers(cfg config.Config, forge *forgejo.Client, api *anthropic.Client, uploads *workspace.Registry, bot string, log *slog.Logger) job.Handlers {
	deps := handler.Deps{
		Forge:     forge,
		Claude:    agent.New(api, agent.DefaultConfig()),
		Workspace: workspace.NewPreparer(forge, workspace.NewUploader(api, uploads, jobTimeout)),
		Memory:    cfg.Memory,
		Review:    cfg.Review,
		Bot:       bot,
		Logger:    log,
	}
	return job.Handlers{
		command.Summarize: handler.Summarize(deps),
		command.Review:    handler.Review(deps),
		command.Ask:       handler.Ask(deps),
	}
}

func (s *server) run(ctx context.Context, ln listeners) error {
	served := make(chan error, 2)
	go func() { served <- s.webhook.Serve(ln.webhook) }()
	go func() { served <- s.ops.Serve(ln.ops) }()
	s.log.Info("listening", "addr", ln.webhook.Addr().String(), "ops_addr", ln.ops.Addr().String(), "stop_timeout", stopTimeout(s.shutdownTimeout).String())
	var serveErr error
	select {
	case serveErr = <-served:
	case <-ctx.Done():
	}
	s.log.Info("shutting down", "timeout", s.shutdownTimeout.String())
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.shutdownTimeout)
	defer cancel()
	if err := s.webhook.Shutdown(shutdownCtx); err != nil {
		s.log.Warn("http shutdown", "err", err)
	}
	s.dispatcher.Shutdown(shutdownCtx)
	if err := s.queue.Shutdown(shutdownCtx); err != nil {
		s.log.Error("job shutdown incomplete", "err", err)
	}
	drainCtx, cancelDrain := context.WithTimeout(context.WithoutCancel(ctx), drainTimeout)
	defer cancelDrain()
	if err := s.uploads.Drain(drainCtx); err != nil {
		s.log.Error("upload cleanup incomplete", "err", err)
	}
	if err := s.ops.Close(); err != nil {
		s.log.Warn("ops shutdown", "err", err)
	}
	s.log.Info("stopped")
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", serveErr)
	}
	return nil
}

func probe(ctx context.Context, client *forgejo.Client) (forgejo.User, string, error) {
	bot, err := client.CurrentUser(ctx)
	if err != nil {
		return forgejo.User{}, "", fmt.Errorf("startup probe: bot account: %w", err)
	}
	if bot.IsAdmin {
		return forgejo.User{}, "", fmt.Errorf("startup probe: bot account %s is a site admin; it must be a regular user", bot.Login)
	}
	canReview, err := client.CanReview(ctx, bot.Login)
	if err != nil {
		return forgejo.User{}, "", fmt.Errorf("startup probe: review scope: %w", err)
	}
	if !canReview {
		return forgejo.User{}, "", errors.New("startup probe: the bot token lacks the write:repository scope that Forgejo requires to post pull request reviews; create a token with the scopes " + tokenScopes)
	}
	reactions, err := client.AllowedReactions(ctx)
	if err != nil {
		return forgejo.User{}, "", fmt.Errorf("startup probe: allowed reactions: %w", err)
	}
	if slices.Contains(reactions, busyPreferred) {
		return bot, busyPreferred, nil
	}
	return bot, busyFallback, nil
}
