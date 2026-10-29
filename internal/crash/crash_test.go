package crash

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestCatch(t *testing.T) {
	failed := errors.New("fetch thread: status 500")
	tests := []struct {
		name  string
		fn    func() error
		err   error
		panic string
	}{
		{"success", func() error { return nil }, nil, ""},
		{"error passes through", func() error { return failed }, failed, ""},
		{"runtime error", func() error {
			var items []string
			return errors.New(items[2])
		}, nil, "runtime error: index out of range [2] with length 0"},
		{"value keeps only its type", func() error { panic(fmt.Sprintf("token %s", "secret-token")) }, nil, "string"},
		{"error value keeps only its type", func() error { panic(failed) }, nil, "*errors.errorString"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Catch(tt.fn)
			var panicked *Error
			if tt.panic == "" {
				if err != tt.err || errors.As(err, &panicked) {
					t.Fatalf("err = %v, want %v", err, tt.err)
				}
				return
			}
			if !errors.As(fmt.Errorf("upload: %w", err), &panicked) || err.Error() != Reason {
				t.Fatalf("err = %v, want a wrapped panic reading %q", err, Reason)
			}
			attrs := panicked.Attrs()
			if len(attrs) != 4 || attrs[0] != "panic" || attrs[1] != tt.panic || attrs[2] != "stack" {
				t.Fatalf("attrs = %q", attrs)
			}
			if stack := attrs[3].(string); !strings.HasPrefix(stack, "goroutine ") || !strings.Contains(stack, "crash_test.go") || strings.Contains(stack, "secret-token") {
				t.Fatalf("stack = %s, want the panicking goroutine without the panic value", stack)
			}
		})
	}
}

func TestGuard(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	ran := false
	Guard(log, "task panicked", func() { ran = true })
	if !ran || logs.Len() != 0 {
		t.Fatalf("ran %v, logs %q, want fn run and nothing logged", ran, logs.String())
	}
	Guard(log, "task panicked", func() {
		var finalizers []func()
		finalizers[0]()
	})
	for _, want := range []string{`"level":"ERROR"`, `"msg":"task panicked"`, `"panic":"runtime error: index out of range [0] with length 0"`, `"stack":"goroutine `, "crash_test.go"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("logs = %s, want %s", logs.String(), want)
		}
	}
}
