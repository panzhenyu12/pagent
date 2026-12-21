package main

import (
	"fmt"
	"strconv"
	"strings"
)

// Change the count, subtotal, or two offsetting subtotals while preserving
// the supplied grand total. Never use the reference answer as model input.
func perturb(answer string, idx int) (string, error) {
	rows := strings.Split(strings.TrimSpace(answer), ",")
	if len(rows) < 3 || idx < 0 || idx > 2 || !strings.HasPrefix(rows[len(rows)-1], "合计:") {
		return "", fmt.Errorf("expected ledger draft")
	}
	col := 2
	if idx == 0 {
		col = 1
	}
	for i, delta := range []int{1, -1} {
		if i == 1 && idx != 2 {
			break
		}
		fields := strings.Split(rows[i], ":")
		if len(fields) != 3 {
			return "", fmt.Errorf("expected three columns")
		}
		v, err := strconv.Atoi(fields[col])
		if err != nil {
			return "", err
		}
		fields[col] = strconv.Itoa(v + delta)
		rows[i] = strings.Join(fields, ":")
	}
	return strings.Join(rows, ","), nil
}
