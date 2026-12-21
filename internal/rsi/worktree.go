package rsi

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/panzhenyu12/pagent/internal/harness"
)

// Git resolves macOS /var to /private/var. Check directory identity while
// refusing a symlink in the worktree slot itself.
func treeRoot(root string) bool {
	top, err := gitRead(root, "rev-parse", "--show-toplevel")
	if err != nil {
		return false
	}
	a, err := os.Lstat(root)
	if err != nil || !a.IsDir() {
		return false
	}
	b, err := os.Stat(strings.TrimSpace(top))
	return err == nil && os.SameFile(a, b)
}

func sameRepository(a, b string) bool {
	left, err := gitRead(a, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return false
	}
	right, err := gitRead(b, "rev-parse", "--path-format=absolute", "--git-common-dir")
	return err == nil && left == right
}

func cleanTree(root, branch string) (string, error) {
	if !treeRoot(root) {
		return "", fmt.Errorf("unexpected worktree %s", root)
	}
	b, err := gitRead(root, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil || strings.TrimSpace(b) != branch {
		return "", fmt.Errorf("expected branch %s", branch)
	}
	status, err := gitRead(root, "status", "--porcelain", "--ignored")
	if err != nil || status != "" {
		return "", fmt.Errorf("expected clean isolated tree at %s", root)
	}
	return resolve(root, "HEAD")
}

func (r *round) candidate(p proposal, current string) (Changes, error) {
	var none Changes
	dir := r.cand
	path, data, err := renderEdit(p, current, r.opt.Hook)
	if err != nil {
		return none, err
	}
	if _, err = os.Lstat(dir); os.IsNotExist(err) {
		if err = CreateCandidate(r.inc, dir, r.result.Base); err != nil {
			return none, err
		}
	}
	if !sameRepository(dir, r.inc) {
		return none, fmt.Errorf("unrelated candidate worktree")
	}
	head, err := cleanTree(dir, "HEAD")
	if err != nil {
		return none, err
	}
	if head == r.result.Base {
		if err = writeEdit(dir, path, data); err != nil {
			return none, err
		}
		if _, err = gitRead(dir, "add", "--", path); err != nil {
			return none, err
		}
		if _, err = gitRead(dir, "-c", "commit.gpgsign=false", "commit", "-qm", "rsi: "+r.opt.Domain+" "+r.id+" "+p.Component, "--", path); err != nil {
			return none, err
		}
		if head, err = cleanTree(dir, "HEAD"); err != nil {
			return none, err
		}
	}
	// Even on resume, bind the exact one-file diff to the reviewed text.
	changed, err := gitRead(dir, "diff", "--no-renames", "--name-only", r.result.Base, head, "--")
	if err != nil || changed != path+"\n" {
		return none, fmt.Errorf("unexpected file changes")
	}
	blob, err := gitRead(dir, "show", head+":"+path)
	if err != nil || !bytes.Equal([]byte(blob), data) {
		return none, fmt.Errorf("unexpected edit content")
	}
	changes, err := InspectCandidate(dir, r.result.Base, head)
	if err != nil {
		return none, err
	}
	if !slices.Equal(changes.Components, []string{p.Component}) {
		return none, fmt.Errorf("component mismatch")
	}
	if problems, err := Lint(dir, r.result.Base); err != nil || len(problems) != 0 {
		return none, fmt.Errorf("lint failed: %v %v", err, problems)
	}
	return changes, nil
}

func (r *round) command(ctx context.Context, dir, stage string, timeout time.Duration, args ...string) error {
	if err := r.check(ctx, 0); err != nil {
		return err
	}
	r.progress(stage)
	c, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(c, args[0], args[1:]...)
	cmd.Dir = dir
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		// Evaluation needs only the policy credentials. Never forward the
		// configured mentor keys to builds or gate tests.
		if strings.HasSuffix(key, "_API_KEY") && (!strings.HasPrefix(stage, "measure-") || (key != "OPENAI_CHAT_API_KEY" && key != "OPENAI_RESPONSES_API_KEY")) {
			continue
		}
		cmd.Env = append(cmd.Env, entry)
	}
	cmd.Env = append(cmd.Env, "GOWORK=off", "GOPROXY=off", "GOFLAGS=-mod=readonly")
	log, err := os.OpenFile(filepath.Join(r.dir, stage+".log"), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd.Stdout = log
	cmd.Stderr = log
	if err = cmd.Run(); err != nil {
		return fmt.Errorf("%s failed (%w), inspect %s", stage, err, log.Name())
	}
	return nil
}

func (r *round) build(ctx context.Context, dir, side string) error {
	if side == "candidate" {
		if err := r.command(ctx, dir, "gate", 3*time.Minute, "go", "test", "-race", "-count=1", "./internal/harness/hooks", "./internal/harness/gatetests"); err != nil {
			return err
		}
	}
	return r.command(ctx, dir, "build-"+side, 3*time.Minute, "go", "build", "-o", filepath.Join(r.dir, "rsi-"+side), "./cmd/rsi")
}

// Only trusted, read-only, regex-graded suites may be used by this loop.
func loadSuite(dir, split string, diagnostic bool) ([]TaskSpec, error) {
	tasks, err := LoadTasks(filepath.Join(dir, "eval", split))
	if err != nil {
		return nil, err
	}
	for _, t := range tasks {
		if (!t.ReadOnly && !t.ToolFree) || t.Diagnostic != diagnostic || t.Grader.Command != "" || len(t.Grader.FilesExist)+len(t.Grader.FileContains) > 0 || len(t.Grader.AnswerRegex) == 0 {
			return nil, fmt.Errorf("unsupported evaluation suite")
		}
	}
	_, err = VerifyFixtures(tasks, "", true)
	return tasks, err
}

func (r *round) measure(ctx context.Context, side string, held bool) ([]TrialResult, []digest, error) {
	name, split, dir, branch, ref := side, r.opt.Split, r.inc, "pzy/evolve/"+r.opt.Domain, r.result.Base
	if side == "candidate" {
		dir, branch, ref = r.cand, "HEAD", r.result.Changes.Head
	}
	if held {
		name = "audit-" + side
		split = "heldout"
	}
	if head, err := cleanTree(dir, branch); err != nil || head != ref {
		return nil, nil, fmt.Errorf("dirty or unexpected %s checkout: %v", name, err)
	}
	tasks, err := loadSuite(dir, split, held)
	if err != nil {
		return nil, nil, err
	}
	h, err := harness.LoadDir(filepath.Join(dir, "harness"), true)
	if err != nil {
		return nil, nil, err
	}
	exe := filepath.Join(r.dir, "rsi-"+side)
	if err = r.command(ctx, dir, "smoke-"+name, time.Minute, exe, "smoke", "-tasks", "eval/"+split, "-assert-fixture-unchanged"); err != nil {
		return nil, nil, err
	}
	out := filepath.Join(r.dir, name)
	if _, err = os.Lstat(filepath.Join(out, "trials.jsonl")); os.IsNotExist(err) {
		if _, err = os.Lstat(out); !os.IsNotExist(err) {
			return nil, nil, fmt.Errorf("incomplete stage %s, refusing to overwrite or rebill", name)
		}
		if err = r.check(ctx, float64(90000*len(tasks)*r.opt.K)); err != nil {
			return nil, nil, err
		}
		mode := "eval"
		if side == "control" {
			mode = "baseline"
		}
		err = r.command(ctx, dir, "measure-"+name, 30*time.Minute, exe, mode, "-tasks", "eval/"+split, "-policy", "responses:deepseek-flash", "-thinking", "high", "-k", strconv.Itoa(r.opt.K), "-concurrency", "3", "-max-steps", "10", "-max-tokens", "8192", "-budget", "90000", "-out", out)
		if err != nil {
			return nil, nil, err
		}
	}
	rows, d, err := auditBatch(ctx, out, ref, h.Fingerprint, tasks, r.opt.K, held)
	if err != nil {
		return nil, nil, fmt.Errorf("%s audit: %w", name, err)
	}
	// Preserve the old digest and mentor checkpoint hashes outside this opt-in experiment.
	if r.opt.Hook == groupHook {
		for i := range d {
			d[i].GroupTarget = isGroupTarget(tasks[i/r.opt.K].Prompt)
		}
	}
	for _, v := range rows {
		r.charge(name, v.Usage)
	}
	if err = r.check(ctx, 0); err != nil {
		return nil, nil, err
	}
	return rows, d, nil
}
