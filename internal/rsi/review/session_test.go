package review

import (
	"context"
	"fmt"
	"slices"

	"github.com/panzhenyu12/pagent/internal/provider"
)

type mockProvider struct {
	requests  []provider.TurnRequest
	responses []provider.TurnResponse
}

func newMockProvider(_, _ string, responses ...provider.TurnResponse) *mockProvider {
	return &mockProvider{responses: responses}
}
func (*mockProvider) Name() string  { return "mock" }
func (*mockProvider) Model() string { return "offline" }
func (m *mockProvider) Complete(_ context.Context, r provider.TurnRequest) (provider.TurnResponse, error) {
	i := len(m.requests)
	r.Messages = slices.Clone(r.Messages)
	m.requests = append(m.requests, r)
	if i >= len(m.responses) {
		return provider.TurnResponse{}, fmt.Errorf("unexpected call")
	}
	return m.responses[i], nil
}
