package main

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/panzhenyu12/pagent/internal/learn"
	"github.com/panzhenyu12/pagent/internal/skill"
	"github.com/panzhenyu12/pagent/internal/tool"
)

// Add clues outside the versioned Markdown, after its revision was computed.
func withCaseHints(def tool.ToolDef, catalog *skill.Catalog, root string) tool.ToolDef {
	read := def.Handler
	def.Handler = func(ctx context.Context, raw json.RawMessage) (string, error) {
		text, err := read(ctx, raw)
		if err != nil {
			return "", err
		}
		var args struct {
			Name  string
			Topic int
		}
		if err = json.Unmarshal(raw, &args); err != nil {
			return "", err
		}
		if args.Topic > 0 {
			return text, nil
		}
		s, _ := catalog.Get(args.Name)
		if hint := learn.CaseHint(learn.Cases(root, s)); hint != "" {
			header, body, _ := strings.Cut(text, "\n\n")
			return header + "\n" + hint + "\n" + body, nil
		}
		return text, nil
	}
	return def
}

func readCaseTool(catalog *skill.Catalog, root string) tool.ToolDef {
	return tool.ToolDef{Name: "read_case", RiskLevel: tool.RiskReadOnly,
		Description: "Recall one historical example from a personal skill after read_skill. Use an exact case title or symptoms only when helpful. Test the analogy against current evidence.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"query":{"type":"string"}},"required":["name","query"],"additionalProperties":false}`),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct{ Name, Query string }
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", err
			}
			s, _ := catalog.Get(args.Name)
			return learn.RecallCase(learn.Cases(root, s), args.Query)
		}}
}
