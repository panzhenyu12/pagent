package harness

// These constants are kernel policy, independent of editable config.json.
// Explicit personal CLI overrides are applied after config loading. RSI uses
// the stricter value of the kernel, the candidate configuration and its flags.
const MaxOutputTokens = 65536

func capped[T int | float64](p *T, ceiling T) *T {
	if p == nil || *p <= ceiling {
		return p
	}
	return &ceiling
}

func (cfg Config) Limited() Config {
	g, o := &cfg.Guard, &cfg.OutputGuard
	g.MaxSteps = capped(g.MaxSteps, 150)
	g.MaxWeightedBudget = capped(g.MaxWeightedBudget, 5_000_000)
	g.MaxRepeatCalls = capped(g.MaxRepeatCalls, 4)
	cfg.MaxOutputTokens = capped(cfg.MaxOutputTokens, MaxOutputTokens)
	cfg.MaxContinuations = capped(cfg.MaxContinuations, 2)
	cfg.ToolTimeoutSecs = capped(cfg.ToolTimeoutSecs, 30)
	o.MaxLines = capped(o.MaxLines, 120)
	o.MaxBytes = capped(o.MaxBytes, 12*1024)
	o.HeadLines = capped(o.HeadLines, 30)
	o.TailLines = capped(o.TailLines, 20)
	o.HeadBytes = capped(o.HeadBytes, 3072)
	o.TailBytes = capped(o.TailBytes, 2048)
	return cfg
}

func (cfg Config) EvalOutputTokens(flag int) int {
	if cfg.MaxOutputTokens != nil && *cfg.MaxOutputTokens > 0 && (flag <= 0 || *cfg.MaxOutputTokens < flag) {
		flag = *cfg.MaxOutputTokens
	}
	return max(0, min(MaxOutputTokens, flag))
}
