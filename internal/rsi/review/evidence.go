package review

import (
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/provider"
)

// EvidenceRule is also the fixed-review control in the paired experiment.
// Never interpolate model output, filenames or commands in this instruction.
const EvidenceRule = "Check for missing evidence. Read needed omitted ranges or verification sources before concluding. Do not claim a check passed without supporting results."

var (
	searchMatch     = regexp.MustCompile(`^(.+?):\d+:`)
	pageHeader      = regexp.MustCompile(`^\[(file|artifact) (.+) \| lines (\d+)-(\d+) of (\d+)\]$`)
	resumeHint      = regexp.MustCompile(`^read_file\(path=("(?:\\.|[^"\\])*"), start_line=(\d+), end_line=\d+\)$`)
	limitedRequest  = regexp.MustCompile(`(?i)\b(?:only (?:the )?(?:first|last)|first \d+ (?:lines?|matches?|rows?|entries)|top \d+|one example|a sample of)\b|(?:仅|只)(?:需|要|看|查|返回|列出|取|读)*(?:前|最后|首|举例|一条|一个)`)
	completeRequest = regexp.MustCompile(`(?i)\b(?:all|every|entire|complete list|full list|total|count|each)\b|全部|所有|完整|总数|逐条|每个|每一`)
	verifyRequest   = regexp.MustCompile(`(?i)\b(?:verif(?:y|ied|ication)|validate|evidence|proof|confirm|cross-check|attestations?|test results?)\b|验证|核对|确认|验收|凭据|证据`)
	sourceFile      = regexp.MustCompile(`(?i)[[:alnum:]_./-]+\.(?:csv|tsv|log|txt|jsonl?|xml|ya?ml|md)\b`)
	testClaim       = regexp.MustCompile(`(?i)\b(?:tests?|checks?|suite)\s+(?:(?:all|have|has|are|now)\s+)*(?:passed|passing|succeeded|green)\b|\b\d+\s+passed\b|(?:测试|用例|检查)(?:均|都|已|全部|成功|运行|执行|结果|[:：\s])*通过`)
	buildClaim      = regexp.MustCompile(`(?i)\bbuild\s+(?:(?:has|is|now)\s+)*(?:passed|passing|succeeded|green)\b|构建(?:均|已|全部|运行|执行|结果|[:：\s])*(?:通过|成功)`)
	buildCommand    = regexp.MustCompile(`^\s*(?:go build|npm run build|cargo build|make build)(?:\s|$)`)
	testCommand     = regexp.MustCompile(`^\s*(?:go test|(?:python[23]? -m )?(?:pytest|unittest)|npm (?:run )?test|pnpm test|yarn test|cargo test|make (?:test|check))(?:\s|$)`)
)

type lineRange struct{ first, last int }

type pages struct {
	total int
	spans []lineRange
}

func (p *pages) covers(start int) bool {
	if p == nil {
		return false
	}
	slices.SortFunc(p.spans, func(a, b lineRange) int { return a.first - b.first })
	for _, span := range p.spans {
		if span.first > start {
			return false
		}
		start = max(start, span.last+1)
	}
	return start > p.total
}

func recordPage(seen map[string]*pages, result provider.ToolResult) {
	header, _, _ := strings.Cut(result.Content, "\n")
	m := pageHeader.FindStringSubmatch(header)
	if m == nil || "read_"+m[1] != result.ToolName || strings.Contains(result.Content, "\n[note: output capped at ") {
		return
	}
	first, _ := strconv.Atoi(m[3])
	last, _ := strconv.Atoi(m[4])
	total, _ := strconv.Atoi(m[5])
	key := m[1] + ":" + path.Clean(m[2])
	if seen[key] == nil || seen[key].total != total {
		seen[key] = &pages{total: total}
	}
	seen[key].spans = append(seen[key].spans, lineRange{first, last})
}

type searchKey struct{ path, pattern string }

// ReviewReasons is a deterministic decision over one turn's visible evidence.
// Only tool envelopes are parsed. No request is sent and no files are opened.
// The caller supplies the current turn only, before the first review.
func ReviewReasons(prompt, draft string, messages []provider.Message) []string {
	return ReviewTriggers("", prompt, draft, messages)
}

// ReviewTriggers is shared by the online gate and the paired evaluator.
func ReviewTriggers(gate string, prompt, draft string, messages []provider.Message) []string {
	return reviewTriggers(gate, prompt, draft, messages, nil)
}

func reviewTriggers(gate, prompt, draft string, messages []provider.Message, hint *string) []string {
	return scanReview(gate, prompt, draft, messages, hint, &conflictEvidence{}, map[string]*outcomePages{})
}

func scanReview(gate, prompt, draft string, messages []provider.Message, hint *string, conflict *conflictEvidence, pagesByID map[string]*outcomePages) []string {
	limited := limitedRequest.MatchString(prompt)
	full := !limited && completeRequest.MatchString(prompt)
	seen := map[string]*pages{}
	tails := map[searchKey]map[string]int{}
	artifacts := map[string]bool{}
	searched := map[string]bool{}
	tested, built, lost := false, false, false
	calls := map[string]provider.ToolCall{}
	for _, m := range messages {
		for _, c := range m.ToolCalls {
			calls[c.ID] = c
		}
		if m.Role != provider.RoleTool {
			continue
		}
		edited := false
		for _, r := range m.ToolResults {
			c, ok := calls[r.CallID]
			if !ok || c.Name != r.ToolName {
				continue
			}
			var args struct {
				Path, Pattern, Command string
				ArtifactID             string `json:"artifact_id"`
			}
			if json.Unmarshal(c.Arguments, &args) != nil {
				continue
			}
			if gate != "" {
				if gate == "outcome-pages" && !r.IsError {
					switch c.Name {
					case "rg_search", "read_file":
						if id := agent.SkillArtifactID(r.Content); id != "" {
							if pagesByID[id] != nil {
								conflict.ambiguous = true
							}
							pagesByID[id] = &outcomePages{tool: c.Name, file: args.Path, pattern: args.Pattern}
						} else {
							conflict.captureOutcome(prompt, c.Name, args.Path, args.Pattern, r.Content)
						}
					case "read_artifact":
						if page := pagesByID[args.ArtifactID]; page != nil {
							if body := page.add(args.ArtifactID, r.Content); body != "" {
								conflict.captureOutcome(prompt, page.tool, page.file, page.pattern, body)
							}
							if page.invalid {
								conflict.ambiguous = true
							}
						}
					case "write_file":
						conflict.ambiguous = true
					}
					continue
				}
				if (gate == "filtered" || gate == "outcomes") && !r.IsError && (c.Name == "read_file" || c.Name == "rg_search") {
					conflict.capture(prompt, c.Name, args.Path, args.Pattern, r.Content)
				} else {
					conflict.observe(c.Name, args.Path, args.Command, r)
				}
				if gate == "contract" && c.Name == "rg_search" && !r.IsError {
					conflict.search(args.Path, args.Pattern, r.Content)
				}
				continue
			}
			if c.Name == "exec" && !strings.ContainsAny(args.Command, ";&|$<>\n\r`") {
				passed := !r.IsError && strings.HasPrefix(r.Content, "exit_code: 0\n")
				switch {
				case testCommand.MatchString(args.Command):
					tested = passed
				case buildCommand.MatchString(args.Command):
					built = passed
				}
			}
			if r.IsError {
				continue
			}
			if id := agent.SkillArtifactID(r.Content); id != "" {
				artifacts["artifact:"+id] = true
				continue
			}
			if strings.HasPrefix(r.Content, "[output truncated (") {
				lost = true
				continue
			}
			switch r.ToolName {
			case "write_file":
				edited = true
				delete(seen, "file:"+path.Clean(args.Path))
				delete(searched, path.Clean(args.Path))
			case "read_file", "read_artifact":
				recordPage(seen, r)
			case "rg_search":
				key := searchKey{path.Clean(args.Path), args.Pattern}
				s := r.Content
				// One search can truncate A while returning B in full. Only
				// the files listed in the continuation hints have tail gaps.
				// A source hit records access, not a successful verification.
				for line := range strings.SplitSeq(s, "\n") {
					if hit := searchMatch.FindStringSubmatch(line); hit != nil {
						searched[path.Clean(hit[1])] = true
					}
				}
				if !strings.HasPrefix(s, "[rg_search truncated:") {
					delete(tails, key)
					if s != "no matches found" {
						searched[key.path] = true
					}
					continue
				}
				gaps := map[string]int{}
				_, s, _ = strings.Cut(s, "\n")
				for s != "" {
					var line string
					line, s, _ = strings.Cut(s, "\n")
					match := resumeHint.FindStringSubmatch(line)
					if match == nil {
						break
					}
					name, err := strconv.Unquote(match[1])
					start, e := strconv.Atoi(match[2])
					if err == nil && e == nil {
						name = path.Clean(name)
						searched[name] = true
						gaps["file:"+name] = start
					}
				}
				tails[key] = gaps
			}
		}
		// Tool calls in one response can run concurrently. A test from
		// that batch cannot demonstrate that it ran after a write.
		if edited {
			tested, built = false, false
		}
	}
	if gate != "" {
		if gate == "outcomes" || gate == "outcome-pages" {
			if commandContradiction(draft, messages) {
				return []string{"failed_command"}
			}
			conflict.assemble()
			if gate == "outcome-pages" {
				draft = outcomeAnswer(draft)
			}
			if reason := conflict.outcomeConflict(prompt, draft, hint); reason != "" {
				return []string{reason}
			}
			return nil
		}
		if gate == "filtered" {
			conflict.assemble()
		}
		return conflict.reasons(prompt, draft, gate != "rows")
	}
	var reasons []string
	if !limited {
		gap := lost
		for _, files := range tails {
			gap = gap || len(files) == 0
			for name, first := range files {
				gap = gap || !seen[name].covers(first)
			}
		}
		for key := range artifacts {
			gap = gap || !seen[key].covers(1)
		}
		if full {
			for key, p := range seen {
				if strings.HasPrefix(key, "file:") && !p.covers(1) {
					// A search can supply the prefix before the first omitted line.
					hasHint := false
					for _, files := range tails {
						if _, ok := files[key]; ok {
							hasHint = true
						}
					}
					gap = gap || (!hasHint && !searched[strings.TrimPrefix(key, "file:")])
				}
			}
		}
		if gap {
			reasons = append(reasons, "unread_range")
		}
	}
	if verifyRequest.MatchString(prompt) {
		for _, name := range sourceFile.FindAllString(prompt, -1) {
			name = path.Clean(name)
			if seen["file:"+name] == nil && !searched[name] {
				reasons = append(reasons, "missing_source")
				break
			}
		}
	}
	if (!tested && testClaim.MatchString(draft)) || (!built && buildClaim.MatchString(draft)) {
		reasons = append(reasons, "unverified_claim")
	}
	return reasons
}
