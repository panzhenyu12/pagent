// Package hooks defines the frozen interface for session-local experiments.
// Views contain values only. No mutable provider requests or tool registries
// cross this boundary. Hooks must be concurrency-safe and honor cancellation.
package hooks

import "context"

type Pipeline interface {
	BeforeModelCall(context.Context, ModelCallView) ModelCallAdvice
	PostProcessToolOutput(context.Context, ToolOutputView) string
	BeforeCompact(context.Context, CompactView) CompactAdvice
	BeforeComplete(context.Context, CompleteView) CompleteAdvice
	RegisterExtraTools(ToolRegistrar)
}

type ModelCallView struct {
	Step                       int
	TurnStart, DisableToolUse  bool
	Provider, Model, UserInput string
}
type ModelCallAdvice struct{ AppendUserNotes string }
type ToolOutputView struct {
	ToolName, Content, ArtifactID string
	IsError                       bool
}
type CompactView struct{ Messages, KeepRecentMessages int }
type CompactAdvice struct {
	SummaryDirectives  string
	ProtectRecentTurns int
}
type CompleteView struct {
	Step, Bounces     int
	UserInput, Answer string
}
type CompleteAdvice struct{ BouncePrompt string }

// Extra tools are name-prefixed, sorted and assigned risk by the kernel.
// Handlers receive JSON text and no filesystem, provider or registry handle.
type ExtraTool struct {
	Name, Description, InputSchema string
	Run                            func(context.Context, string) (string, error)
}
type ToolRegistrar interface{ Register(ExtraTool) error }

type NoopPipeline struct{}

func (NoopPipeline) BeforeModelCall(context.Context, ModelCallView) ModelCallAdvice {
	return ModelCallAdvice{}
}
func (NoopPipeline) PostProcessToolOutput(context.Context, ToolOutputView) string { return "" }
func (NoopPipeline) BeforeCompact(context.Context, CompactView) CompactAdvice     { return CompactAdvice{} }
func (NoopPipeline) BeforeComplete(context.Context, CompleteView) CompleteAdvice {
	return CompleteAdvice{}
}
func (NoopPipeline) RegisterExtraTools(ToolRegistrar) {}
