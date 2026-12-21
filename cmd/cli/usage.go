package main

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/panzhenyu12/pagent/internal/provider"
)

func cacheHit(u provider.NormalizedUsage) string {
	if u.TotalInput() == 0 {
		return "—"
	}
	return fmt.Sprintf("%.1f%%", u.CacheHitRatio()*100)
}

func turnUsage(steps []provider.NormalizedUsage) provider.NormalizedUsage {
	var turn provider.NormalizedUsage
	for _, step := range steps {
		turn = turn.Add(step)
	}
	return turn
}

func formatUsageReport(total provider.NormalizedUsage, steps []provider.NormalizedUsage) string {
	var b strings.Builder
	b.WriteString("Cache hits · latest turn and session\n")
	const columns = "%-7s %8s %8s %8s %7s %7s\n"
	fmt.Fprintf(&b, columns, "Step", "Input", "Cached", "Miss", "Write", "Hit")
	row := func(label string, u provider.NormalizedUsage) {
		fmt.Fprintf(&b, "%-7s %8d %8d %8d %7d %7s\n", label, u.TotalInput(), u.CacheRead, u.UncachedInput, u.CacheWrite, cacheHit(u))
	}
	for i, step := range steps {
		row(fmt.Sprint(i+1), step)
	}
	row("Turn", turnUsage(steps))
	row("Session", total)
	fmt.Fprintf(&b, "Session output %d (reasoning %d)\nWeighted %.0f units · includes auxiliary calls",
		total.Output, total.Reasoning, total.WeightedUnits(provider.DefaultUsageWeights()))
	return b.String()
}

// Keep whole labels and percentages together even on narrow terminals.
func firstFit(width int, choices ...string) string {
	for _, s := range choices {
		if lipgloss.Width(s) <= width {
			return s
		}
	}
	return ""
}

func formatUsageBar(width int, total provider.NormalizedUsage, steps []provider.NormalizedUsage) string {
	var last provider.NormalizedUsage
	if len(steps) > 0 {
		last = steps[len(steps)-1]
	}
	l, t, s := cacheHit(last), cacheHit(turnUsage(steps)), cacheHit(total)
	rates := fmt.Sprintf("Last %s Turn %s Session %s", l, t, s)
	tokens := fmt.Sprintf("In %s Out %s", fmtTokens(total.TotalInput()), fmtTokens(total.Output))
	return firstFit(width,
		fmt.Sprintf("Cache  Last %s · Turn %s · Session %s  │  %s Think %s", l, t, s, tokens, fmtTokens(total.Reasoning)),
		"Cache  "+rates+"  │  "+tokens,
		rates+"  "+tokens,
		"Cache  "+rates, rates,
		fmt.Sprintf("L %s T %s S %s", l, t, s),
		"Last "+l+" Turn "+t, "Last "+l)
}
