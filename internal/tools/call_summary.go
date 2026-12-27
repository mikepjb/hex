package tools

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"hex/internal/provider"
)

// CallSummary names a tool call from its arguments alone, so a running call can
// say what it is doing before its result exists. The finished result still owns
// the final summary, which adds counts and outcomes; this only has to name the
// work, and falls back to the tool name when the arguments do not reveal it.
func (reg *Registry) CallSummary(call provider.ToolCall) string {
	suffix := ""
	switch call.Name {
	case "read", "write", "edit":
		suffix = reg.callPath(call.Arguments)
	case "glob", "grep":
		suffix = stringArg(call.Arguments, "pattern")
	case "bash":
		suffix = stringArg(call.Arguments, "command")
	case "schedule_create":
		suffix = stringArg(call.Arguments, "name")
	case "schedule_delete":
		suffix = stringArg(call.Arguments, "id")
	}
	if suffix == "" {
		return call.Name
	}
	return call.Name + " " + suffix
}

// callPath renders a path argument the way the finished call reports it, so a
// running read, write or edit names the same file the entry will.
func (reg *Registry) callPath(raw_args string) string {
	path := stringArg(raw_args, "path")
	if path == "" {
		return ""
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(reg.policy.WorkDir, path)
	}
	return displayPath(reg.policy.WorkDir, path)
}

// stringArg reads one string field out of a call's JSON arguments, returning ""
// when the arguments are malformed or the field is absent.
func stringArg(raw_args string, field string) string {
	var args map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw_args), &args); err != nil {
		return ""
	}
	raw, found := args[field]
	if !found {
		return ""
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return ""
	}
	return strings.TrimSpace(value)
}
