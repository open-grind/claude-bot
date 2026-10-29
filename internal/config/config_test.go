package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	claudebot "git.opengrind.org/open-grind/claude-bot"
	"git.opengrind.org/open-grind/claude-bot/internal/review"
)

const (
	testToken  = "forgejo-token-0123"
	testKey    = "sk-ant-test-key-0123"
	testSecret = "0123456789abcdef0123456789abcdef"
)

func credentialsDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func validFiles() map[string]string {
	return map[string]string{botTokenFile: testToken, anthropicAPIKeyFile: testKey, webhookSecretFile: testSecret}
}

func TestDefaults(t *testing.T) {
	cfg := Default()
	want := Config{
		ForgejoURL:       "https://git.opengrind.org",
		WebhookListen:    "/run/forgejo-claude.sock",
		OpsListen:        "/run/forgejo-claude-ops.sock",
		Memory:           claudebot.Memory,
		Review:           Review{Lenses: []review.Lens{review.Correctness, review.Security, review.Conventions, review.Tests}, ShardLines: 1500, MaxShards: 3, Parallel: 6},
		Budget:           Budget{JobUSD: 25, DailyUSD: 150},
		AnthropicURL:     "https://api.anthropic.com",
		ShutdownTimeout:  2 * time.Minute,
		ProgressInterval: 3 * time.Second,
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("Default() =\n%+v\nwant\n%+v", cfg, want)
	}
}

func TestReadCredentials(t *testing.T) {
	got, err := readCredentials(credentialsDir(t, map[string]string{
		botTokenFile:        testToken + "\n",
		anthropicAPIKeyFile: testKey + " \t\r\n\n",
		webhookSecretFile:   testSecret + "\n",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if want := (Credentials{BotToken: testToken, AnthropicAPIKey: testKey, WebhookSecret: testSecret}); got != want {
		t.Fatalf("credentials = %+v, want %+v with trailing whitespace trimmed", got, want)
	}
}

func TestReadCredentialsFailures(t *testing.T) {
	without := func(name string) map[string]string {
		files := validFiles()
		delete(files, name)
		return files
	}
	with := func(name, content string) map[string]string {
		files := validFiles()
		files[name] = content
		return files
	}
	tests := []struct {
		name  string
		files map[string]string
		want  []string
		is    error
	}{
		{"missing bot token", without(botTokenFile), []string{"read credential: open ", "bot-token: "}, fs.ErrNotExist},
		{"missing API key", without(anthropicAPIKeyFile), []string{"anthropic-api-key: "}, fs.ErrNotExist},
		{"missing webhook secret", without(webhookSecretFile), []string{"webhook-secret: "}, fs.ErrNotExist},
		{"empty bot token", with(botTokenFile, ""), []string{"bot-token is empty"}, nil},
		{"blank API key", with(anthropicAPIKeyFile, " \n\n"), []string{"anthropic-api-key is empty"}, nil},
		{"short webhook secret", with(webhookSecretFile, strings.Repeat("s", 31)+"\n"), []string{"webhook-secret must be at least 32 bytes"}, nil},
		{"every file missing", nil, []string{"bot-token: ", "anthropic-api-key: ", "webhook-secret: "}, fs.ErrNotExist},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := credentialsDir(t, tt.files)
			got, err := readCredentials(dir)
			if err == nil || got != (Credentials{}) {
				t.Fatalf("credentials = %+v, err = %v, want an error and nothing read", got, err)
			}
			for _, want := range append(tt.want, dir) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err = %v, want it to contain %q", err, want)
				}
			}
			if tt.is != nil && !errors.Is(err, tt.is) {
				t.Errorf("err = %v, want %v", err, tt.is)
			}
			for _, value := range []string{testToken, testKey, testSecret, strings.Repeat("s", 31)} {
				if strings.Contains(err.Error(), value) {
					t.Errorf("err = %v leaks a credential's content", err)
				}
			}
		})
	}
}

func TestLoad(t *testing.T) {
	dir := credentialsDir(t, validFiles())
	var read []string
	cfg, err := Load(func(name string) string {
		read = append(read, name)
		return map[string]string{credentialsEnv: dir, "ANTHROPIC_API_KEY": "sk-ant-from-env"}[name]
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(read, []string{"CREDENTIALS_DIRECTORY"}) {
		t.Fatalf("read the environment variables %q, want only CREDENTIALS_DIRECTORY", read)
	}
	want := Default()
	want.Credentials = Credentials{BotToken: testToken, AnthropicAPIKey: testKey, WebhookSecret: testSecret}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("Load() =\n%+v\nwant the defaults with the credentials\n%+v", cfg, want)
	}
}

func TestLoadWithoutCredentialsDirectory(t *testing.T) {
	cfg, err := Load(func(string) string { return "" })
	if err == nil || !strings.HasPrefix(err.Error(), "CREDENTIALS_DIRECTORY is not set: ") || !reflect.DeepEqual(cfg, Config{}) {
		t.Fatalf("cfg = %+v, err = %v", cfg, err)
	}
}

func TestSmoke(t *testing.T) {
	var read []string
	getenv := func(name string) string {
		read = append(read, name)
		return map[string]string{credentialsEnv: credentialsDir(t, validFiles())}[name]
	}
	cfg, err := Smoke(getenv)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(read, []string{"LISTEN_FDS"}) {
		t.Fatalf("read the environment variables %q, want only LISTEN_FDS", read)
	}
	again, err := Smoke(getenv)
	if err != nil {
		t.Fatal(err)
	}
	for name, values := range map[string][2]string{
		"bot token":      {cfg.BotToken, again.BotToken},
		"API key":        {cfg.AnthropicAPIKey, again.AnthropicAPIKey},
		"webhook secret": {cfg.WebhookSecret, again.WebhookSecret},
	} {
		if values[0] == "" || values[0] == values[1] || slices.Contains([]string{testToken, testKey, testSecret}, values[0]) {
			t.Errorf("%s = %q, then %q; want a fresh random value each run", name, values[0], values[1])
		}
	}
	if len(cfg.WebhookSecret) < minWebhookSecret {
		t.Errorf("webhook secret is %d bytes, want at least %d", len(cfg.WebhookSecret), minWebhookSecret)
	}
	want := Default()
	want.Credentials, want.Smoke = cfg.Credentials, true
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("Smoke() =\n%+v\nwant the defaults with random credentials\n%+v", cfg, want)
	}
}

func TestSmokeRefusesSocketActivation(t *testing.T) {
	cfg, err := Smoke(func(name string) string { return map[string]string{"LISTEN_FDS": "2"}[name] })
	if err == nil || err.Error() != "LISTEN_FDS is set: a smoke run never starts under socket activation" || !reflect.DeepEqual(cfg, Config{}) {
		t.Fatalf("cfg = %+v, err = %v", cfg, err)
	}
}
