package rsi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/panzhenyu12/pagent/internal/harness/hooks"
	"github.com/panzhenyu12/pagent/internal/rsi/aggregate"
	"github.com/panzhenyu12/pagent/internal/tool"
)

// Only the controller can enable this projection for a byte-verified template.
// Never trust an extension's handler or let it declare itself read-only.
type calculationSpec struct{ description string }

func (s *calculationSpec) Register(d hooks.ExtraTool) error {
	if s.description != "" || d.Name != aggregate.Name || d.InputSchema != aggregate.Schema || !strings.HasPrefix(d.Description, aggregate.Description) || len(d.Description) > 2048 {
		return fmt.Errorf("unsupported calculator definition")
	}
	s.description = d.Description
	return nil
}

func calculationTool(p hooks.Pipeline) (tool.ToolDef, error) {
	var s calculationSpec
	p.RegisterExtraTools(&s)
	if s.description == "" {
		return tool.ToolDef{}, fmt.Errorf("calculator registration missing")
	}
	return tool.ToolDef{Name: "xt_" + aggregate.Name, Description: s.description, InputSchema: json.RawMessage(aggregate.Schema), RiskLevel: tool.RiskReadOnly,
		Handler: func(ctx context.Context, args json.RawMessage) (string, error) {
			return aggregate.Run(ctx, string(args))
		}}, nil
}
