package render

import (
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const maxLineRunes = 200

func Duration(d time.Duration) string {
	d = max(d, 0).Truncate(time.Second)
	units := []struct {
		size   time.Duration
		suffix string
	}{{time.Hour, "h"}, {time.Minute, "m"}, {time.Second, "s"}}
	var parts []string
	for _, u := range units {
		if n := d / u.size; n > 0 {
			parts = append(parts, strconv.FormatInt(int64(n), 10)+u.suffix)
			d -= n * u.size
		}
	}
	if len(parts) == 0 {
		return "0s"
	}
	return strings.Join(parts, " ")
}

func Reply(requester, trusted string) string {
	if trusted == "" {
		return "@" + requester
	}
	return "@" + requester + "\n\n" + trusted
}

func Result(requester, body string) string {
	return Reply(requester, Neutralize(body))
}

func Failure(command, reason string) string {
	return "❌ `" + command + "` failed: " + Inline(reason)
}

func Line(s string) string {
	s = flatten(s)
	if utf8.RuneCountInString(s) <= maxLineRunes {
		return s
	}
	return string([]rune(s)[:maxLineRunes-1]) + "…"
}

func Inline(s string) string {
	return defuse(escapeInline(Line(s)))
}

func flatten(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func escapeInline(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '[', ']', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func count(n int64) string {
	digits := strconv.FormatInt(max(n, 0), 10)
	var b strings.Builder
	for i, d := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(d)
	}
	return b.String()
}

func Bytes(n int64) string {
	units := []struct {
		size   float64
		suffix string
	}{{1e9, "GB"}, {1e6, "MB"}, {1e3, "KB"}}
	for _, u := range units {
		if float64(n) >= u.size {
			return strings.TrimSuffix(strconv.FormatFloat(float64(n)/u.size, 'f', 1, 64), ".0") + " " + u.suffix
		}
	}
	return strconv.FormatInt(max(n, 0), 10) + " B"
}

func Plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return count(int64(n)) + " " + noun + "s"
}
