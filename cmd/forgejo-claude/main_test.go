package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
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
