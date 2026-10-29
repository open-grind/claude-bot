package forgejo

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"git.opengrind.org/open-grind/claude-bot/internal/claudetest"
	"git.opengrind.org/open-grind/claude-bot/internal/reach"
)

func cutOff(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Length", "4096")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, `{"id":`)
	_ = http.NewResponseController(w).Flush()
	panic(http.ErrAbortHandler)
}

func TestNetworkFailuresAreUnreachable(t *testing.T) {
	addr := claudetest.ClosedAddress(t)
	_, err := New("http://"+addr, testToken, "test").CurrentUser(context.Background())
	var unreachable *reach.Error
	if !errors.As(err, &unreachable) || !strings.HasPrefix(err.Error(), "forgejo GET /user: ") || !strings.Contains(err.Error(), addr) {
		t.Fatalf("refused connection: err = %v, want an UnreachableError keeping the request and the cause", err)
	}

	_, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/user":                         cutOff,
		"GET /api/v1/repos/o/r/archive/abc.tar.gz": cutOff,
	})
	if _, err := c.CurrentUser(context.Background()); !errors.As(err, &unreachable) || !strings.Contains(err.Error(), "decode response") {
		t.Fatalf("cut JSON response: err = %v, want an UnreachableError", err)
	}
	body, size, err := c.Archive(context.Background(), "o", "r", "abc")
	if err != nil || size != 4096 {
		t.Fatalf("Archive = %d, %v", size, err)
	}
	defer body.Close()
	if _, err := io.ReadAll(body); !errors.As(err, &unreachable) || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("cut archive stream: err = %v, want an UnreachableError wrapping the unexpected EOF", err)
	}
}

func TestReachableFailuresAreNotUnreachable(t *testing.T) {
	_, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/user": func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, `{"message":"boom"}`, http.StatusInternalServerError)
		},
		"GET /api/v1/repos/o/r/archive/abc.tar.gz": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "whole archive")
		},
	})
	var unreachable *reach.Error
	if _, err := c.CurrentUser(context.Background()); err == nil || errors.As(err, &unreachable) {
		t.Fatalf("status error: err = %v, want a plain *Error", err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := New("http://"+claudetest.ClosedAddress(t), testToken, "test").CurrentUser(cancelled); !errors.Is(err, context.Canceled) || errors.As(err, &unreachable) {
		t.Fatalf("cancelled request: err = %v, want the cancellation, not an UnreachableError", err)
	}
	body, _, err := c.Archive(context.Background(), "o", "r", "abc")
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	if data, err := io.ReadAll(body); err != nil || string(data) != "whole archive" {
		t.Fatalf("complete stream = %q, %v", data, err)
	}
}

func TestHungForgejoIsUnreachableUnlessTheCallerGaveUp(t *testing.T) {
	_, c := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v1/user": func(_ http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		},
	})
	var unreachable *reach.Error
	hung, cancel := withRequestTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.CurrentUser(hung); !errors.As(err, &unreachable) || !errors.Is(err, errRequestTimeout) || !strings.HasPrefix(err.Error(), "forgejo GET /user: ") {
		t.Fatalf("request timeout: err = %v, want an UnreachableError keeping the request and the timeout", err)
	}
	caller, cancelCaller := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelCaller()
	if _, err := c.CurrentUser(caller); !errors.Is(err, context.DeadlineExceeded) || errors.As(err, &unreachable) {
		t.Fatalf("caller deadline: err = %v, want the deadline, not an UnreachableError", err)
	}
}
