package experience

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestLifecycle(t *testing.T) {
	file := filepath.Join(t.TempDir(), "personal", "journal")
	apply := func(e Event, ok bool) *State {
		t.Helper()
		s, err := Journal(file, &e)
		if ok != (err == nil) {
			t.Fatalf("%s ok=%v error=%v", e.Action, ok, err)
		}
		return s
	}
	apply(Event{Action: "observe", Observation: &Observation{"case-a", "Wrong key from another row."}}, true)
	apply(Event{Action: "observe", Observation: &Observation{"case-b", "Use a later update."}}, true)
	draft := Draft{Observations: []int{1}, Scope: "event claims", Exception: "filtered source", Rule: "Check the cited key."}
	apply(Event{Action: "draft", Draft: &draft}, true)
	apply(Event{Action: "enable", Version: 1, Confirm: true}, false)
	check := Evidence{Receipt: strings.Repeat("1", 64), Rule: draft.Rule, Tasks: []string{"case-a"}, Samples: 4, Before: 2, FixedPass: 3, RoutedPass: 3, FixedUnits: 40, RoutedUnits: 30}
	verify := Event{Action: "verify", Version: 1, Evidence: &check}
	apply(verify, false)
	check.Tasks = []string{"new"}
	check.CheckContract = true
	apply(verify, false)
	check.CheckContract = false
	check.CheckOutcomes = true
	apply(verify, false)
	check.CheckPages = true
	apply(verify, false)
	check.CheckPages = false
	check.CheckOutcomes = false
	check.Rule = "Different."
	apply(verify, false)
	check.Rule = draft.Rule
	apply(verify, true)
	apply(verify, false)
	apply(Event{Action: "enable", Version: 1}, false)
	apply(Event{Action: "enable", Version: 1, Confirm: true}, true)
	draft.Observations = []int{2}
	draft.Rule = "Confirm the latest row."
	draft.CheckContract = true
	apply(Event{Action: "draft", Draft: &draft}, true)
	check.CheckContract = true
	check.Rule = draft.Rule
	check.Tasks = []string{"fresh"}
	check.Receipt = strings.Repeat("2", 64)
	verify.Version = 2
	apply(verify, true)
	apply(Event{Action: "enable", Version: 2, Confirm: true}, true)
	active, err := ActiveRule(file)
	if err != nil || active.Rule != draft.Rule || !active.CheckContract {
		t.Fatal(active, err)
	}
	apply(Event{Action: "rollback", Version: 1}, false)
	apply(Event{Action: "rollback", Version: 1, Confirm: true}, true)
	apply(Event{Action: "disable", Version: 2}, false)
	apply(Event{Action: "disable", Version: 1}, true)
	if _, err := ActiveRule(file); err == nil {
		t.Fatal("disabled check loaded")
	}
	draft.Parents = []int{1, 2}
	draft.Observations = nil
	s := apply(Event{Action: "draft", Draft: &draft}, true)
	if !slices.Equal(s.Versions[2].Sources, []string{"case-a", "case-b", "fresh", "new"}) {
		t.Fatal(s)
	}
	verify.Version = 3
	apply(verify, false)
	check.Tasks = []string{"newest"}
	check.Receipt = strings.Repeat("3", 64)
	check.Hurt = 1
	if apply(verify, true).Versions[2].Status != "rejected" {
		t.Fatal("regression accepted")
	}
	apply(Event{Action: "enable", Version: 3, Confirm: true}, false)
	apply(Event{Action: "observe", Observation: &Observation{"case", "Bearer sensitive"}}, false)
	if err := os.Chmod(file, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Journal(file, nil); err == nil {
		t.Fatal("public journal loaded")
	}
}

func TestConcurrentObservations(t *testing.T) {
	file := filepath.Join(t.TempDir(), "log")
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if _, err := Journal(file, &Event{Action: "observe", Observation: &Observation{"sample", "abstract recovery"}}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	s, err := Journal(file, nil)
	if err != nil || len(s.Observations) != 10 {
		t.Fatal(s, err)
	}
	if err := os.WriteFile(file, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Journal(file, nil); err == nil {
		t.Fatal("accepted broken log")
	}
}
