package review

import (
	"cmp"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"strings"
)

type Severity string

const (
	Critical Severity = "critical"
	High     Severity = "high"
	Medium   Severity = "medium"
	Low      Severity = "low"
)

func Severities() []Severity {
	return []Severity{Critical, High, Medium, Low}
}

type Finding struct {
	Severity Severity `json:"severity"`
	File     string   `json:"file"`
	Line     int      `json:"line"`
	EndLine  int      `json:"end_line"`
	Comment  string   `json:"comment"`
}

func (f Finding) Path() string {
	return path.Clean("/" + strings.TrimSpace(f.File))[1:]
}

type Report struct {
	Requests   []string  `json:"requests"`
	Findings   []Finding `json:"findings"`
	Unverified []string  `json:"unverified"`
}

func (r Report) Clean() bool {
	return len(r.Requests) == 0 && len(r.Findings) == 0
}

var (
	errNoReport      = errors.New("no review JSON object with requests or findings in the output")
	errNoShardReport = errors.New("no review JSON object with findings in the output")
)

func Parse(text string) (Report, error) {
	return parse(text, func(r Report) bool { return r.Requests != nil || r.Findings != nil }, errNoReport)
}

func ParseShard(text string) (Report, error) {
	return parse(text, func(r Report) bool { return r.Findings != nil }, errNoShardReport)
}

func parse(text string, complete func(Report) bool, missing error) (Report, error) {
	for i := range text {
		if text[i] != '{' {
			continue
		}
		var r Report
		if json.NewDecoder(strings.NewReader(text[i:])).Decode(&r) == nil && complete(r) {
			return normalize(r), nil
		}
	}
	return Report{}, missing
}

func normalize(r Report) Report {
	r.Requests = nonEmpty(r.Requests)
	r.Unverified = nonEmpty(r.Unverified)
	findings := make([]Finding, 0, len(r.Findings))
	for _, f := range r.Findings {
		f.Comment = strings.TrimSpace(f.Comment)
		if f.Comment == "" {
			continue
		}
		f.Severity = severity(f.Severity)
		findings = append(findings, f)
	}
	r.Findings = findings
	return r
}

func nonEmpty(items []string) []string {
	var out []string
	for _, item := range items {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func severity(s Severity) Severity {
	if normalized := Severity(strings.ToLower(strings.TrimSpace(string(s)))); slices.Contains(Severities(), normalized) {
		return normalized
	}
	return Low
}

func Ordered(findings []Finding) []Finding {
	ordered := slices.Clone(findings)
	slices.SortStableFunc(ordered, func(a, b Finding) int { return cmp.Compare(rank(a.Severity), rank(b.Severity)) })
	return ordered
}

func Count(findings []Finding, s Severity) int {
	n := 0
	for _, f := range findings {
		if f.Severity == s {
			n++
		}
	}
	return n
}
