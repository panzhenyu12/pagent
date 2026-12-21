package hooks

import (
	"context"
	"strings"
)

// The only experimental change is the decision at normal completion.
// No state, tool access, or changes to the initial request.
func NewPipeline() Pipeline { return temporalReview{} }

type temporalReview struct{ NoopPipeline }

func containsAny(s string, terms ...string) bool {
	for _, term := range terms {
		if strings.Contains(s, term) {
			return true
		}
	}
	return false
}

func (temporalReview) BeforeComplete(_ context.Context, v CompleteView) CompleteAdvice {
	if v.Bounces != 0 || v.Step < 2 || strings.TrimSpace(v.Answer) == "" {
		return CompleteAdvice{}
	}
	q := strings.ToLower(v.UserInput)
	records := containsAny(q, "记录", "事件", "每个", "每组", "分组", ".csv", "record", "event", "per key", "per group")
	timeOrder := containsAny(q, "首次", "最后", "最大", "最近", "最晚", "最终", "早于", "晚于", "先后", "末次", "first", "last", "latest", "earliest", "before", "after")
	selection := containsAny(q, "仅", "只计", "只统", "只考", "筛", "且", "符合", "满足", "忽略", "排除", "剔除", "之后", "保留", "没有", "only", "where", "exclude", "ignore", "without", "matching")
	output := containsAny(q, "输出", "列出", "列举", "列明", "返回", "return ", "output ", "list ")
	if !records || !timeOrder || !selection || !output {
		return CompleteAdvice{}
	}
	const verify = "Independently audit the draft against the source records already in context. Do not call tools. "
	const finish = " Check for missing or extra keys and ordering. Correct only proven discrepancies. Return the full answer in the requested format, no commentary."
	var check string
	switch {
	case containsAny(q, "后没有", "后有", "之后无", "后无", "此后", "随后", "since ", "followed by", "after the last", "subsequent"):
		check = "For each full key, locate the last MATCHING event, then test strictly later events separately. A later nonmatch does not move that event. Look up each reported position in the raw rows: does that very row satisfy the requested event predicate? Verify the exact event type before keeping its position."
	case containsAny(q, "重复", "移除", "撤销", "重新", "重置", "reset", "remove", "repeat", "revert"):
		check = "Reconstruct each key's final active interval from its last reset. Verify whether repeats preserve the first eligible position or replace it with the latest. Check exclusions after replay and trace every listed position back to its source row."
	default:
		check = "Distinguish selecting the latest record then testing it from filtering first then selecting the latest match. Follow the specified order per full key. Recheck ties, strict cutoffs, revisions and group membership. Re-sum contributions independently, separating events from distinct keys."
	}
	return CompleteAdvice{BouncePrompt: verify + check + finish}
}
