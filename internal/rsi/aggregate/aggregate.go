// Package aggregate implements an in-memory, deterministic integer ledger.
// The same source is embedded in the reviewed L2 template.
package aggregate

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
)

const Name = "aggregate"
const Schema = `{"type":"object","properties":{"rows":{"type":"array","minItems":1,"maxItems":1024,"items":{"type":"object","properties":{"group":{"type":"string","description":"Group label, omit for a single group."},"key":{"type":"string","description":"Optional globally unique complete identity. Omit to count every occurrence."},"value":{"type":"integer","description":"Signed integer contribution. Use 0 for count only."}},"required":["value"],"additionalProperties":false}}},"required":["rows"],"additionalProperties":false}`
const Description = "Group rows, count and sum exact signed integers. Repeated identical nonempty keys count once globally; conflicting keys are rejected. Omit key to keep duplicates. "

type row struct {
	Group string `json:"group"`
	Key   string `json:"key"`
	Value *int64 `json:"value"`
}
type subtotal struct {
	Group string `json:"group"`
	Count int    `json:"count"`
	Sum   int64  `json:"sum"`
}
type output struct {
	Groups     []subtotal `json:"groups"`
	Count      int        `json:"count"`
	Sum        int64      `json:"sum"`
	Duplicates int        `json:"duplicates"`
}

func plus(a, b int64) (int64, error) {
	if b > 0 && a > math.MaxInt64-b || b < 0 && a < math.MinInt64-b {
		return 0, fmt.Errorf("integer sum overflows")
	}
	return a + b, nil
}

// Run has no access to tools, files, evaluator state or model credentials.
func Run(ctx context.Context, raw string) (string, error) {
	var in struct {
		Rows []row `json:"rows"`
	}
	if len(raw) > 131072 || !json.Valid([]byte(raw)) {
		return "", fmt.Errorf("expected a bounded JSON object")
	}
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil || len(in.Rows) < 1 || len(in.Rows) > 1024 {
		return "", fmt.Errorf("expected 1 to 1024 rows with integer values")
	}
	var out output
	seen := make(map[string]row)
	indexes := make(map[string]int)
	for i, r := range in.Rows {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if len(r.Key) > 512 || len(r.Group) > 256 || r.Value == nil {
			return "", fmt.Errorf("invalid row %d", i+1)
		}
		if r.Key != "" {
			if prev, found := seen[r.Key]; found {
				if prev.Group != r.Group || *prev.Value != *r.Value {
					return "", fmt.Errorf("conflicting duplicate key at row %d", i+1)
				}
				out.Duplicates++
				continue
			}
			seen[r.Key] = r
		}
		j, found := indexes[r.Group]
		if !found {
			j = len(out.Groups)
			indexes[r.Group] = j
			out.Groups = append(out.Groups, subtotal{Group: r.Group})
		}
		g := &out.Groups[j]
		var err error
		if g.Sum, err = plus(g.Sum, *r.Value); err != nil {
			return "", err
		}
		if out.Sum, err = plus(out.Sum, *r.Value); err != nil {
			return "", err
		}
		g.Count++
		out.Count++
	}
	sort.Slice(out.Groups, func(i, j int) bool { return out.Groups[i].Group < out.Groups[j].Group })
	b, err := json.Marshal(out)
	return string(b), err
}
