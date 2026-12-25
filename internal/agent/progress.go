package agent

import (
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

// Ask on the next ordinary step, with tools still available. The model can
// decide to persist. Execution failures alone do not refute a hypothesis.
const progressPrompt = " Is the active goal already met? If so, finish. Otherwise persist if the next step adds information. Separate observations from guesses. Revisit settled checks only if new evidence or changed conditions warrant it."

// One checkpoint and one friction signal per turn, even across folds.
type progressReview struct {
	calls, observations int
	failed              map[string]bool
	flagged             bool
}

func (p *progressReview) afterBatch(after int, results []provider.ToolResult, refused bool) string {
	before := p.calls
	batch := make(map[string]tool.Status)
	for _, r := range results {
		switch r.ToolName {
		case "read_skill", "read_case", "search_skills":
			continue
		}
		p.calls++
		_, status := tool.Observe(r)
		if status == tool.Succeeded {
			p.observations++
		}
		// Siblings are not retries. Mixed results preserve the successful path.
		if after > 0 && !p.flagged && status != tool.Unknown && batch[r.ToolName] != tool.Succeeded {
			batch[r.ToolName] = status
		}
	}
	if after <= 0 {
		return ""
	}
	checkpoint := before < after && p.calls >= after
	if !p.flagged {
		if p.failed == nil {
			p.failed = make(map[string]bool)
		}
		repeated := false
		for name, status := range batch {
			failed := status == tool.Failed
			repeated = repeated || (p.failed[name] && failed)
			p.failed[name] = failed
		}
		if refused || repeated {
			p.flagged = true
			if refused {
				return "[Progress] A call was denied or blocked. Respect that boundary." + progressPrompt
			}
			return "[Progress] A tool was unsuccessful across separate batches." + progressPrompt
		}
	}
	if checkpoint {
		return "[Progress]" + progressPrompt
	}
	return ""
}
