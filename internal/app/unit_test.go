package app

import (
	"bufio"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/config"
)

const (
	deployDir   = "../../deploy"
	serviceUnit = "forgejo-claude.service"
)

func unitFile(t *testing.T, name string) map[string]map[string][]string {
	t.Helper()
	f, err := os.Open(filepath.Join(deployDir, name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sections := map[string]map[string][]string{}
	current := ""
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		line := strings.TrimSpace(lines.Text())
		switch {
		case line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";"):
		case strings.HasPrefix(line, "["):
			current = strings.Trim(line, "[]")
			sections[current] = map[string][]string{}
		default:
			key, value, ok := strings.Cut(line, "=")
			if !ok || current == "" {
				t.Fatalf("malformed line %q in %s", line, name)
			}
			sections[current][key] = append(sections[current][key], value)
		}
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	return sections
}

func unitSettings(t *testing.T, section string) map[string][]string {
	t.Helper()
	return unitFile(t, serviceUnit)[section]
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
	if signal := service["KillSignal"]; len(signal) > 1 || len(signal) == 1 && signal[0] != "SIGTERM" {
		t.Fatalf("KillSignal = %q, want systemd's default SIGTERM, the signal that starts the graceful shutdown", signal)
	}
}

func TestSystemdUnitIsStateless(t *testing.T) {
	service := unitSettings(t, "Service")
	for _, writable := range []string{"ReadWritePaths", "StateDirectory", "CacheDirectory", "LogsDirectory", "ConfigurationDirectory", "RuntimeDirectory"} {
		if values := service[writable]; strings.Join(values, "") != "" {
			t.Errorf("%s = %q, want no writable paths: the budget stays in memory and the sockets come from the socket units", writable, values)
		}
	}
	for key, want := range map[string]string{
		"Type":                    "exec",
		"ProtectSystem":           "strict",
		"ExecStart":               "/usr/local/bin/forgejo-claude serve",
		"DynamicUser":             "yes",
		"PrivateUsers":            "yes",
		"NoExecPaths":             "/",
		"ExecPaths":               "/usr/local/bin/forgejo-claude",
		"RestrictAddressFamilies": "AF_INET AF_INET6",
	} {
		if got := service[key]; len(got) != 1 || got[0] != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	for _, hidden := range []string{"/var:ro", "/srv:ro", "/run:ro"} {
		if !slices.Contains(service["TemporaryFileSystem"], hidden) {
			t.Errorf("TemporaryFileSystem = %q, want %s", service["TemporaryFileSystem"], hidden)
		}
	}
	if env := service["Environment"]; len(env) > 1 || len(env) == 1 && !strings.HasPrefix(env[0], "GOMEMLIMIT=") {
		t.Errorf("Environment = %q, want at most GOMEMLIMIT", env)
	}
	for _, gone := range []string{"User", "Group", "EnvironmentFile", "RuntimeDirectoryMode", "ExecStartPost"} {
		if values, ok := service[gone]; ok {
			t.Errorf("%s = %q, want none: DynamicUser= picks the user, the credentials come from LoadCredential= and the sockets from the socket units", gone, values)
		}
	}
	for _, limit := range []string{"MemoryMax", "TasksMax", "CPUQuota"} {
		if got := service[limit]; len(got) != 1 || got[0] == "" {
			t.Errorf("%s = %q, want exactly one limit", limit, got)
		}
	}
}

func TestSystemdUnitTakesItsSocketsFromTheSocketUnits(t *testing.T) {
	service := unitFile(t, serviceUnit)
	if install, ok := service["Install"]; ok {
		t.Errorf("[Install] = %q in %s, want none: only the socket units are enabled", install, serviceUnit)
	}
	cfg := config.Default()
	want := map[string]map[string]string{
		"forgejo-claude-webhook.socket": {"ListenStream": cfg.WebhookListen, "FileDescriptorName": webhookFD, "SocketUser": "root", "SocketGroup": "http", "SocketMode": "0660", "Service": serviceUnit},
		"forgejo-claude-ops.socket":     {"ListenStream": cfg.OpsListen, "FileDescriptorName": opsFD, "SocketUser": "root", "SocketGroup": "root", "SocketMode": "0600", "Service": serviceUnit},
	}
	sockets, err := filepath.Glob(filepath.Join(deployDir, "*.socket"))
	if err != nil {
		t.Fatal(err)
	}
	for i, path := range sockets {
		sockets[i] = filepath.Base(path)
	}
	inherited := strings.Fields(strings.Join(service["Service"]["Sockets"], " "))
	slices.Sort(sockets)
	slices.Sort(inherited)
	if len(sockets) != len(want) || !slices.Equal(inherited, sockets) {
		t.Fatalf("Sockets= %q, socket units %q, want the service to inherit exactly %d socket units", inherited, sockets, len(want))
	}
	for name, settings := range want {
		unit := unitFile(t, name)
		for key, value := range settings {
			if got := unit["Socket"][key]; len(got) != 1 || got[0] != value {
				t.Errorf("%s: %s = %q, want %q", name, key, got, value)
			}
		}
		if got := unit["Install"]["WantedBy"]; len(got) != 1 || got[0] != "sockets.target" {
			t.Errorf("%s: WantedBy = %q, want sockets.target", name, got)
		}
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
