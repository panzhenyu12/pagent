// Package experience stores one opt-in family of conflict checks per local
// journal. The journal is trusted personal configuration, never workspace input.
package experience

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

type Observation struct {
	Source string `json:"source"`
	Note   string `json:"note"`
}
type Draft struct {
	CheckPages    bool   `json:"check_pages,omitempty"`
	CheckOutcomes bool   `json:"check_outcomes,omitempty"`
	CheckFilters  bool   `json:"check_filters,omitempty"`
	CheckContract bool   `json:"check_contract,omitempty"`
	Observations  []int  `json:"observations,omitempty"`
	Parents       []int  `json:"parents,omitempty"`
	Scope         string `json:"scope"`
	Exception     string `json:"exception"`
	Rule          string `json:"rule"`
}
type Evidence struct {
	CheckPages    bool     `json:"check_pages,omitempty"`
	CheckOutcomes bool     `json:"check_outcomes,omitempty"`
	CheckFilters  bool     `json:"check_filters,omitempty"`
	CheckContract bool     `json:"check_contract,omitempty"`
	Receipt       string   `json:"receipt"`
	Rule          string   `json:"rule"`
	Tasks         []string `json:"tasks"`
	Samples       int      `json:"samples"`
	Before        int      `json:"before"`
	FixedPass     int      `json:"fixed_pass"`
	RoutedPass    int      `json:"routed_pass"`
	Hurt          int      `json:"hurt"`
	FixedUnits    float64  `json:"fixed_units"`
	RoutedUnits   float64  `json:"routed_units"`
}
type Event struct {
	At          time.Time    `json:"at"`
	Action      string       `json:"action"`
	Version     int          `json:"version,omitempty"`
	Observation *Observation `json:"observation,omitempty"`
	Draft       *Draft       `json:"draft,omitempty"`
	Evidence    *Evidence    `json:"evidence,omitempty"`
	Confirm     bool         `json:"confirm,omitempty"`
}
type Revision struct {
	Draft
	Version  int       `json:"version"`
	Sources  []string  `json:"sources"`
	Status   string    `json:"status"`
	Evidence *Evidence `json:"validation,omitempty"`
}
type State struct {
	Observations []Observation `json:"observations"`
	Versions     []Revision    `json:"versions"`
	Active       int           `json:"active"`
	History      []Event       `json:"history"`
}

var label = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,96}$`)
var secret = regexp.MustCompile(`(?i)sk-[a-z0-9_-]{12,}|bearer\s+|api[_-]?key\s*[:=]|private key|://|/Users/|/home/`)
var digest = regexp.MustCompile(`^[0-9a-f]{64}$`)

func clean(s string) bool {
	return s != "" && strings.TrimSpace(s) == s && len(s) <= 512 && !strings.ContainsAny(s, "\r\n\x00") && !secret.MatchString(s)
}

func (s *State) revision(n int) *Revision {
	if n <= 0 || n > len(s.Versions) {
		return nil
	}
	return &s.Versions[n-1]
}

func (s *State) add(d Draft) error {
	if d.CheckPages && !d.CheckOutcomes {
		return fmt.Errorf("page evidence requires outcome checks")
	}
	if d.CheckOutcomes && (d.CheckFilters || d.CheckContract) {
		return fmt.Errorf("outcome validation is independent of format checks")
	}
	if d.CheckFilters && !d.CheckContract {
		return fmt.Errorf("filter validation requires output contract checks")
	}
	if !clean(d.Rule) || !clean(d.Scope) || !clean(d.Exception) {
		return fmt.Errorf("supply short sanitized rule, scope and exception")
	}
	var sources []string
	for i, n := range d.Observations {
		if n <= 0 || n > len(s.Observations) || slices.Contains(d.Observations[:i], n) {
			return fmt.Errorf("invalid observation")
		}
		sources = append(sources, s.Observations[n-1].Source)
	}
	for i, n := range d.Parents {
		parent := s.revision(n)
		if parent == nil || slices.Contains(d.Parents[:i], n) {
			return fmt.Errorf("invalid parent")
		}
		sources = append(sources, parent.Sources...)
		if parent.Evidence != nil {
			sources = append(sources, parent.Evidence.Tasks...)
		}
	}
	if len(sources) == 0 {
		return fmt.Errorf("a draft needs an observation or parent")
	}
	slices.Sort(sources)
	s.Versions = append(s.Versions, Revision{Draft: d, Version: len(s.Versions) + 1, Sources: slices.Compact(sources), Status: "draft"})
	return nil
}

func (v *Revision) validate(e *Evidence) error {
	if v.Status != "draft" || e == nil || e.Rule != v.Rule || e.CheckPages != v.CheckPages || e.CheckOutcomes != v.CheckOutcomes || e.CheckFilters != v.CheckFilters || e.CheckContract != v.CheckContract || !digest.MatchString(e.Receipt) || len(e.Tasks) == 0 ||
		e.Samples < len(e.Tasks) || min(e.Before, e.FixedPass, e.RoutedPass, e.Hurt) < 0 || max(e.Before, e.FixedPass, e.RoutedPass) > e.Samples ||
		e.Hurt > e.Before || e.Hurt > e.Samples-e.RoutedPass || e.FixedUnits <= 0 || e.RoutedUnits <= 0 {
		return fmt.Errorf("invalid validation or mismatched rule")
	}
	for i, id := range e.Tasks {
		if !label.MatchString(id) || slices.Contains(v.Sources, id) || slices.Contains(e.Tasks[:i], id) {
			return fmt.Errorf("validation requires independent tasks")
		}
	}
	v.Evidence = e
	v.Status = "rejected"
	if e.RoutedPass > e.Before && e.Hurt == 0 && e.RoutedPass >= e.FixedPass && e.RoutedUnits < e.FixedUnits {
		v.Status = "verified"
	}
	return nil
}

// Replaying every transition also rejects edits that bypass the state machine.
func (s *State) apply(e Event) error {
	if e.At.IsZero() || (e.Observation != nil) != (e.Action == "observe") || (e.Draft != nil) != (e.Action == "draft") ||
		(e.Evidence != nil) != (e.Action == "verify") || e.Confirm != (e.Action == "enable" || e.Action == "rollback") {
		return fmt.Errorf("inconsistent event or missing explicit confirmation")
	}
	v := s.revision(e.Version)
	if e.Action == "observe" || e.Action == "draft" {
		if e.Version != 0 {
			return fmt.Errorf("unexpected version")
		}
	} else if v == nil {
		return fmt.Errorf("unknown version")
	}
	switch e.Action {
	case "observe":
		if !label.MatchString(e.Observation.Source) || !clean(e.Observation.Note) {
			return fmt.Errorf("use a source label and a short sanitized observation")
		}
		s.Observations = append(s.Observations, *e.Observation)
	case "draft":
		if err := s.add(*e.Draft); err != nil {
			return err
		}
	case "verify":
		if err := v.validate(e.Evidence); err != nil {
			return err
		}
	case "enable", "rollback":
		if e.Action == "enable" && v.Status != "verified" || e.Action == "rollback" && v.Status != "disabled" {
			return fmt.Errorf("enable requires verification, rollback requires a previously active version")
		}
		if old := s.revision(s.Active); old != nil {
			old.Status = "disabled"
		}
		v.Status = "active"
		s.Active = e.Version
	case "disable":
		if s.Active != e.Version {
			return fmt.Errorf("not active")
		}
		v.Status = "disabled"
		s.Active = 0
	default:
		return fmt.Errorf("unknown experience action")
	}
	s.History = append(s.History, e)
	return nil
}

// Journal entries are newline-delimited. Use the same lock when reading so a
// concurrent activation cannot expose a partial record.
func Journal(file string, event *Event) (*State, error) {
	flags, lock := os.O_RDONLY, syscall.LOCK_SH
	if event != nil {
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			return nil, err
		}
		flags, lock = os.O_RDWR|os.O_APPEND, syscall.LOCK_EX
		if event.Action == "observe" {
			flags |= os.O_CREATE
		}
	}
	f, err := os.OpenFile(file, flags|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("expected a private journal file (0600)")
	}
	if err = syscall.Flock(int(f.Fd()), lock); err != nil {
		return nil, err
	}
	var s State
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	for {
		var e Event
		if err := dec.Decode(&e); err == io.EOF {
			break
		} else if err != nil {
			return nil, err
		}
		if err := s.apply(e); err != nil {
			return nil, err
		}
	}
	if event != nil {
		event.At = time.Now().UTC()
		if err := s.apply(*event); err != nil {
			return nil, err
		}
		if err := json.NewEncoder(f).Encode(event); err != nil {
			return nil, err
		}
		if err := f.Sync(); err != nil {
			return nil, err
		}
	}
	return &s, nil
}

func ActiveRule(file string) (Draft, error) {
	s, err := Journal(file, nil)
	if err != nil {
		return Draft{}, err
	}
	v := s.revision(s.Active)
	if v == nil {
		return Draft{}, fmt.Errorf("no active verified experience")
	}
	return v.Draft, nil
}
