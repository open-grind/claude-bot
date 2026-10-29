package claudetest

import (
	"embed"
	"strings"
	"testing"
)

//go:embed testdata/recorded_*.sse
var recordings embed.FS

func Recorded(t testing.TB, name string) []string {
	t.Helper()
	data, err := recordings.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	const start = "event: message_start\n"
	var messages []string
	for _, part := range strings.Split(string(data), start)[1:] {
		messages = append(messages, start+part)
	}
	return messages
}
