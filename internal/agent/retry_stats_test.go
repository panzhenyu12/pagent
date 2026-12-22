package agent

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRetryTracking(t *testing.T) {
	var r RetryTracker
	var s RetryStats
	call := func(id, args string, fail bool) {
		r.Call(id, "private", json.RawMessage(args))
		r.Result(&s, id, "private", fail)
	}
	r.BeginBatch()
	call("1", `{"x":1,"y":2}`, true)
	call("2", `{"y":2,"x":1}`, false)
	if s.ExactRetries != 0 {
		t.Fatal("credited parallel call")
	}
	r.BeginBatch()
	call("3", `{"x":2}`, false)
	r.BeginBatch()
	call("4", `{"y":2, "x":1}`, false)
	call("5", `{}`, true)
	r = RetryTracker{}
	r.BeginBatch()
	call("6", `{}`, false)
	b, _ := json.Marshal(s)
	if s.ChangedArgs != 1 || s.ExactRetries != 1 || s.MatchedErrors != 2 || strings.Contains(string(b), "private") {
		t.Fatal(s)
	}
}
