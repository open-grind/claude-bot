package app

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/config"
)

const unitFile = "../../deploy/forgejo-claude.service"

func unitSettings(t *testing.T, section string) map[string][]string {
	t.Helper()
	f, err := os.Open(unitFile)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	settings := map[string][]string{}
	current := ""
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		line := strings.TrimSpace(lines.Text())
		switch {
		case line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";"):
		case strings.HasPrefix(line, "["):
			current = strings.Trim(line, "[]")
		case current == section:
			key, value, ok := strings.Cut(line, "=")
			if !ok {
				t.Fatalf("malformed unit line %q", line)
			}
			settings[key] = append(settings[key], value)
		}
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	return settings
}

func TestSystemdUnitOutwaitsTheStopTimeout(t *testing.T) {
	service := unitSettings(t, "Service")
	stop := service["TimeoutStopSec"]
	if len(stop) != 1 {
		t.Fatalf("TimeoutStopSec = %q, want exactly one", stop)
	}
	got, err := time.ParseDuration(stop[0])
	if err != nil {
		t.Fatalf("TimeoutStopSec = %q, want a span both systemd and time.ParseDuration read, such as 4m55s: %v", stop[0], err)
	}
	if want := stopTimeout(config.Default().ShutdownTimeout); got < want {
		t.Fatalf("TimeoutStopSec = %s, below the bot's stop timeout %v: systemd would kill jobs that are still finalizing", stop[0], want)
	}
	if signal := service["KillSignal"]; len(signal) != 1 || signal[0] != "SIGTERM" {
		t.Fatalf("KillSignal = %q, want SIGTERM, the signal that starts the graceful shutdown", signal)
	}
}

func TestSystemdUnitIsStateless(t *testing.T) {
	service := unitSettings(t, "Service")
	for _, writable := range []string{"ReadWritePaths", "StateDirectory", "CacheDirectory", "LogsDirectory", "ConfigurationDirectory"} {
		if values, ok := service[writable]; ok {
			t.Errorf("%s = %q, want no writable paths besides the runtime directory of the sockets", writable, values)
		}
	}
	for key, want := range map[string]string{
		"ProtectSystem":           "strict",
		"ExecStart":               "/usr/local/bin/forgejo-claude serve",
		"DynamicUser":             "yes",
		"Slice":                   "apps.slice",
		"RestrictAddressFamilies": "AF_UNIX AF_INET AF_INET6",
	} {
		if got := service[key]; len(got) != 1 || got[0] != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	for _, gone := range []string{"User", "Group", "EnvironmentFile", "Environment"} {
		if values, ok := service[gone]; ok {
			t.Errorf("%s = %q, want none: DynamicUser= picks the user and the credentials come from LoadCredential=", gone, values)
		}
	}
}

func TestSystemdUnitServesTheSocketsToCaddy(t *testing.T) {
	service := unitSettings(t, "Service")
	runtime := service["RuntimeDirectory"]
	if len(runtime) != 1 {
		t.Fatalf("RuntimeDirectory = %q, want exactly one", runtime)
	}
	dir := "/run/" + runtime[0]
	cfg := config.Default()
	for name, socket := range map[string]string{"webhook": cfg.WebhookListen, "ops": cfg.OpsListen} {
		if filepath.Dir(socket) != dir {
			t.Errorf("%s socket %s lies outside the runtime directory %s", name, socket, dir)
		}
	}
	if got := service["RuntimeDirectoryMode"]; len(got) != 1 || got[0] != "0750" {
		t.Errorf("RuntimeDirectoryMode = %q, want 0750 so only the group http reaches the sockets", got)
	}
	if got, want := service["ExecStartPost"], "+/usr/bin/chgrp http "+dir; len(got) != 1 || got[0] != want {
		t.Errorf("ExecStartPost = %q, want %q", got, want)
	}
}

func TestSystemdUnitLoadsTheCredentialsTheBotReads(t *testing.T) {
	dir := t.TempDir()
	for _, line := range unitSettings(t, "Service")["LoadCredential"] {
		name, source, ok := strings.Cut(line, ":")
		if !ok || source != "/etc/forgejo-claude/credentials/"+name {
			t.Fatalf("LoadCredential=%s, want <name>:/etc/forgejo-claude/credentials/<name>", line)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.Repeat("c", 32)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := config.Load(func(name string) string {
		if name == "CREDENTIALS_DIRECTORY" {
			return dir
		}
		return ""
	})
	if err != nil {
		t.Fatalf("the credentials the unit loads do not start the bot: %v", err)
	}
	if cfg.BotToken == "" || cfg.AnthropicAPIKey == "" || cfg.WebhookSecret == "" {
		t.Fatalf("credentials = %+v", cfg.Credentials)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 3 {
		t.Fatalf("the unit loads %d credentials, want exactly bot-token, anthropic-api-key and webhook-secret", len(entries))
	}
}
