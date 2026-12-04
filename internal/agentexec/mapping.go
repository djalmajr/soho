package agentexec

import (
	"fmt"
	"path"
	"strings"
)

// Executable returns the canonical executable name for a given logical kind.
func Executable(kind string) string {
	if kind == "cursor" {
		return "cursor-agent"
	}
	return kind
}

// RetiredKind identifies a retired worker selector by its kind or executable name.
// Model IDs are outside this contract.
func RetiredKind(selector string) string {
	name := path.Base(strings.ReplaceAll(strings.ToLower(selector), "\\", "/"))
	switch path.Ext(name) {
	case ".exe", ".cmd", ".bat":
		name = strings.TrimSuffix(name, path.Ext(name))
	}
	switch name {
	case "cursor", "cursor-agent":
		return "cursor"
	case "gemini", "gemini-cli":
		return "gemini"
	default:
		return ""
	}
}

// RetiredMessage is the stable retirement diagnostic shared by every entry
// point that refuses a retired worker kind. Callers prefix it with their own
// command name; model IDs never carry it.
func RetiredMessage(kind string) string {
	return fmt.Sprintf("worker kind '%s' is retired; choose an active kind from 'soho kinds'", kind)
}
