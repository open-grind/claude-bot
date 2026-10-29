package config

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	claudebot "git.opengrind.org/open-grind/claude-bot"
	"git.opengrind.org/open-grind/claude-bot/internal/review"
)

var forgejoURL = "https://git.opengrind.org"

const (
	credentialsEnv      = "CREDENTIALS_DIRECTORY"
	listenFDsEnv        = "LISTEN_FDS"
	botTokenFile        = "bot-token"
	anthropicAPIKeyFile = "anthropic-api-key"
	webhookSecretFile   = "webhook-secret"
	minWebhookSecret    = 32
)

type Config struct {
	Credentials

	ForgejoURL       string
	WebhookListen    string
	OpsListen        string
	Memory           fs.FS
	Review           Review
	Budget           Budget
	AnthropicURL     string
	ShutdownTimeout  time.Duration
	ProgressInterval time.Duration
	Smoke            bool
}

type Credentials struct {
	BotToken        string
	AnthropicAPIKey string
	WebhookSecret   string
}

type Review struct {
	Lenses     []review.Lens
	ShardLines int
	MaxShards  int
	Parallel   int
}

type Budget struct {
	JobUSD   float64
	DailyUSD float64
}

func Default() Config {
	return Config{
		ForgejoURL:       forgejoURL,
		WebhookListen:    "/run/forgejo-claude.sock",
		OpsListen:        "/run/forgejo-claude-ops.sock",
		Memory:           claudebot.Memory,
		Review:           Review{Lenses: review.Lenses(), ShardLines: 1500, MaxShards: 3, Parallel: 6},
		Budget:           Budget{JobUSD: 25, DailyUSD: 150},
		AnthropicURL:     "https://api.anthropic.com",
		ShutdownTimeout:  2 * time.Minute,
		ProgressInterval: 3 * time.Second,
	}
}

func Load(getenv func(string) string) (Config, error) {
	credentials, err := readCredentials(getenv(credentialsEnv))
	if err != nil {
		return Config{}, err
	}
	cfg := Default()
	cfg.Credentials = credentials
	return cfg, nil
}

func Smoke(getenv func(string) string) (Config, error) {
	if getenv(listenFDsEnv) != "" {
		return Config{}, fmt.Errorf("%s is set: a smoke run never starts under socket activation", listenFDsEnv)
	}
	cfg := Default()
	cfg.Credentials = Credentials{BotToken: rand.Text(), AnthropicAPIKey: rand.Text(), WebhookSecret: rand.Text() + rand.Text()}
	cfg.Smoke = true
	return cfg, nil
}

func readCredentials(dir string) (Credentials, error) {
	if dir == "" {
		return Credentials{}, fmt.Errorf("%s is not set: run forgejo-claude from its systemd unit, whose LoadCredential= lines provide %s, %s and %s", credentialsEnv, botTokenFile, anthropicAPIKeyFile, webhookSecretFile)
	}
	var errs []error
	read := func(name string) string {
		value, err := readCredential(filepath.Join(dir, name))
		errs = append(errs, err)
		return value
	}
	c := Credentials{
		BotToken:        read(botTokenFile),
		AnthropicAPIKey: read(anthropicAPIKeyFile),
		WebhookSecret:   read(webhookSecretFile),
	}
	if c.WebhookSecret != "" && len(c.WebhookSecret) < minWebhookSecret {
		errs = append(errs, fmt.Errorf("credential %s must be at least %d bytes", filepath.Join(dir, webhookSecretFile), minWebhookSecret))
	}
	if err := errors.Join(errs...); err != nil {
		return Credentials{}, err
	}
	return c, nil
}

func readCredential(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read credential: %w", err)
	}
	value := strings.TrimRightFunc(string(data), unicode.IsSpace)
	if value == "" {
		return "", fmt.Errorf("credential %s is empty", path)
	}
	return value, nil
}
