package hooks

import (
	"context"
	"regexp"
	"strings"
)

// Review only an explicit output-format conflict or a request for event
// positions whose eligibility depends on later events. Aggregates pass through.
type temporalReview struct{ NoopPipeline }

func NewPipeline() Pipeline { return temporalReview{} }

func has(s string, terms ...string) bool {
	for _, t := range terms {
		if strings.Contains(s, t) {
			return true
		}
	}
	return false
}

// Only infer a field separator from an explicit compact output template.
// An absent separator is a reason to ask for review, not to rewrite the answer.
func missingSeparator(q, answer string) bool {
	template := regexp.MustCompile(`(?:输出|列出|格式为|format:|output:|return:)\s*([\pL\d_]+(?:[/@:|#][\pL\d_]+)+)`)
	m := template.FindStringSubmatch(q)
	if m == nil {
		return false
	}
	for _, r := range m[1] {
		if strings.ContainsRune("/@:|#", r) && !strings.ContainsRune(answer, r) {
			return true
		}
	}
	return false
}

func (temporalReview) BeforeComplete(_ context.Context, v CompleteView) CompleteAdvice {
	if v.Step < 2 || v.Bounces != 0 || strings.TrimSpace(v.Answer) == "" {
		return CompleteAdvice{}
	}
	q := strings.ToLower(v.UserInput)
	if !has(q, "记录", "事件", "每个", "每组", ".csv", "record", "event", "per key", "per group") ||
		!has(q, "最后", "首次", "最近", "最大", "最终", "最晚", "末次", "last ", "first ", "latest ", "earliest ") {
		return CompleteAdvice{}
	}
	if missingSeparator(q, v.Answer) {
		return CompleteAdvice{BouncePrompt: "Check the requested output template. A field separator appears absent. Compare the field boundaries within each item against the separators BETWEEN items. Preserve all valid values and order. Use no tools. Return the full requested answer only."}
	}
	later := has(q, "后没有", "后有", "后无", "之后无", "此后", "随后", "再未", "未再", "since ", "followed by", "after the last", "subsequent", "later ")
	position := has(q, "列出", "列举", "位置", "时间戳", "序号", "哪一次", "list ", "position", "timestamp", "index", "sequence number")
	if !later || !position || !allowOccurrence(q) {
		return CompleteAdvice{}
	}
	return CompleteAdvice{BouncePrompt: "Verify the selected event positions independently. Use one focused rg_search on the original input for just the target event type and the later event type that can change eligibility. From those rows alone, map each full key to its last target position and test the later condition separately. Compare each draft position against the actual target rows. A position absent from those rows is invalid even if it is the final event. Preserve correct entries. Return only the full requested answer."}
}
