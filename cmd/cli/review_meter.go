package main

import (
	"context"
	"errors"

	"github.com/panzhenyu12/pagent/internal/provider"
)

// One serial worker owns the meter. Count every model dispatch, including
// evidence repairs, pagination and independent audits, against the same cap.
type reviewMeter struct {
	provider.Provider
	limit, calls int
	exhausted    bool
}

func (m *reviewMeter) Complete(ctx context.Context, req provider.TurnRequest) (provider.TurnResponse, error) {
	if m.limit > 0 && m.calls >= m.limit {
		m.exhausted = true
		return provider.TurnResponse{}, errors.New("automatic review request budget exhausted")
	}
	m.calls++
	return m.Provider.Complete(ctx, req)
}
