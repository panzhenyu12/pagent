package agent

import (
	"strings"

	"github.com/panzhenyu12/pagent/internal/provider"
)

// LearningSnapshot is captured between turns. The provider contract treats
// nested message data and tool schemas as immutable. No live event callbacks,
// approvers or execution handles are handed to the learning branch.
type LearningSnapshot struct {
	Provider      provider.Provider
	Request       provider.TurnRequest
	LastTurn      int
	BeforeCompact bool
	RecordUsage   func(provider.NormalizedUsage)
}

func (s *Session) LearningSnapshot() LearningSnapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	last := len(s.history)
	for i := last - 1; i >= 0; i-- {
		if s.history[i].Role == provider.RoleUser && (i >= len(s.origins) || s.origins[i] == OriginUser || s.origins[i] == "") {
			last = i
			break
		}
	}
	req := provider.TurnRequest{
		SystemPrompt: s.systemPrompt, Messages: append([]provider.Message(nil), s.history...),
		Tools: s.registry.Specs(), ThinkingLevel: s.thinkingLevel, MaxTokens: s.maxOutputTokens,
	}
	if s.temperature != nil {
		t := *s.temperature
		req.Temperature = &t
	}
	p, store := s.provider, s.store
	return LearningSnapshot{Provider: p, Request: req, LastTurn: last, BeforeCompact: s.shouldAutoCompact(),
		RecordUsage: func(u provider.NormalizedUsage) { _ = s.recordUsageFor(p, store, u) },
	}
}

// Install the complete index only at a fresh prefix. During a conversation,
// announce changes once, as tagged context before the next real user input.
func (s *Session) RefreshSkills(full, delta string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextSkillPrompt = full
	if len(s.history) == 0 {
		s.refreshPrefixLocked()
		return
	}
	s.skillUpdates = append(s.skillUpdates, delta)
}

func (s *Session) refreshPrefixLocked() {
	if s.nextSkillPrompt != "" {
		s.systemPrompt = s.nextSkillPrompt
	}
	s.nextSkillPrompt = ""
	s.skillUpdates = nil
}

func (s *Session) appendSkillUpdates() error {
	if len(s.skillUpdates) == 0 {
		return nil
	}
	msg := provider.NewUserMessage("Updated skill index. Use read_skill when relevant.\n" + strings.Join(s.skillUpdates, "\n"))
	s.skillUpdates = nil
	return s.appendTaggedMessage(msg, messageTag{origin: OriginHook, originSubtype: SubtypeSkillUpdate})
}
