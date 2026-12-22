package rsi

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/panzhenyu12/pagent/internal/tool"
)

var reviewHandle = regexp.MustCompile(`^\[output truncated:[^\n]*saved as artifact_id="(art_[0-9]+_[a-f0-9]{6})"\]`)

// Re-execute the read with the normal guard. Only the two opaque handles
// in the generated header may differ. Never read a path from the trace.
// The prefix comparison still checks every visible byte, including pages.
func (p *draftReplay) guardReplay(def tool.ToolDef, store *tool.ArtifactStore, cfg tool.OutputGuardConfig) tool.ToolDef {
	guarded := tool.WrapWithOutputGuard(store, cfg, def.Name, def.Handler)
	def.Handler = func(ctx context.Context, args json.RawMessage) (string, error) {
		out, err := guarded(ctx, args)
		if err != nil || p.started {
			return out, err
		}
		actual := reviewHandle.FindStringSubmatch(out)
		if actual == nil {
			return out, nil
		}
		for _, call := range p.batchCalls {
			if call.Name != def.Name || string(call.Arguments) != string(args) {
				continue
			}
			for _, res := range p.expected {
				if res.CallID != call.ID || res.ToolName != def.Name || res.IsError {
					continue
				}
				prior := reviewHandle.FindStringSubmatch(res.Content)
				if prior == nil {
					continue
				}
				translated := strings.Replace(out, actual[1], prior[1], 2)
				if translated == res.Content && store.BindReplayID(actual[1], prior[1]) {
					return translated, nil
				}
			}
		}
		return out, nil
	}
	return def
}
