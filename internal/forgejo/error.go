package forgejo

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"unicode/utf8"
)

const (
	maxErrorBytes   = 4 << 10
	maxMessageRunes = 200
)

type Error struct {
	Method     string
	Path       string
	StatusCode int
	Message    string
}

func (e *Error) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("forgejo %s %s: status %d", e.Method, e.Path, e.StatusCode)
	}
	return fmt.Sprintf("forgejo %s %s: status %d: %s", e.Method, e.Path, e.StatusCode, e.Message)
}

func IsNotFound(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.StatusCode == http.StatusNotFound
}

func newError(r request, status int, body io.Reader) *Error {
	data, _ := io.ReadAll(io.LimitReader(body, maxErrorBytes))
	var apiErr struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(data, &apiErr)
	return &Error{Method: r.method, Path: r.path, StatusCode: status, Message: truncate(apiErr.Message)}
}

func truncate(s string) string {
	if utf8.RuneCountInString(s) <= maxMessageRunes {
		return s
	}
	return string([]rune(s)[:maxMessageRunes]) + "…"
}
