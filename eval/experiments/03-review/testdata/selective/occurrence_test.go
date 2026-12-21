package hooks_test

import (
	"context"
	"testing"

	"github.com/panzhenyu12/pagent/internal/harness/hooks"
)

func TestSkipFirstOrUnclearPosition(t *testing.T) {
	p := hooks.NewPipeline()
	for _, q := range []string{
		"找出每个订单首次扣款后有退款的记录，列出首次扣款时间。",
		"列出每个账户第一次付款和最后一次付款后没有确认的记录。",
		"List the first and last event per group without a later update.",
		"列出每个事件最大金额后没有恢复的时间戳。",
	} {
		v := hooks.CompleteView{Step: 2, UserInput: q, Answer: "ok"}
		if p.BeforeComplete(context.Background(), v).BouncePrompt != "" {
			t.Errorf("unexpected position advice for %q", q)
		}
	}
}
