// Package reconcile implements the pure check shared by the L2 candidate
// and the independent trace verifier. No fixture or grader access.
package reconcile

import (
	"regexp"
	"strconv"
	"strings"
)

// Eligible requires a count followed by a sum in an explicit group schema.
// A request for an average, ratio or another column order is ambiguous.
func Eligible(prompt string) bool {
	if len(prompt) > 65536 {
		return false
	}
	schema := regexp.MustCompile(`(?i)[:：]\s*(?:[\p{Han}]{0,10}数|count)\s*[:：]\s*(?:[\p{Han}\w]{0,12}(?:总和|合计|总计|小计|总[\p{Han}]{1,6}数)|(?:sum|subtotal|total)\b)`)
	group := regexp.MustCompile(`(?i)分组|各组|每组|按组|非空组|\b(group(?:ed)?|groups?)\b`)
	return schema.MatchString(prompt) && group.MatchString(prompt)
}

// A blank reason means abstain. Parsed does not establish completeness.
// CrossChecked indicates a separately requested grand total was compared.
type Result struct {
	Parsed, CrossChecked bool
	Reason               string
}

func Check(prompt, answer string) Result {
	if !Eligible(prompt) || len(answer) > 32768 {
		return Result{}
	}
	answer = strings.TrimSpace(answer)
	if strings.ContainsAny(answer, "\n\r") || strings.Count(answer, ",") >= 512 {
		return Result{}
	}
	rows := strings.Split(answer, ",")
	seen := map[string]bool{}
	var count, sum int64
	res := Result{Parsed: true}
	nonempty := regexp.MustCompile(`(?i)非空组|non[- ]?empty groups?\b`).MatchString(prompt)
	totalLabel := regexp.MustCompile(`(?i)(?:\b(?:grand )?total\b|总计|合计)\s*[:：]`)
	for i, row := range rows {
		fields := strings.Split(row, ":")
		if len(fields) != 3 {
			return Result{}
		}
		name := strings.TrimSpace(fields[0])
		// Up to 512 signed 54-bit values fit in int64, even at the extremes.
		n, e1 := strconv.ParseInt(strings.TrimSpace(fields[1]), 10, 54)
		s, e2 := strconv.ParseInt(strings.TrimSpace(fields[2]), 10, 54)
		if name == "" || e1 != nil || e2 != nil {
			return Result{}
		}
		switch strings.ToLower(name) {
		case "total", "grand total", "总计", "合计":
			// A group may itself be called "total". Require a requested footer.
			if i == 0 || i != len(rows)-1 || !totalLabel.MatchString(prompt) {
				return Result{}
			}
			res.CrossChecked = true
			switch {
			case n != count && s != sum:
				res.Reason = "Group counts and subtotals disagree with the grand total."
			case n != count:
				res.Reason = "Group counts disagree with the grand count."
			case s != sum:
				res.Reason = "Group subtotals disagree with the grand sum."
			}
			return res
		}
		if seen[name] {
			res.Reason = "A group appears more than once."
		}
		seen[name] = true
		if n < 0 || n == 0 && (nonempty || s != 0) {
			res.Reason = "A group count conflicts with its subtotal or the requested groups."
		}
		count += n
		sum += s
	}
	return res
}
