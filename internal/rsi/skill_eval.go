package rsi

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/panzhenyu12/pagent/internal/agent"
)

type SkillReport struct {
	Name    string     `json:"name"`
	Offered int        `json:"offered"`
	Calls   int        `json:"calls"`
	Errors  int        `json:"errors"`
	Used    ReviewPair `json:"used"`
	Unused  ReviewPair `json:"unused"`
}

// Credit only retrieval of the exact reviewed procedure. Seeing the catalog
// or calling a different skill is insufficient evidence.
func skillReads(events []agent.SessionEvent, name, raw string) (offered bool, calls, failed int, err error) {
	pending := map[string]bool{}
	want := "# Skill: " + name + "\n\n" + raw
	for _, e := range events {
		if e.Step != nil && slices.Contains(e.Step.Tools, "read_skill") {
			offered = true
		}
		if e.Message == nil {
			continue
		}
		for _, c := range e.Message.ToolCalls {
			if c.Name != "read_skill" {
				continue
			}
			var a struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(c.Arguments, &a) != nil || strings.TrimSpace(a.Name) != name {
				continue
			}
			if !offered || c.ID == "" || pending[c.ID] {
				return false, 0, 0, fmt.Errorf("unregistered or duplicate skill call")
			}
			pending[c.ID] = true
			calls++
		}
		for _, v := range e.Message.ToolResults {
			if v.ToolName != "read_skill" {
				continue
			}
			if !pending[v.CallID] {
				if strings.HasPrefix(v.Content, "# Skill: "+name+"\n") {
					return false, 0, 0, fmt.Errorf("unmatched skill result")
				}
				continue
			}
			delete(pending, v.CallID)
			if v.IsError || strings.HasPrefix(v.Content, "[output truncated:") {
				failed++
				continue
			}
			if v.Content != want {
				return false, 0, 0, fmt.Errorf("skill differs from committed procedure")
			}
		}
	}
	if len(pending) > 0 {
		return false, 0, 0, fmt.Errorf("missing skill result")
	}
	return
}

func (d *Decision) assessSkill(root, dir string, c Changes, a, b []TrialResult) error {
	if d.Comparison.Invalid {
		return nil
	}
	path, err := gitRead(root, "diff", "--no-renames", "--name-only", c.Base, c.Head, "--")
	if err != nil {
		return err
	}
	path = strings.TrimSuffix(path, "\n")
	name := filepath.Base(filepath.Dir(path))
	if !splitName.MatchString(name) || path != skillPath(name) {
		return fmt.Errorf("expected a single skill edit")
	}
	raw, err := gitRead(root, "show", c.Head+":"+path)
	if err != nil {
		return err
	}
	if _, _, err = skillParts(raw); err != nil {
		return err
	}
	a, b = slices.Clone(a), slices.Clone(b)
	slices.SortFunc(a, trialOrder)
	slices.SortFunc(b, trialOrder)
	report := &SkillReport{Name: name}
	for i, t := range b {
		if t.Validity == ValidityInfraFailure || a[i].Validity == ValidityInfraFailure {
			continue
		}
		file := filepath.Join(dir, "traces", fmt.Sprintf("%s_t%d.jsonl", sanitizeTrialSlug(t.TaskID), t.TrialIdx))
		if f, e := os.Lstat(file); e != nil || !f.Mode().IsRegular() {
			return fmt.Errorf("missing regular skill trace")
		}
		events, e := agent.LoadAllSessionEvents(file)
		if e != nil {
			return e
		}
		offered, calls, failed, e := skillReads(events, name, raw)
		if e != nil {
			return e
		}
		if t.Validity == ValidityOK && offered == t.ToolFree {
			return fmt.Errorf("unexpected skill availability")
		}
		if offered {
			report.Offered++
		}
		report.Calls += calls
		report.Errors += failed
		if calls > failed {
			report.Used.add(a[i], t)
		} else {
			report.Unused.add(a[i], t)
		}
	}
	d.Skill = report
	if report.Used.Pairs == 0 && !d.Diagnostic {
		if d.Accepted {
			d.Reasons = nil
		}
		d.Accepted = false
		d.Reasons = append(d.Reasons, "no_skill_use")
	}
	return nil
}
