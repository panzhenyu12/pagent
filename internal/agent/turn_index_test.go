package agent

import (
	"testing"
	"time"

	"github.com/panzhenyu12/pagent/internal/provider"
)

func TestReferenceTurnKeepsOriginalTimeAndCost(t *testing.T) {
	u := provider.NewUserMessage("show status")
	cost := provider.NormalizedUsage{UncachedInput: 10, CacheRead: 30, Output: 5}
	events := []SessionEvent{
		{Type: EventUsage, Usage: &cost},
		{Type: EventMessage, Timestamp: time.Unix(10, 0), Message: &u},
		{Type: EventStep, Step: &StepTrace{Usage: cost}},
		{Type: EventUsage, Usage: &cost},
		{Type: EventTurn, Turn: &TurnTrace{Seq: 2}},
		{Type: EventUsage, Usage: &cost},
	}
	ref := ReferenceTurn(events)
	if ref.StartedAt != events[1].Timestamp.UnixNano() || ref.TaskTokens != 90 || ref.Seq != 2 {
		t.Fatal(ref)
	}
	if got := ReferenceTurn(events[:4]); got != (TurnRef{}) {
		t.Fatal("unfinished turn", got)
	}
	events[4].Turn.Truncated = true
	if got := ReferenceTurn(events); got.StartedAt != 0 || got.Digest != ref.Digest {
		t.Fatal("truncated turn", got)
	}
}
