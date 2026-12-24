package tool

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/panzhenyu12/pagent/internal/provider"
)

// Status describes execution only. It cannot establish that a method was
// useful or that the user’s task was completed.
type Status uint8

const (
	Unknown Status = iota
	Succeeded
	Failed
)

// Observe normalizes the tool envelope without changing the stored message.
// A nonzero exit is an executed command, even when the tool returned nil error.
func Observe(r provider.ToolResult) (string, Status) {
	text := r.Content
	switch {
	case strings.HasPrefix(text, "[output truncated:"):
		_, text, _ = strings.Cut(text, "--- HEAD PREVIEW ---\n")
		text = strings.Replace(text, "\n\n--- TAIL PREVIEW ---\n", "\n", 1)
	case strings.HasPrefix(text, "[output truncated ("):
		_, text, _ = strings.Cut(text, "--- HEAD ---\n")
		text = strings.Replace(text, "\n--- TAIL ---\n", "\n", 1)
	}
	if r.IsError {
		// The executor did not deliver an observation of the attempted operation.
		var failure struct {
			Error string `json:"error"`
		}
		if json.Unmarshal([]byte(text), &failure) == nil {
			switch failure.Error {
			case "timeout", "canceled", "cancelled", "user_denied", "approval_denied", "ai_reviewer_denied", "read_only_mode", "repeated_call_blocked", "guard_blocked", "missing_result":
				return "", Unknown
			}
		}
		return text, Failed
	}
	if r.ToolName != "exec" {
		return text, Succeeded
	}
	line, body, _ := strings.Cut(text, "\n")
	value, present := strings.CutPrefix(line, "exit_code: ")
	code, err := strconv.Atoi(value)
	if !present || err != nil {
		return text, Unknown
	}
	if code != 0 {
		return body, Failed
	}
	return body, Succeeded
}

func Successful(r provider.ToolResult) bool {
	_, status := Observe(r)
	return status == Succeeded
}
