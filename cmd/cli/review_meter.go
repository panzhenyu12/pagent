package main

import (
	"context"

	"github.com/panzhenyu12/pagent/internal/provider"
)

// Count actual provider calls for reporting, without stopping a review mid-task.
type reviewMeter struct {
	provider.Provider
	calls int
}

func (m *reviewMeter) Complete(ctx context.Context, req provider.TurnRequest) (provider.TurnResponse, error) {
	m.calls++
	return m.Provider.Complete(ctx, req)
}
