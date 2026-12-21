package reconcile

import (
	"strings"
	"testing"
)

func TestReconcile(t *testing.T) {
	const p = "Group by category. Return group:count:subtotal,Total:count:sum."
	const zh = "按类别分组，输出 组名:请求数:ms总和，只列非空组。"
	const cn = "各组输出 名:次数:金额小计，末尾加 合计:总数:总和。"
	for _, c := range []struct {
		prompt, answer        string
		parsed, cross, review bool
	}{
		{p, "a:1:10,b:2:-8,Total:3:2", true, true, false},
		{p, "a:1:10,b:2:-8,Total:2:2", true, true, true},
		{p, "a:1:10,b:2:-8,Total:3:3", true, true, true},
		{cn, "甲:1:8,乙:2:8,合计:4:18", true, true, true},
		{zh, "a:1:5,a:2:10", true, false, true},
		{zh, "a:0:0", true, false, true},
		{zh, "a:1:0", true, false, false},
		{p, "a:0:0,b:1:0", true, false, false},
		{p, "a:0:1", true, false, true},
		{p, "a:-1:50", true, false, true},
		{p, "a:1:0,a:1:0,malformed", false, false, false},
		{p, "a:1:2.0,Total:2:2", false, false, false},
		{p, "a:1:9223372036854775807,Total:2:2", false, false, false},
		{p, "a:1:1,Total:1:1,b:2:4", false, false, false},
		{zh, "a:1:1,total:2:1", false, false, false},
		{zh, "a:1:1,b:3:2", true, false, false},
		{"按类别输出 类别:任务数:损失总秒数，只列非空组", "a:1:1", true, false, false},
		{"group:count:average", "a:1:3,a:1:3", false, false, false},
		{"说明如何排序", "a:1:3,a:1:3", false, false, false},
		{p, strings.Repeat("a:1:1,", 512) + "b:1:1", false, false, false},
	} {
		r := Check(c.prompt, c.answer)
		if r.Parsed != c.parsed || r.CrossChecked != c.cross || (r.Reason != "") != c.review {
			t.Errorf("input %q %q: %+v", c.prompt, c.answer, r)
		}
	}
}
