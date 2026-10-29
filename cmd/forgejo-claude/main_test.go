package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/config"
)

func execute(args []string, vars map[string]string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), args, func(name string) string { return vars[name] }, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestCommands(t *testing.T) {
	tests := []struct {
		name   string
		args   []string
		code   int
		stdout string
		stderr string
	}{
		{"version", []string{"version"}, 0, "forgejo-claude ", ""},
		{"help", []string{"help"}, 0, usage, ""},
		{"help flag", []string{"-h"}, 0, usage, ""},
		{"long help flag", []string{"--help"}, 0, usage, ""},
		{"unknown", []string{"deploy"}, 2, "", `unknown command "deploy"` + "\n\n" + usage},
		{"the removed secret command", []string{"secret", "owner1/pub"}, 2, "", `unknown command "secret"`},
		{"the removed config flag", []string{"-config", "/etc/forgejo-claude/config.toml"}, 2, "", `unknown command "-config"`},
		{"serve with an argument", []string{"serve", "extra"}, 2, "", "serve takes no arguments\n\n" + usage},
		{"serve with an argument after a flag", []string{"serve", "--smoke", "extra"}, 2, "", "serve takes no arguments\n\n" + usage},
		{"serve with an unknown flag", []string{"serve", "--skip-startup-probe"}, 2, "", "serve: flag provided but not defined: -skip-startup-probe\n\n" + usage},
		{"serve with a flag missing its value", []string{"serve", "--ops-socket"}, 2, "", "serve: flag needs an argument: -ops-socket\n\n" + usage},
		{"a serve flag before the command", []string{"--smoke"}, 2, "", `unknown command "--smoke"`},
		{"version with an argument", []string{"version", "now"}, 2, "", "version takes no arguments\n\n" + usage},
		{"help with an argument", []string{"help", "serve"}, 2, "", "help takes no arguments\n\n" + usage},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, out, errOut := execute(tt.args, nil)
			if code != tt.code || !strings.Contains(out, tt.stdout) || !strings.Contains(errOut, tt.stderr) || (tt.stdout == "") != (out == "") || (tt.stderr == "") != (errOut == "") {
				t.Fatalf("exit %d, stdout %q, stderr %q; want %d, %q, %q", code, out, errOut, tt.code, tt.stdout, tt.stderr)
			}
		})
	}
}

func TestServeNeedsCredentials(t *testing.T) {
	empty := t.TempDir()
	short := t.TempDir()
	for name, content := range map[string]string{"bot-token": "token\n", "anthropic-api-key": "sk-ant-cli-test\n", "webhook-secret": "too-short-cli-secret\n"} {
		if err := os.WriteFile(filepath.Join(short, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name string
		args []string
		vars map[string]string
		want []string
	}{
		{"no credentials directory", nil, nil, []string{`"msg":"cannot start"`, "CREDENTIALS_DIRECTORY is not set"}},
		{"serve without credentials directory", []string{"serve"}, nil, []string{"CREDENTIALS_DIRECTORY is not set"}},
		{"empty credentials directory", nil, map[string]string{"CREDENTIALS_DIRECTORY": empty}, []string{filepath.Join(empty, "bot-token"), filepath.Join(empty, "anthropic-api-key"), filepath.Join(empty, "webhook-secret")}},
		{"short webhook secret", nil, map[string]string{"CREDENTIALS_DIRECTORY": short}, []string{"webhook-secret must be at least 32 bytes"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, out, errOut := execute(tt.args, tt.vars)
			if code != 1 || out != "" {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
			}
			for _, want := range tt.want {
				if !strings.Contains(errOut, want) {
					t.Errorf("stderr %q lacks %q", errOut, want)
				}
			}
			for _, secret := range []string{"sk-ant-cli-test", "too-short-cli-secret"} {
				if strings.Contains(errOut, secret) {
					t.Errorf("stderr leaks a credential: %q", errOut)
				}
			}
		})
	}
}

func TestParseServe(t *testing.T) {
	defaults := config.Default()
	tests := []struct {
		name string
		args []string
		want serveFlags
		rest []string
	}{
		{"defaults", nil, serveFlags{webhookSocket: defaults.WebhookListen, opsSocket: defaults.OpsListen}, []string{}},
		{"double dashes", []string{"--webhook-socket", "/srv/hook.sock", "--ops-socket", "127.0.0.1:9100", "--smoke"}, serveFlags{"/srv/hook.sock", "127.0.0.1:9100", true}, []string{}},
		{"single dashes and equals signs", []string{"-smoke", "-ops-socket=/srv/ops.sock", "-webhook-socket=[::1]:8080"}, serveFlags{"[::1]:8080", "/srv/ops.sock", true}, []string{}},
		{"the operator's smoke start", []string{"--smoke", "--ops-socket", "/tmp/smoke.Ab12Cd/app.sock", "--webhook-socket", "/tmp/smoke.Ab12Cd/app.sock.webhook"}, serveFlags{"/tmp/smoke.Ab12Cd/app.sock.webhook", "/tmp/smoke.Ab12Cd/app.sock", true}, []string{}},
		{"an argument stops the flags", []string{"--smoke", "extra", "--ops-socket", "x"}, serveFlags{defaults.WebhookListen, defaults.OpsListen, true}, []string{"extra", "--ops-socket", "x"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, rest, err := parseServe(tt.args)
			if err != nil || got != tt.want || !slices.Equal(rest, tt.rest) {
				t.Fatalf("parseServe(%q) = %+v, %q, %v; want %+v, %q", tt.args, got, rest, err, tt.want, tt.rest)
			}
		})
	}
}

func TestUsageNamesTheDefaultSockets(t *testing.T) {
	defaults := config.Default()
	for _, want := range []string{"(default " + defaults.WebhookListen + ")", "(default " + defaults.OpsListen + ")", "--webhook-socket <addr>", "--ops-socket <addr>", "--smoke ", "named webhook and ops"} {
		if !strings.Contains(usage, want) {
			t.Errorf("usage lacks %q", want)
		}
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func unixDo(t *testing.T, socket, method, path string) (int, string) {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socket)
	}}}
	req, err := http.NewRequest(method, "http://forgejo-claude"+path, strings.NewReader(`{"action":"created"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func TestSmokeRunServesTheOperatorsArgv(t *testing.T) {
	dir, err := os.MkdirTemp("", "smoke.")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "app.sock")
	var mu sync.Mutex
	var read []string
	getenv := func(name string) string {
		mu.Lock()
		defer mu.Unlock()
		read = append(read, name)
		return ""
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stdout bytes.Buffer
	stderr := &syncBuffer{}
	exited := make(chan int, 1)
	go func() {
		exited <- run(ctx, []string{"serve", "--smoke", "--ops-socket", socket, "--webhook-socket", socket + ".webhook"}, getenv, &stdout, stderr)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for code, _ := unixDo(t, socket, http.MethodGet, "/healthz"); code != http.StatusOK; code, _ = unixDo(t, socket, http.MethodGet, "/healthz") {
		select {
		case code := <-exited:
			t.Fatalf("serve exited with %d at startup:\n%s", code, stderr)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("no GET /healthz on %s within 10s:\n%s", socket, stderr)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if code, body := unixDo(t, socket+".webhook", http.MethodPost, "/webhook"); code != http.StatusUnauthorized {
		t.Fatalf("unsigned POST /webhook = %d %q, want 401", code, body)
	}
	cancel()
	select {
	case code := <-exited:
		if code != 0 || stdout.Len() != 0 {
			t.Fatalf("exit %d, stdout %q, stderr:\n%s", code, stdout.String(), stderr)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not exit after the shutdown signal")
	}
	mu.Lock()
	defer mu.Unlock()
	if slices.Contains(read, "CREDENTIALS_DIRECTORY") {
		t.Errorf("a smoke run read CREDENTIALS_DIRECTORY")
	}
	if logs := stderr.String(); !strings.Contains(logs, `"msg":"startup probe skipped for a smoke run`) || !strings.Contains(logs, `"msg":"stopped"`) {
		t.Errorf("logs =\n%s\nwant the skipped probe and a clean stop", logs)
	}
}

func TestSecondSignalForcesExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		signals := make(chan os.Signal, 2)
		interrupted := make(chan struct{})
		forced := make(chan os.Signal, 1)
		go escalate(signals, func() { close(interrupted) }, func(sig os.Signal) { forced <- sig })
		signals <- syscall.SIGTERM
		<-interrupted
		synctest.Wait()
		select {
		case sig := <-forced:
			t.Fatalf("forced exit on the first signal %v", sig)
		default:
		}
		signals <- os.Interrupt
		if sig := <-forced; sig != os.Interrupt {
			t.Fatalf("forced by %v", sig)
		}
	})
}
