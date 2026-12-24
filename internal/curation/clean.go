package curation

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/learn"
	"github.com/panzhenyu12/pagent/internal/provider"
)

// ChatML is a separate projection. Provider-private replay state, signatures,
// session IDs and approval explanations are never copied into messages.
type function struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}
type call struct {
	ID       string   `json:"id"`
	Type     string   `json:"type"`
	Function function `json:"function"`
}
type message struct {
	Role      string `json:"role"`
	Content   string `json:"content"`
	Reasoning string `json:"reasoning,omitempty"`
	Calls     []call `json:"tool_calls,omitempty"`
	CallID    string `json:"tool_call_id,omitempty"`
}
type step struct {
	index          int
	success        bool
	source, reason string
}
type trajectory struct {
	messages   []message
	steps      []step
	model      string
	skillPages map[string]bool
}

const (
	hitl  = "hitl_denied"
	retry = "tool_retry_recovery"
)

// Check unescaped fields too (e.g. JSON embedded in tool results/arguments).
var credentials = regexp.MustCompile(`(?i)(?:\b(?:password|passwd|api[_-]?key|access[_-]?token|refresh[_-]?token|auth[_-]?token|client[_-]?secret|private[_-]?key|token)["']?\s*[:=]\s*["']?[^\s"',}]{6,}|(?:gh[pousr]_|github_pat_|xox[baprs]-)[a-z0-9_-]{12,}|(?:AKIA|ASIA)[A-Z0-9]{16}|\b(?:bearer|basic)\s+[a-z0-9+/._=-]{8,}|://[^/\s:@]+:[^/\s@]+@)`)

func secret(s string) bool {
	return learn.ContainsSecret(s) || credentials.MatchString(s)
}
func secretMessage(m *provider.Message) bool {
	if secret(m.Content) || m.ProviderMeta != nil && (secret(m.ProviderMeta.ReasoningContent) || secret(m.ProviderMeta.Model)) {
		return true
	}
	for _, c := range m.ToolCalls {
		if secret(c.ID) || secret(c.Name) || secret(string(c.Arguments)) {
			return true
		}
		var obj any
		if json.Unmarshal(c.Arguments, &obj) == nil && secretValue(obj) {
			return true
		}
	}
	for _, r := range m.ToolResults {
		if secret(r.Content) || secret(r.CallID) {
			return true
		}
	}
	return false
}
func secretValue(v any) bool {
	switch x := v.(type) {
	case string:
		return secret(x)
	case []any:
		for _, item := range x {
			if secretValue(item) {
				return true
			}
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(x)) {
			item := x[key]
			if s, ok := item.(string); ok && secret(key+"="+s) {
				return true
			}
			if secretValue(item) {
				return true
			}
		}
	}
	return false
}

var timeout = regexp.MustCompile(`(?i)timeout|timed[ _-]?out|deadline exceeded|超时`)

func classify(r provider.ToolResult, trace agent.TraceToolResult) step {
	switch trace.Outcome {
	case agent.ToolResultDeniedUser:
		reason := "user_denied"
		if strings.TrimSpace(trace.Reason) != "" {
			reason = "user_denied_with_correction"
		}
		return step{source: hitl, reason: reason}
	case agent.ToolResultExecuted, "":
		if !r.IsError {
			return step{success: true}
		}
		if !timeout.MatchString(r.Content) && !timeout.MatchString(trace.Reason) {
			var data struct {
				Error string `json:"error"`
			}
			_ = json.Unmarshal([]byte(r.Content), &data)
			switch data.Error {
			case "canceled", "cancelled", "user_denied", "approval_denied", "guard_blocked", "ai_reviewer_denied", "read_only_mode":
				return step{}
			}
			return step{source: retry, reason: "tool_error"}
		}
	}
	return step{}
}

// Validate the entire original parallel batch before projecting it. Join by
// ID, never by position. Output follows the assistant's call order.
func (t *trajectory) batch(a message, calls []provider.ToolCall, e agent.SessionEvent, strip bool) bool {
	results := e.Message.ToolResults
	if len(calls) != len(results) {
		return false
	}
	byID := make(map[string]provider.ToolResult, len(results))
	for _, r := range results {
		if _, ok := byID[r.CallID]; ok || r.CallID == "" {
			return false
		}
		byID[r.CallID] = r
	}
	traces := map[string]agent.TraceToolResult{}
	for _, tr := range e.ToolResults {
		if _, ok := byID[tr.CallID]; !ok {
			return false
		}
		if _, ok := traces[tr.CallID]; ok {
			return false
		}
		traces[tr.CallID] = tr
	}
	if len(traces) != 0 && len(traces) != len(results) {
		return false
	}
	st := step{index: len(t.messages), success: true}
	var tools []message
	for _, c := range calls {
		r, ok := byID[c.ID]
		if !ok || c.Name == "" || r.ToolName != "" && r.ToolName != c.Name {
			return false
		}
		delete(byID, c.ID)
		if strip {
			switch c.Name {
			case "read_skill", "read_case":
				if id := agent.SkillArtifactID(r.Content); id != "" {
					t.skillPages[id] = true
				}
				continue
			case "read_artifact":
				var page struct {
					ID string `json:"artifact_id"`
				}
				if json.Unmarshal(c.Arguments, &page) == nil && t.skillPages[page.ID] {
					continue
				}
			}
		}
		args := c.Arguments
		if len(args) == 0 || string(args) == "null" {
			args = json.RawMessage(`{}`)
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(args, &fields) != nil || fields == nil {
			return false
		}
		// Like agent.withoutCitation, strip only the top-level field.
		if strip {
			delete(fields, "skill_use")
		}
		normalized, _ := json.Marshal(fields)
		a.Calls = append(a.Calls, call{ID: c.ID, Type: "function", Function: function{c.Name, string(normalized)}})
		tools = append(tools, message{Role: "tool", CallID: c.ID, Content: r.Content})
		s := classify(r, traces[c.ID])
		if !s.success {
			st.success = false
			st.source, st.reason = s.source, s.reason
		}
	}
	if len(a.Calls) == 0 {
		return true
	}
	// Mixed failures do not attribute blame to successful siblings.
	if len(a.Calls) > 1 {
		st.source = ""
	}
	t.steps = append(t.steps, st)
	t.messages = append(t.messages, a)
	t.messages = append(t.messages, tools...)
	return true
}

type drop string

const (
	incomplete drop = "incomplete"
	unpaired   drop = "unpaired"
	empty      drop = "empty"
	sensitive  drop = "secret"
)

func (o Options) clean(events []agent.SessionEvent, model string) (trajectory, drop) {
	t := trajectory{model: model, skillPages: map[string]bool{}}
	var pending []provider.ToolCall
	var assistant message
	continuation := false
	for _, e := range events {
		if e.Type != agent.EventMessage {
			continue
		}
		m := e.Message
		if m == nil || e.OriginSubtype == agent.SubtypeGuardStop {
			return t, incomplete
		}
		if e.Origin == agent.OriginCompaction || e.OriginSubtype == agent.SubtypeCompaction {
			continue
		}
		if o.Strip && (e.Origin == agent.OriginSynthetic || e.Origin == agent.OriginHook || e.OriginSubtype != "") {
			if e.OriginSubtype == agent.SubtypeContinuation {
				continuation = true
			}
			if e.OriginSubtype == agent.SubtypeBeforeComplete && len(t.messages) > 0 {
				last := t.messages[len(t.messages)-1]
				if last.Role == "assistant" && len(last.Calls) == 0 {
					t.messages = t.messages[:len(t.messages)-1]
				}
			}
			continue
		}
		for _, tr := range e.ToolResults {
			if tr.Outcome == agent.ToolResultCanceled {
				return t, incomplete
			}
		}
		if secretMessage(m) {
			return t, sensitive
		}
		if len(pending) > 0 && m.Role != provider.RoleTool {
			return t, unpaired
		}
		if len(m.ToolResults) > 0 && m.Role != provider.RoleTool || len(m.ToolCalls) > 0 && m.Role != provider.RoleAssistant {
			return t, unpaired
		}
		switch m.Role {
		case provider.RoleUser, "system":
			if strings.TrimSpace(m.Content) == "" {
				return t, empty
			}
			t.messages = append(t.messages, message{Role: string(m.Role), Content: m.Content})
		case provider.RoleAssistant:
			a := message{Role: "assistant", Content: m.Content}
			if meta := m.ProviderMeta; meta != nil {
				if meta.Model != "" {
					t.model = meta.Model
				}
				if o.KeepReasoning && meta.ReasoningContent != "" {
					if o.ReasoningFormat == "field" {
						a.Reasoning = meta.ReasoningContent
					} else {
						a.Content = "<think>\n" + meta.ReasoningContent + "\n</think>\n" + a.Content
					}
				}
			}
			if continuation && len(t.messages) > 0 {
				i := len(t.messages) - 1
				if prev := t.messages[i]; prev.Role == "assistant" && len(prev.Calls) == 0 {
					a.Content = prev.Content + a.Content
					a.Reasoning = prev.Reasoning + a.Reasoning
					t.messages = t.messages[:i]
				}
			}
			continuation = false
			if len(m.ToolCalls) > 0 {
				pending, assistant = m.ToolCalls, a
				continue
			}
			if strings.TrimSpace(m.Content) == "" {
				return t, empty
			}
			t.messages = append(t.messages, a)
		case provider.RoleTool:
			if len(pending) == 0 || !t.batch(assistant, pending, e, o.Strip) {
				return t, unpaired
			}
			pending = nil
		default:
			return t, incomplete
		}
	}
	if len(pending) > 0 {
		return t, unpaired
	}
	// Continuations can join fragments that individually looked harmless.
	for _, m := range t.messages {
		if secret(m.Content) || secret(m.Reasoning) {
			return t, sensitive
		}
	}
	if len(t.messages) < 2 {
		return t, empty
	}
	if len(t.steps) > 0 && !t.steps[len(t.steps)-1].success {
		return t, incomplete
	}
	if o.Format == "sft" && t.messages[len(t.messages)-1].Role != "assistant" {
		return t, incomplete
	}
	return t, ""
}
