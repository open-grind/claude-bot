package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"git.opengrind.org/open-grind/claude-bot/internal/app"
	"git.opengrind.org/open-grind/claude-bot/internal/config"
)

const forcedExit = 1

const usage = `Usage: forgejo-claude [command] [flags]

Commands:
  serve     run the bot (default)
  version   print the version
  help      show this help

serve flags:
  --webhook-socket <addr>  serve POST /webhook on a unix socket path or host:port
                           (default /run/forgejo-claude.sock)
  --ops-socket <addr>      serve /healthz and /metrics on a unix socket path or
                           host:port (default /run/forgejo-claude-ops.sock)
  --smoke                  start with random in-memory credentials, contact
                           neither Forgejo nor Anthropic and run no jobs

Under systemd socket activation (LISTEN_PID, LISTEN_FDS, LISTEN_FDNAMES), serve
takes the sockets named webhook and ops instead of the socket flags. It reads
the files bot-token, anthropic-api-key and webhook-secret from
$CREDENTIALS_DIRECTORY, which systemd's LoadCredential= sets; --smoke reads
none of them and refuses to start when LISTEN_FDS is set.
`

func main() {
	ctx, cancel := context.WithCancel(context.Background())
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	go escalate(signals, cancel, func(sig os.Signal) {
		slog.New(slog.NewJSONHandler(os.Stderr, nil)).Error("forced exit", "signal", sig.String(), "code", forcedExit)
		os.Exit(forcedExit)
	})
	code := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)
	signal.Stop(signals)
	os.Exit(code)
}

func escalate(signals <-chan os.Signal, interrupt func(), force func(os.Signal)) {
	<-signals
	interrupt()
	force(<-signals)
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	command, extra := "serve", args
	if len(args) > 0 {
		command, extra = args[0], args[1:]
	}
	var action func() int
	switch command {
	case "serve":
		flags, rest, err := parseServe(extra)
		if err != nil {
			fmt.Fprintf(stderr, "serve: %v\n\n%s", err, usage)
			return 2
		}
		extra = rest
		action = func() int { return serve(ctx, flags, getenv, stderr) }
	case "version":
		action = func() int {
			fmt.Fprintf(stdout, "forgejo-claude %s (%s)\n", version(), goVersion())
			return 0
		}
	case "help", "-h", "--help":
		action = func() int {
			fmt.Fprint(stdout, usage)
			return 0
		}
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n%s", command, usage)
		return 2
	}
	if len(extra) > 0 {
		fmt.Fprintf(stderr, "%s takes no arguments\n\n%s", command, usage)
		return 2
	}
	return action()
}

type serveFlags struct {
	webhookSocket string
	opsSocket     string
	smoke         bool
}

func parseServe(args []string) (serveFlags, []string, error) {
	defaults := config.Default()
	var f serveFlags
	set := flag.NewFlagSet("serve", flag.ContinueOnError)
	set.SetOutput(io.Discard)
	set.StringVar(&f.webhookSocket, "webhook-socket", defaults.WebhookListen, "")
	set.StringVar(&f.opsSocket, "ops-socket", defaults.OpsListen, "")
	set.BoolVar(&f.smoke, "smoke", false, "")
	err := set.Parse(args)
	return f, set.Args(), err
}

func serve(ctx context.Context, flags serveFlags, getenv func(string) string, stderr io.Writer) int {
	log := slog.New(slog.NewJSONHandler(stderr, nil))
	load := config.Load
	if flags.smoke {
		load = config.Smoke
	}
	cfg, err := load(getenv)
	if err != nil {
		log.Error("cannot start", "err", err)
		return 1
	}
	cfg.WebhookListen, cfg.OpsListen = flags.webhookSocket, flags.opsSocket
	log.Info("starting", "version", version())
	if err := app.Serve(ctx, cfg, log, userAgent()); err != nil {
		log.Error("serve failed", "err", err)
		return 1
	}
	return 0
}

func userAgent() string {
	return "forgejo-claude/" + version()
}

func version() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return "devel"
}

func goVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		return info.GoVersion
	}
	return "unknown go version"
}
