package app

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"

	"git.opengrind.org/open-grind/claude-bot/internal/config"
)

const (
	firstListenFD = 3
	webhookFD     = "webhook"
	opsFD         = "ops"
)

func open(cfg config.Config, getenv func(string) string) (listeners, error) {
	if count := activated(getenv); count > 0 {
		files := make([]*os.File, count)
		for i := range files {
			files[i] = os.NewFile(uintptr(firstListenFD+i), "LISTEN_FD")
		}
		return inherit(strings.Split(getenv("LISTEN_FDNAMES"), ":"), files)
	}
	webhook, err := listen(cfg.WebhookListen)
	if err != nil {
		return listeners{}, fmt.Errorf("listen webhook: %w", err)
	}
	ops, err := listen(cfg.OpsListen)
	if err != nil {
		webhook.Close()
		return listeners{}, fmt.Errorf("listen ops: %w", err)
	}
	return listeners{webhook: webhook, ops: ops}, nil
}

func activated(getenv func(string) string) int {
	count, err := strconv.Atoi(getenv("LISTEN_FDS"))
	if err != nil || getenv("LISTEN_PID") != strconv.Itoa(os.Getpid()) {
		return 0
	}
	return count
}

func inherit(names []string, files []*os.File) (listeners, error) {
	defer func() {
		for _, f := range files {
			f.Close()
		}
	}()
	webhookAt, opsAt := slices.Index(names, webhookFD), slices.Index(names, opsFD)
	if len(names) != 2 || len(files) != 2 || webhookAt < 0 || opsAt < 0 {
		return listeners{}, fmt.Errorf("socket activation: LISTEN_FDNAMES=%q for %d sockets, want two sockets named %s and %s", strings.Join(names, ":"), len(files), webhookFD, opsFD)
	}
	webhook, err := net.FileListener(files[webhookAt])
	if err != nil {
		return listeners{}, fmt.Errorf("socket activation: %s socket: %w", webhookFD, err)
	}
	ops, err := net.FileListener(files[opsAt])
	if err != nil {
		webhook.Close()
		return listeners{}, fmt.Errorf("socket activation: %s socket: %w", opsFD, err)
	}
	return listeners{webhook: webhook, ops: ops}, nil
}

func listen(addr string) (net.Listener, error) {
	if !strings.Contains(addr, "/") {
		return net.Listen("tcp", addr)
	}
	if err := removeStaleSocket(addr); err != nil {
		return nil, err
	}
	return net.Listen("unix", addr)
}

func removeStaleSocket(path string) error {
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("stat socket: %w", err)
	case info.Mode().Type() != fs.ModeSocket:
		return fmt.Errorf("%s exists and is not a socket", path)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove stale socket: %w", err)
	}
	return nil
}
