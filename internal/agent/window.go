package agent

import (
	"context"
	"strings"

	"github.com/panzhenyu12/pagent/internal/provider"
)

// Never reapply pre-snapshot input usage to an already folded history.
func (s *Session) restoreWindowLocked(events []SessionEvent) {
	s.lastInputTokens = 0
	for i := len(events) - 1; i >= 0; i-- {
		switch events[i].Type {
		case EventCompaction, EventSnapshot, EventReset:
			return
		case EventMessage:
			if msg := events[i].Message; msg != nil {
				s.lastInputTokens += unseenTools(*msg)
			}
		case EventStep:
			if step := events[i].Step; step != nil && step.Usage.TotalInput() > 0 {
				s.lastInputTokens += step.Usage.TotalInput()
				return
			}
		}
	}
}

// The last input count predates these results. Use the same estimate
// in a live session and after replay, until a fresh measurement arrives.
func unseenTools(msg provider.Message) int {
	n := 0
	for _, tr := range msg.ToolResults {
		n += (len(tr.Content) + 2) / 3
	}
	return n
}

func latestInput(h []provider.Message, origins []Origin) int {
	for i := len(h) - 1; i >= 0; i-- {
		if h[i].Role == provider.RoleUser && (i >= len(origins) || origins[i] == OriginUser || origins[i] == "") {
			return i
		}
	}
	return -1
}

// Prefer a turn boundary when it preserves the requested tail. A single
// long task can also be split after a complete tool batch. ProtectRecentTurns
// is a hard restriction. The requested number of recent messages is a target.
func foldBoundary(h []provider.Message, origins []Origin, keep, protect, active int) (cut, pin int) {
	cut = requestStart(h, origins, safeTurnSplit(h, origins, keep, protect))
	if protect > 0 {
		return cut, 0
	}
	user := active
	if user < 0 {
		user = latestInput(h, origins)
	}
	if user < 0 {
		return 0, 0
	}
	// With very few large messages, even the requested tail may not fit.
	if cut == 0 && latestInput(h[:user], origins) >= 0 {
		cut = requestStart(h, origins, user)
	}
	if cut > 0 && latestInput(h[:cut], origins) >= 0 && (active < 0 || len(h)-user <= keep+1) {
		return cut, 0
	}
	batch := 0
	for i := user + 2; i < len(h); i++ {
		if h[i].Role != provider.RoleTool || h[i-1].Role != provider.RoleAssistant {
			continue
		}
		if batch != 0 && (i+1 > len(h)-keep || i+1 == len(h)) {
			break
		}
		batch = i + 1
	}
	if batch > 0 {
		return batch, user + 1
	}
	return 0, 0
}

// Hooks immediately preceding a request include its time anchor.
func requestStart(h []provider.Message, origins []Origin, user int) int {
	for user > 0 && user <= len(origins) && origins[user-1] == OriginHook && h[user-1].Role == provider.RoleUser {
		user--
	}
	return user
}

// Both the live path and JSONL replay use the same 1-based pin. A zero pin
// denotes an ordinary between-turn summary, including all older logs.
func foldHistory(h []provider.Message, origins []Origin, cut, pin int, summary string) ([]provider.Message, []Origin) {
	tail := h[cut:]
	tags := []Origin{OriginCompaction, OriginCompaction}
	if pin > 0 && pin <= cut && pin <= len(origins) {
		start := requestStart(h, origins, pin-1)
		tail = append(h[start:pin:pin], tail...)
		tags = append(tags, origins[start:pin]...)
	}
	if cut < len(origins) {
		tags = append(tags, origins[cut:]...)
	}
	for len(tags) < len(tail)+2 {
		tags = append(tags, "")
	}
	return buildCompactedHistory(summary, tail), tags
}

// A provider can enforce a smaller window than its configured upper bound.
// Retry only an explicit context rejection, never ambiguous transport errors.
func contextRejected(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "context_length_exceeded") || strings.Contains(msg, "maximum context length") || strings.Contains(msg, "prompt is too long")
}

func (s *Session) autoFold(ctx context.Context, active int, checkpoint bool) (CompactionResult, error) {
	res, err := s.compact(ctx, active, checkpoint)
	if err != nil {
		if ctx.Err() != nil {
			return CompactionResult{}, ctx.Err()
		}
		s.emit(TurnEvent{Kind: "compact_warning", Message: "Automatic summary unavailable. Original history retained."})
	}
	return res, err
}
