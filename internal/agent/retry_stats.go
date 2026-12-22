package agent

import "encoding/json"

// RetryStats contains no names, arguments, digests or result text.
// Count exact repeats separately from a first success with different arguments.
// Neither asserts that the task was fixed.
type RetryStats struct {
	MatchedErrors int `json:"paired_tool_errors,omitempty"`
	ChangedArgs   int `json:"first_success_changed_args,omitempty"`
	ExactRetries  int `json:"success_same_args_after_error,omitempty"`
}

type retryCall struct {
	name, fingerprint string
	batch             int
}

// RetryTracker is local to one user turn. A success from the same parallel
// batch as an error cannot count as a retry.
type RetryTracker struct {
	batch   int
	calls   map[string]retryCall
	latest  map[string]retryCall
	pending map[string]int
}

func (t *RetryTracker) BeginBatch() {
	t.batch++
	if t.calls == nil {
		t.calls = make(map[string]retryCall)
		t.latest = make(map[string]retryCall)
		t.pending = make(map[string]int)
	}
}

func (t *RetryTracker) Call(id, name string, args json.RawMessage) {
	if id == "" || name == "" || t.calls == nil {
		return
	}
	delete(t.calls, id)
	if !json.Valid(args) {
		return
	}
	t.calls[id] = retryCall{name, toolCallFingerprint(name, args), t.batch}
}

func (t *RetryTracker) Result(stats *RetryStats, id, name string, failed bool) {
	c, ok := t.calls[id]
	delete(t.calls, id)
	if !ok || c.name != name {
		return
	}
	if failed {
		stats.MatchedErrors++
		t.latest[name] = c
		t.pending[c.fingerprint] = c.batch
		return
	}
	if prev, ok := t.latest[name]; ok && prev.batch < c.batch {
		if prev.fingerprint != c.fingerprint {
			stats.ChangedArgs++
		}
		delete(t.latest, name)
	}
	if batch, ok := t.pending[c.fingerprint]; ok && batch < c.batch {
		stats.ExactRetries++
		delete(t.pending, c.fingerprint)
	}
}
