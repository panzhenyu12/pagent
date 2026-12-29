package agent

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/panzhenyu12/pagent/internal/provider"
)

// LearningSnapshot freezes a full turn or a completed tool batch. The provider contract treats
// nested message data and tool schemas as immutable. No live event callbacks,
// approvers or execution handles are handed to the learning branch.
type LearningSnapshot struct {
	Provider      provider.Provider
	Request       provider.TurnRequest
	LastTurn      int
	Synthetic     map[int]bool
	BeforeCompact bool
	Unfinished    bool
	RecordUsage   func(provider.NormalizedUsage)
	store         *SessionStore
}

func (t TurnTrace) unfinished() bool {
	return t.Error != "" || t.StepLimited || t.StoppedByGuard || t.Truncated
}

func (s *Session) LearningSnapshot() LearningSnapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	last := latestInput(s.history, s.origins)
	if last < 0 {
		last = len(s.history)
	}
	req := provider.TurnRequest{
		SystemPrompt: s.systemPrompt, Messages: append([]provider.Message(nil), s.history...),
		Tools: s.toolSpecs(), ThinkingLevel: s.thinkingLevel, MaxTokens: s.maxOutputTokens,
	}
	if s.temperature != nil {
		t := *s.temperature
		req.Temperature = &t
	}
	synthetic := make(map[int]bool)
	for i, o := range s.origins {
		if o != OriginUser && o != "" && s.history[i].Role == provider.RoleUser {
			synthetic[i] = true
		}
	}
	p, store := s.provider, s.store
	return LearningSnapshot{Provider: p, Unfinished: s.lastUnfinished, store: store, Synthetic: synthetic, Request: req, LastTurn: last, BeforeCompact: s.shouldAutoCompactLocked(),
		RecordUsage: func(u provider.NormalizedUsage) { _ = s.recordUsageFor(p, store, u) },
	}
}

// Install the complete index only at a fresh prefix. During a conversation,
// announce changes once, as tagged context before the next real user input.
func (s *Session) RefreshSkills(full, name, delta string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextSkillPrompt = full
	if len(s.history) == 0 {
		s.refreshPrefixLocked()
		return
	}
	// A restore immediately after a save supersedes its pending notice.
	for i, line := range s.skillUpdates {
		if strings.HasPrefix(line, name+": ") {
			s.skillUpdates[i] = name + ": " + delta
			return
		}
	}
	s.skillUpdates = append(s.skillUpdates, name+": "+delta)
}

func (s *Session) refreshPrefixLocked() {
	if s.nextSkillPrompt != "" {
		s.systemPrompt = s.nextSkillPrompt
	}
	s.nextSkillPrompt = ""
	s.skillUpdates = nil
}

func (s *Session) appendSkillUpdates() error {
	s.mu.Lock()
	updates := s.skillUpdates
	s.skillUpdates = nil
	s.mu.Unlock()
	if len(updates) == 0 {
		return nil
	}
	msg := provider.NewUserMessage("Updated skill index. Use read_skill when relevant.\n" + strings.Join(updates, "\n"))
	return s.appendTaggedMessage(msg, messageTag{origin: OriginHook, originSubtype: SubtypeSkillUpdate})
}

// A retry may happen after later turns or compaction. Reuse only the exact
// original message prefix and its trust labels, with today's runtime settings.
func (snap LearningSnapshot) Digest() string {
	raw, err := json.Marshal(struct {
		Messages  []provider.Message
		Synthetic map[int]bool
	}{snap.Request.Messages, snap.Synthetic})
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func (s *Session) RetrySnapshot(count int, digest string) (LearningSnapshot, error) {
	snap := s.LearningSnapshot()
	match := func(messages []provider.Message, synthetic map[int]bool) bool {
		if count < 0 || count > len(messages) || digest == "" {
			return false
		}
		snap.Request.Messages = messages[:count:count]
		if count == 0 {
			snap.Request.Messages = nil
		}
		snap.Synthetic = map[int]bool{}
		for i, v := range synthetic {
			if i < count {
				snap.Synthetic[i] = v
			}
		}
		return snap.Digest() == digest
	}
	if match(snap.Request.Messages, snap.Synthetic) {
		return snap, nil
	}
	if snap.store != nil {
		events, err := LoadAllSessionEvents(snap.store.Path())
		if err != nil {
			return snap, err
		}
		for i := len(events) - 1; i >= 0; i-- {
			if events[i].Type == EventReset {
				break
			}
			if events[i].Type != EventCompaction && events[i].Type != EventSnapshot {
				continue
			}
			_, msgs, _, origins := replayWithOrigins(events[:i])
			synthetic := map[int]bool{}
			for j, o := range origins {
				if o != OriginUser && o != "" && msgs[j].Role == provider.RoleUser {
					synthetic[j] = true
				}
			}
			if match(msgs, synthetic) {
				return snap, nil
			}
		}
	}
	return snap, fmt.Errorf("original learning context unavailable or changed; no request sent")
}
