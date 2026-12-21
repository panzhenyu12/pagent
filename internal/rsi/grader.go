package rsi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/panzhenyu12/pagent/internal/childenv"
)

// Validity classifies whether a trial produced a valid measurement or was
// invalidated by infrastructure failure vs candidate/agent failure.
type Validity string

const (
	ValidityOK           Validity = "ok"
	ValidityInfraFailure Validity = "infra_failure"
	ValidityAgentTimeout Validity = "agent_timeout"
	ValidityAgentError   Validity = "agent_error"
)

// CheckResult records the outcome of a single deterministic grader check.
type CheckResult struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail,omitempty"`
}

// GradeResult records the aggregated deterministic verdict for one trial.
type GradeResult struct {
	Passed bool          `json:"passed"`
	Score  float64       `json:"score"`
	Checks []CheckResult `json:"checks,omitempty"`
	Error  string        `json:"error,omitempty"`
}

// ClassifyError distinguishes upstream infrastructure failures (which are excluded
// pairwise in complete-case evaluation) from agent timeouts and agent/candidate errors
// (which score 0.0 in the denominator).
func ClassifyError(err error) Validity {
	if err == nil {
		return ValidityOK
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ValidityAgentTimeout
	}
	msg := strings.ToLower(err.Error())
	infraMarkers := []string{
		"status 429", "status code 429", "http 429", "too many requests", "rate limit", "ratelimit",
		"status 500", "status 502", "status 503", "status 504", "status code 500", "status code 502", "status code 503", "status code 504",
		"bad gateway", "service unavailable", "gateway timeout", "overloaded",
		"connection reset", "connection refused", "broken pipe", "unexpected eof", "eof",
		"tls handshake timeout", "i/o timeout", "no such host", "dial tcp", "server closed idle connection",
	}
	for _, m := range infraMarkers {
		if strings.Contains(msg, m) {
			return ValidityInfraFailure
		}
	}
	if strings.Contains(msg, "deadline exceeded") {
		return ValidityAgentTimeout
	}
	return ValidityAgentError
}

// Grade executes all deterministic checks defined in spec against workDir and finalAnswer.
func Grade(ctx context.Context, spec GraderSpec, workDir string, finalAnswer string) GradeResult {
	var checks []CheckResult
	allPassed := true
	record := func(name string, passed bool, detail string) {
		if !passed {
			allPassed = false
		}
		checks = append(checks, CheckResult{Name: name, Passed: passed, Detail: detail})
	}

	var cmdOutput string
	if strings.TrimSpace(spec.Command) != "" {
		expectExit := 0
		if spec.ExpectExit != nil {
			expectExit = *spec.ExpectExit
		}
		exitCode, out, runErr := runGraderCommand(ctx, workDir, spec.Command, time.Duration(spec.EffectiveTimeoutSec())*time.Second)
		cmdOutput = out
		if runErr != nil && exitCode < 0 {
			record("command_exit", false, fmt.Sprintf("command failed: %v\n%s", runErr, truncateGraderOutput(out, 600)))
		} else if exitCode != expectExit {
			record("command_exit", false, fmt.Sprintf("exit=%d, want %d\n%s", exitCode, expectExit, truncateGraderOutput(out, 600)))
		} else {
			record("command_exit", true, fmt.Sprintf("exit=%d", exitCode))
		}
	}

	for i, needle := range spec.StdoutContains {
		ok := strings.Contains(cmdOutput, needle)
		detail := ""
		if !ok {
			detail = fmt.Sprintf("stdout missing %q", needle)
		}
		record(fmt.Sprintf("stdout_contains[%d]", i), ok, detail)
	}

	for _, rel := range spec.FilesExist {
		target, okPath := safeJoin(workDir, rel)
		if !okPath {
			record("file_exists:"+rel, false, "path escapes workdir")
			continue
		}
		_, err := os.Stat(target)
		if err != nil {
			record("file_exists:"+rel, false, err.Error())
		} else {
			record("file_exists:"+rel, true, "")
		}
	}

	if len(spec.FileContains) > 0 {
		keys := make([]string, 0, len(spec.FileContains))
		for k := range spec.FileContains {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, rel := range keys {
			needle := spec.FileContains[rel]
			target, okPath := safeJoin(workDir, rel)
			if !okPath {
				record("file_contains:"+rel, false, "path escapes workdir")
				continue
			}
			raw, err := os.ReadFile(target)
			if err != nil {
				record("file_contains:"+rel, false, err.Error())
				continue
			}
			if !strings.Contains(string(raw), needle) {
				record("file_contains:"+rel, false, fmt.Sprintf("file missing %q", needle))
			} else {
				record("file_contains:"+rel, true, "")
			}
		}
	}

	for i, expr := range spec.AnswerRegex {
		re, err := regexp.Compile(expr)
		if err != nil {
			record(fmt.Sprintf("answer_regex[%d]", i), false, fmt.Sprintf("invalid regex %q: %v", expr, err))
			continue
		}
		if !re.MatchString(finalAnswer) {
			record(fmt.Sprintf("answer_regex[%d]", i), false, fmt.Sprintf("answer did not match /%s/", expr))
		} else {
			record(fmt.Sprintf("answer_regex[%d]", i), true, "")
		}
	}

	for i, expr := range spec.AnswerNotRegex {
		re, err := regexp.Compile(expr)
		if err != nil {
			record(fmt.Sprintf("answer_not_regex[%d]", i), false, fmt.Sprintf("invalid regex %q: %v", expr, err))
			continue
		}
		if re.MatchString(finalAnswer) {
			record(fmt.Sprintf("answer_not_regex[%d]", i), false, fmt.Sprintf("answer matched forbidden /%s/", expr))
		} else {
			record(fmt.Sprintf("answer_not_regex[%d]", i), true, "")
		}
	}

	if len(checks) == 0 {
		return GradeResult{Passed: false, Score: 0, Error: "grader configured no checks"}
	}
	score := 0.0
	if allPassed {
		score = 1.0
	}
	return GradeResult{
		Passed: allPassed,
		Score:  score,
		Checks: checks,
	}
}

func runGraderCommand(ctx context.Context, workDir, command string, timeout time.Duration) (exitCode int, output string, err error) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.Command("sh", "-c", command)
	cmd.Env = childenv.Public()
	cmd.Dir = workDir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	var buf limitedGraderBuf
	buf.limit = 256 * 1024
	cmd.Stdout = &buf
	cmd.Stderr = &buf

	if startErr := cmd.Start(); startErr != nil {
		return -1, "", startErr
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case waitErr := <-done:
		if waitErr == nil {
			return 0, buf.String(), nil
		}
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			return exitErr.ExitCode(), buf.String(), nil
		}
		return -1, buf.String(), waitErr
	case <-runCtx.Done():
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		<-done
		return -1, buf.String(), runCtx.Err()
	}
}

type limitedGraderBuf struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedGraderBuf) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		return b.buf.Write(p)
	}
	rem := b.limit - b.buf.Len()
	if rem > 0 {
		if len(p) <= rem {
			_, _ = b.buf.Write(p)
		} else {
			_, _ = b.buf.Write(p[:rem])
			b.truncated = true
		}
	} else {
		b.truncated = true
	}
	return len(p), nil
}

func (b *limitedGraderBuf) String() string {
	if b.truncated {
		return b.buf.String() + "\n...[grader output truncated]"
	}
	return b.buf.String()
}

func truncateGraderOutput(s string, maxChars int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= maxChars {
		return s
	}
	return string(r[:maxChars]) + "..."
}

func safeJoin(root, rel string) (string, bool) {
	if strings.TrimSpace(rel) == "" || filepath.IsAbs(rel) {
		return "", false
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", false
	}
	joined := filepath.Clean(filepath.Join(absRoot, rel))
	if joined == absRoot || !strings.HasPrefix(joined, absRoot+string(filepath.Separator)) {
		return "", false
	}
	return joined, true
}
