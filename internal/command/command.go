package command

import (
	_ "embed"
	"strings"
	"unicode"
)

//go:embed help.md
var helpTemplate string

type Name string

const (
	Help      Name = "help"
	Summarize Name = "summarize"
	Review    Name = "review"
	Ask       Name = "ask"
)

type Command struct {
	Name Name
	Text string
}

func Parse(text string) Command {
	text = strings.TrimSpace(strings.TrimLeftFunc(text, isLeadIn))
	if !strings.ContainsFunc(text, isAlphanumeric) {
		return Command{Name: Help}
	}
	return Command{Name: route(firstWord(text)), Text: text}
}

func HelpText(mention string) string {
	return strings.ReplaceAll(helpTemplate, "{mention}", mention)
}

func route(word string) Name {
	switch strings.ToLower(strings.TrimRightFunc(word, unicode.IsPunct)) {
	case "help":
		return Help
	case "summarize", "summarise", "tldr":
		return Summarize
	case "review", "check":
		return Review
	}
	return Ask
}

func firstWord(text string) string {
	for word := range strings.FieldsSeq(strings.TrimLeftFunc(text, isSpaceOrPunct)) {
		return word
	}
	return ""
}

func isLeadIn(r rune) bool {
	return unicode.IsSpace(r) || r == ',' || r == ':'
}

func isSpaceOrPunct(r rune) bool {
	return unicode.IsSpace(r) || unicode.IsPunct(r)
}

func isAlphanumeric(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}
