package aggregate

import (
	"context"
	"strings"
	"testing"
)

func TestLedger(t *testing.T) {
	const in = `{"rows":[{"group":"b","value":-3},{"group":"a","key":"x","value":7},{"group":"a","key":"x","value":7},{"group":"b","value":-3}]}`
	got, e := Run(context.Background(), in)
	if e != nil || got != `{"groups":[{"group":"a","count":1,"sum":7},{"group":"b","count":2,"sum":-6}],"count":3,"sum":1,"duplicates":1}` {
		t.Fatal(got, e)
	}
	for _, bad := range []string{`{"rows":[]}`, `{"rows":[{}]}`, `{"rows":[{"value":0.1}]}`, `{"rows":[{"value":1,"file":"x"}]}`, `{"rows":[{"key":"x","value":1},{"key":"x","value":2}]}`, `{"rows":[{"key":"x","value":1},{"key":"x","value":1,"group":"b"}]}`, `{"rows":[{"value":9223372036854775807},{"value":1}]}`, `{"rows":[{"value":-9223372036854775808},{"value":-1}]}`, strings.Repeat("x", 131073)} {
		if _, err := Run(context.Background(), bad); err == nil {
			t.Fatal("invalid contribution accepted")
		}
	}
	c, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Run(c, in); err == nil {
		t.Fatal("ignored cancellation")
	}
}
