package claudetest

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

type Request struct {
	Header http.Header
	Body   []byte
}

func (r Request) JSON(t testing.TB) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(r.Body, &body); err != nil {
		t.Fatalf("request body is not JSON: %v", err)
	}
	return body
}

func Path(t testing.TB, v any, keys ...any) any {
	t.Helper()
	for _, k := range keys {
		switch k := k.(type) {
		case string:
			m, ok := v.(map[string]any)
			if !ok {
				t.Fatalf("not an object at %q: %v", k, v)
			}
			v = m[k]
		case int:
			a, ok := v.([]any)
			if !ok || k >= len(a) {
				t.Fatalf("no index %d in %v", k, v)
			}
			v = a[k]
		default:
			t.Fatalf("path key %v is neither a string nor an int", k)
		}
	}
	return v
}

func Encode(t testing.TB, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type Reply struct {
	Status int
	Body   string
}

func SSE(sse string) Reply {
	return Reply{Status: http.StatusOK, Body: sse}
}

func Error(status int, kind, message string) Reply {
	body, _ := json.Marshal(object{"type": "error", "error": object{"type": kind, "message": message}, "request_id": "req_claudetest"})
	return Reply{Status: status, Body: string(body)}
}

func Unscripted() Reply {
	return Error(http.StatusBadRequest, "invalid_request_error", "claudetest: no scripted reply")
}

type Responder func(ctx context.Context, r Request) Reply

type Server struct {
	URL string

	respond Responder

	mu          sync.Mutex
	requests    []Request
	inFlight    int
	maxInFlight int
	files       files
}

func New(t testing.TB, replies ...string) *Server {
	t.Helper()
	var mu sync.Mutex
	return NewResponder(t, func(context.Context, Request) Reply {
		mu.Lock()
		defer mu.Unlock()
		if len(replies) == 0 {
			return Unscripted()
		}
		reply := replies[0]
		replies = replies[1:]
		return SSE(reply)
	})
}

func NewResponder(t testing.TB, respond Responder) *Server {
	t.Helper()
	s := &Server{respond: respond, files: files{stored: map[string]bool{}}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/files", s.upload)
	mux.HandleFunc("DELETE /v1/files/{id}", s.deleteFile)
	mux.HandleFunc("POST /v1/messages", s.message)
	mux.HandleFunc("/", s.unscripted)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	s.URL = srv.URL
	return s
}

func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

func (s *Server) MaxInFlight() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.maxInFlight
}

func (s *Server) message(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	req := Request{Header: r.Header.Clone(), Body: body}
	s.mu.Lock()
	s.requests = append(s.requests, req)
	s.inFlight++
	s.maxInFlight = max(s.maxInFlight, s.inFlight)
	s.mu.Unlock()
	reply := s.respond(r.Context(), req)
	s.mu.Lock()
	s.inFlight--
	s.mu.Unlock()
	write(w, reply)
}

func (s *Server) unscripted(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.requests = append(s.requests, Request{Header: r.Header.Clone(), Body: body})
	s.mu.Unlock()
	write(w, Unscripted())
}

func write(w http.ResponseWriter, reply Reply) {
	w.Header().Set("request-id", "req_claudetest")
	if reply.Status == http.StatusOK {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, reply.Body)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("x-should-retry", "false")
	w.WriteHeader(reply.Status)
	_, _ = io.WriteString(w, reply.Body)
}
