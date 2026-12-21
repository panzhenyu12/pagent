package hooks_test

import (
	"context"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/harness/hooks"
)

func TestTemporalReview(t *testing.T) {
	const query = "每个订单最后一次付款后没有退款的，列出付款时间。"
	p := hooks.NewPipeline()
	for _, tc := range []struct {
		query string
		want  string
	}{
		{query, "MATCHING"},
		{"Return only events matching a charge without a refund after the last payment.", "MATCHING"},
		{"对所有事件，忽略无效行。移除后重新激活，重复出现保留首次序号，输出编号。", "interval"},
		{"按记录分组，选最大版本再筛选，返回总收入。", "Re-sum"},
		{"List only the latest record per group.", "Re-sum"},
		{"解释一下如何按时间排序。", ""},
		{"读取记录，输出所有记录。", ""},
		{"输出最后一次提问。", ""},
	} {
		view := hooks.CompleteView{UserInput: tc.query, Step: 2, Answer: "private draft"}
		note := p.BeforeComplete(context.Background(), view).BouncePrompt
		if (note == "") != (tc.want == "") || !strings.Contains(note, tc.want) || strings.Contains(note, view.Answer) || strings.Contains(note, tc.query) {
			t.Errorf("unexpected review for %q: %q", tc.query, note)
		}
	}
	for _, v := range []hooks.CompleteView{
		{UserInput: query, Step: 1, Answer: "ok"}, {UserInput: query, Step: 2, Answer: "   "},
		{UserInput: query, Step: 3, Answer: "ok", Bounces: 1},
	} {
		if p.BeforeComplete(context.Background(), v).BouncePrompt != "" {
			t.Error("review should be skipped", v)
		}
	}
}
