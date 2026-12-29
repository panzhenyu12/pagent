package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hash"
	"slices"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

// TurnRef identifies a completed turn in the append-only log. Seq never resets
// on compaction or reset. The digest covers canonical message events, including
// their origins and tool decisions, never a reconstructed snapshot.
type TurnRef struct {
	// Preserve task chronology and cost when learning is delayed or retried.
	StartedAt   int64 `json:",omitempty"`
	TaskTokens  int   `json:",omitempty"`
	Seq         uint64
	Count       int
	Digest      string
	Interrupted bool `json:"interrupted,omitempty"`
	StepLimited bool `json:"step_limited,omitempty"`
}

type turnIndex struct {
	sum           hash.Hash
	count, tokens int
	start         int64
	last          TurnRef
	skills        []skill.Use
}

func IsUserInput(e SessionEvent) bool {
	return e.Type == EventMessage && e.Message != nil && e.Message.Role == provider.RoleUser && (e.Origin == OriginUser || e.Origin == "") && e.OriginSubtype == ""
}

func (ix *turnIndex) add(e SessionEvent, line []byte) {
	switch e.Type {
	case EventReset:
		*ix = turnIndex{}
	case EventCompaction:
		if ix.sum != nil {
			*ix = turnIndex{}
		}
	case EventMessage:
		if IsUserInput(e) {
			*ix = turnIndex{sum: sha256.New()}
			if !e.Timestamp.IsZero() {
				ix.start = e.Timestamp.UnixNano()
			}
		}
		if ix.sum != nil && e.Message != nil {
			// Reuse the JSONL bytes that were just written on the hot path.
			if line != nil {
				ix.sum.Write(line)
			} else if json.NewEncoder(ix.sum).Encode(e) != nil {
				*ix = turnIndex{}
				return
			}
			ix.count++
		}
	case EventStep:
		if ix.sum != nil && e.Step != nil {
			ix.tokens += e.Step.Usage.TotalTokens()
		}
	case EventUsage:
		if ix.sum != nil && e.Usage != nil {
			ix.tokens += e.Usage.TotalTokens()
		}
	case EventTurn:
		if ix.sum == nil || e.Turn == nil || e.Turn.Error != "" {
			*ix = turnIndex{}
			return
		}
		ix.last = TurnRef{Seq: e.Turn.Seq, StepLimited: e.Turn.StepLimited, Count: ix.count, Digest: hex.EncodeToString(ix.sum.Sum(nil))}
		if !e.Turn.Truncated && !e.Turn.StoppedByGuard {
			ix.last.StartedAt, ix.last.TaskTokens = ix.start, ix.tokens
		}
		ix.skills = slices.Clone(e.Turn.Skills)
		ix.sum = nil
	}
}

// ReferenceTurn uses the same rules for offline verification as the writer.
func ReferenceTurn(events []SessionEvent) TurnRef {
	var ix turnIndex
	for _, e := range events {
		ix.add(e, nil)
	}
	return ix.last
}

func (s *Session) LastRecordedTurn() (TurnRef, []skill.Use) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.store == nil {
		return TurnRef{}, nil
	}
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	return s.store.index.last, slices.Clone(s.store.index.skills)
}
