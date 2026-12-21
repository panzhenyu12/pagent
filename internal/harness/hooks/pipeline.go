package hooks

// NewPipeline is called once per session. The default preserves the original loop.
func NewPipeline() Pipeline { return NoopPipeline{} }
