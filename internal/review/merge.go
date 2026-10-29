package review

import (
	"slices"
	"strings"
)

type findingKey struct {
	file    string
	line    int
	comment string
}

func Merge(reports []Report) Report {
	var merged Report
	seen := map[findingKey]int{}
	knownRequests, knownUnverified := map[string]bool{}, map[string]bool{}
	for _, r := range reports {
		for _, f := range r.Findings {
			key := findingKey{file: f.Path(), line: f.Line, comment: fold(f.Comment)}
			if i, ok := seen[key]; ok {
				merged.Findings[i].Severity = graver(merged.Findings[i].Severity, f.Severity)
				continue
			}
			seen[key] = len(merged.Findings)
			merged.Findings = append(merged.Findings, f)
		}
		merged.Requests = appendNew(merged.Requests, r.Requests, knownRequests)
		merged.Unverified = appendNew(merged.Unverified, r.Unverified, knownUnverified)
	}
	return merged
}

func appendNew(to, items []string, known map[string]bool) []string {
	for _, item := range items {
		if key := fold(item); !known[key] {
			known[key] = true
			to = append(to, item)
		}
	}
	return to
}

func fold(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(s)), " ")
}

func graver(a, b Severity) Severity {
	if rank(b) < rank(a) {
		return b
	}
	return a
}

func rank(s Severity) int {
	return slices.Index(Severities(), severity(s))
}
