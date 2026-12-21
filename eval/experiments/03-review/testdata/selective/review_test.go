package hooks_test

import (
	"context"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/harness/hooks"
)

func TestSelectiveReview(t *testing.T) {
	const query = "每个账户最后一次扣款后没有退款的，列出该次扣款的时间戳。"
	p := hooks.NewPipeline()
	for _, tc := range []struct{ q, a, part string }{
		{query, "u1 10:30", "rg_search"},
		{"List the last matching event per key without a later cancellation.", "item 6", "rg_search"},
		{"每个订单以最近记录为准，输出 store/order|date。", "s1,abc|23", "separator"},
		{"每个订单以最近记录为准，输出 store/order|date。", "s1/abc|23", ""},
		{"统计每组最后一次扣款后有退款的记录数，输出总数。", "32", ""},
		{"列出每个文件的最近编辑时间。", "notes.md", ""},
		{"Return all event records.", "abc", ""},
	} {
		v := hooks.CompleteView{UserInput: tc.q, Answer: tc.a, Step: 3}
		note := p.BeforeComplete(context.Background(), v).BouncePrompt
		if (note == "") != (tc.part == "") || !strings.Contains(note, tc.part) {
			t.Errorf("unexpected review %q: %q", tc.q, note)
		}
		v.Bounces = 1
		if p.BeforeComplete(context.Background(), v).BouncePrompt != "" {
			t.Fatal("second review")
		}
	}
}
