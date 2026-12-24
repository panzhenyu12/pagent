package review

import (
	"encoding/json"
	"path"
	"regexp"
	"strings"

	"github.com/panzhenyu12/pagent/internal/provider"
)

// Explicit obligations keep informational filenames and example commands
// out of the repair gate. Match the exact command in the workspace root.
var devChecks = regexp.MustCompile("(?im)^(?:verify|verification command|验证命令)[ \\t]*[:：][ \\t]*[\x60]?([^\x60\\r\\n]+)[\x60]?[ \\t]*$")
var devFiles = regexp.MustCompile(`(?im)^(?:update files|files to update|修改文件)[ \t]*[:：][ \t]*([^\r\n]+)$`)
var devPath = regexp.MustCompile(`^[a-zA-Z0-9_./-]+$`)
var devPass = regexp.MustCompile("(?i)^(?:pass(?:ed)?|tests? passed|all tests passed|测试通过|全部通过|通过)[.!。！]?$")

const devRepair = "Check the current work against the request once more. Inspect related callers and fix outstanding changes within the user's permission. Run the requested verification in a separate step after the last edit. A narrower test cannot clear a failed full check. If blocked, report what is unverified. Keep the requested answer format."
const devUnverified = "Verification incomplete. The requested changes and check are not confirmed on the final revision."

type DevEvidence struct {
	Required bool
	Missing  bool
	Failed   bool
	Stale    bool
	Verified bool
	Narrow   bool
}

func (e DevEvidence) Advice() string {
	if !e.Required || e.Verified && !e.Missing {
		return ""
	}
	var reason string
	switch {
	case e.Stale:
		reason = "Stale verification."
	case e.Narrow:
		reason = "Only a different check passed."
	case e.Failed:
		reason = "Requested check failed."
	case e.Missing:
		reason = "A required file was not updated."
	default:
		reason = "Missing verification."
	}
	return reason + " Fix omissions, rerun the requested check after edits, then reply only in the requested format."
}

// VerboseAdvice reproduces the original experimental contrast offline.
func (e DevEvidence) VerboseAdvice() string {
	if !e.Required || e.Verified && !e.Missing {
		return ""
	}
	var notes []string
	if e.Missing {
		notes = append(notes, "A required file has no successful write.")
	}
	if e.Failed {
		notes = append(notes, "The required check failed or returned no usable exit status.")
	}
	if e.Stale {
		notes = append(notes, "The check predates or ran alongside an edit.")
	}
	if e.Narrow {
		notes = append(notes, "A different check succeeded.")
	}
	if !e.Verified && !e.Failed && !e.Stale {
		notes = append(notes, "No passing result for the requested verification.")
	}
	return strings.Join(notes, " ") + " " + devRepair
}

// Evaluate a single turn in tool batches, not by arrival order. A parallel
// edit invalidates every check in that batch, even one returned last.
func DevelopmentEvidence(prompt string, msgs []provider.Message) DevEvidence {
	var e DevEvidence
	checks := devChecks.FindAllStringSubmatch(prompt, 2)
	files := devFiles.FindAllStringSubmatch(prompt, 2)
	if len(checks) != 1 || len(files) > 1 {
		return e
	}
	required := strings.TrimSpace(checks[0][1])
	if (!testCommand.MatchString(required) && !buildCommand.MatchString(required)) || strings.ContainsAny(required, ";&|$<>\\\n\r\x60") {
		return e
	}
	pending := map[string]bool{}
	if len(files) == 1 {
		for _, f := range strings.FieldsFunc(files[0][1], func(r rune) bool { return r == ',' || r == '，' || r == '、' }) {
			f = strings.Trim(strings.TrimSpace(f), "\x60")
			if !devPath.MatchString(f) || path.IsAbs(f) || strings.HasPrefix(path.Clean(f), "..") {
				return e
			}
			pending[path.Clean(f)] = true
		}
	}
	e.Required = true
	var calls map[string]provider.ToolCall
	attempted := false
	for _, m := range msgs {
		if m.Role == provider.RoleAssistant {
			calls = map[string]provider.ToolCall{}
			for _, c := range m.ToolCalls {
				calls[c.ID] = c
			}
		}
		if m.Role != provider.RoleTool {
			continue
		}
		edited, ran, bad := false, false, false
		for _, r := range m.ToolResults {
			c, ok := calls[r.CallID]
			if !ok || c.Name != r.ToolName {
				continue
			}
			delete(calls, r.CallID)
			var a struct{ Path, Command, Workdir string }
			if json.Unmarshal(c.Arguments, &a) != nil {
				continue
			}
			switch c.Name {
			case "write_file":
				if !r.IsError {
					edited = true
					delete(pending, path.Clean(a.Path))
				}
			case "exec":
				command := strings.TrimSpace(a.Command)
				first, _, _ := strings.Cut(r.Content, "\n")
				pass := !r.IsError && first == "exit_code: 0"
				if strings.ContainsAny(command, ";&|$<>\x60\n\r") {
					edited = true
					continue
				}
				if command == required && (a.Workdir == "" || path.Clean(a.Workdir) == ".") {
					ran = true
					bad = bad || !pass
				} else if pass && (testCommand.MatchString(command) || buildCommand.MatchString(command)) {
					e.Narrow = true
				} else if !testCommand.MatchString(command) && !buildCommand.MatchString(command) {
					// An opaque shell action could have modified the tree.
					edited = true
				}
			}
		}
		if ran {
			attempted = true
			e.Failed = bad
			e.Verified = !bad
			e.Stale = false
			e.Narrow = false
		}
		if edited {
			e.Verified = false
			e.Stale = attempted
		}
	}
	e.Missing = len(pending) > 0
	return e
}

func unsupportedDevPass(prompt, answer string, msgs []provider.Message) bool {
	e := DevelopmentEvidence(prompt, msgs)
	if !e.Required || e.Verified && !e.Missing {
		return false
	}
	text, _, _ := strings.Cut(strings.TrimSpace(answer), "\n")
	text = strings.TrimSpace(text)
	if devPass.MatchString(text) {
		return true
	}
	command := strings.TrimSpace(devChecks.FindStringSubmatch(prompt)[1])
	return strings.EqualFold(strings.TrimSuffix(text, "."), command+" passed") ||
		strings.TrimSuffix(text, "。") == command+" 通过"
}
