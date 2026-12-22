package rsi

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/panzhenyu12/pagent/internal/childenv"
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
	var path string
	var data []byte
	var err error
	if r.opt.Skill != "" {
		path, data, err = renderSkill(r.opt.Skill, current, p)
	} else {
		path, data, err = renderEdit(p, current, r.opt.Hook)
	}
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
		if r.opt.Skill != "" {
			err = writeSkill(dir, r.opt.Skill, data)
		} else {
			err = writeEdit(dir, path, data)
		}
		if err != nil {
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
	key := ""
	if strings.HasPrefix(stage, "measure-") {
		key = r.proto.key
	}
	cmd.Env = childenv.Filter(os.Environ(), key)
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

// Pin one evaluator revision per round. A historical incumbent keeps its
// prompt, config and hook source without forcing an obsolete evaluator.
func (r *round) prepareEngine(root, rev string) error {
	r.engine = filepath.Join(r.dir, "engine")
	if _, err := os.Lstat(r.engine); os.IsNotExist(err) {
		if _, err = gitRead(root, "worktree", "add", "--detach", "--", r.engine, rev); err != nil {
			return err
		}
	}
	id, err := cleanTree(r.engine, "HEAD")
	if err != nil || id != rev || !sameRepository(root, r.engine) {
		return fmt.Errorf("unexpected evaluator tree")
	}
	return nil
}
func (r *round) build(ctx context.Context, dir, side string) error {
	file := filepath.Join(r.dir, side+"-overlay.json")
	pipeline := hookDir + "/pipeline.go"
	if err := save(file, map[string]any{"Replace": map[string]string{filepath.Join(r.engine, pipeline): filepath.Join(dir, pipeline)}}); err != nil {
		return err
	}
	if side == "candidate" {
		if err := r.command(ctx, r.engine, "gate", 3*time.Minute, "go", "test", "-overlay="+file, "-race", "-count=1", "./internal/harness/hooks", "./internal/harness/gatetests"); err != nil {
			return err
		}
	}
	return r.command(ctx, r.engine, "build-"+side, 3*time.Minute, "go", "build", "-overlay="+file, "-o", filepath.Join(r.dir, "rsi-"+side), "./cmd/rsi")
}

func (r *round) measure(ctx context.Context, side string, stage measurement) ([]TrialResult, []digest, error) {
	name, split, dir, branch, ref := side, r.opt.Split, r.inc, "pzy/evolve/"+r.opt.Domain, r.result.Base
	if r.confirmation {
		branch = "HEAD"
	}
	if side == "candidate" {
		dir, branch, ref = r.cand, "HEAD", r.result.Changes.Head
	}
	suiteRoot, engineering := dir, r.opt.Engineering
	switch stage {
	case heldout:
		name, split, engineering = "audit-"+side, r.opt.HeldoutSplit, r.opt.HeldoutEngineering
	case transfer:
		name, split, suiteRoot, engineering = "transfer-"+side, r.opt.TransferSplit, r.engine, false
	}
	taskDir := filepath.Join(suiteRoot, "eval", split)
	if head, err := cleanTree(dir, branch); err != nil || head != ref {
		return nil, nil, fmt.Errorf("dirty or unexpected %s checkout: %v", name, err)
	}
	tasks, err := loadSuite(suiteRoot, split, stage != training, engineering)
	if err != nil {
		return nil, nil, err
	}
	h, err := harness.LoadDir(filepath.Join(dir, "harness"), true)
	if err != nil {
		return nil, nil, err
	}
	if err = r.proto.checkLimits(h); err != nil {
		return nil, nil, err
	}
	exe := filepath.Join(r.dir, "rsi-"+side)
	if !r.proto.auditOnly {
		if err = r.command(ctx, dir, "smoke-"+name, time.Minute, exe, "smoke", "-tasks", taskDir, "-assert-fixture-unchanged", "-harness", "harness"); err != nil {
			return nil, nil, err
		}
	}
	out := filepath.Join(r.dir, name)
	if _, err = os.Lstat(filepath.Join(out, "trials.jsonl")); os.IsNotExist(err) && !r.proto.auditOnly {
		if _, err = os.Lstat(out); !os.IsNotExist(err) {
			return nil, nil, fmt.Errorf("incomplete stage %s, refusing to overwrite or rebill", name)
		}
		if r.opt.K > math.MaxInt/len(tasks) {
			return nil, nil, fmt.Errorf("trial count overflow")
		}
		if err = r.check(ctx, r.opt.TaskBudget*float64(len(tasks)*r.opt.K)); err != nil {
			return nil, nil, err
		}
		mode := "eval"
		if side == "control" {
			mode = "baseline"
		}
		args := []string{exe, mode, "-tasks", taskDir, "-out", out}
		args = append(args, r.proto.arguments(r.opt)...)
		if enabled, e := approvedCalculator(dir, "HEAD"); e != nil {
			return nil, nil, e
		} else if enabled {
			args = append(args, "-calculator")
		}
		maxDuration := 0
		for _, t := range tasks {
			maxDuration = max(maxDuration, t.EffectiveTimeoutSec()+t.Grader.EffectiveTimeoutSec())
		}
		waves := (len(tasks)*r.opt.K-1)/r.opt.Concurrency + 1
		err = r.command(ctx, dir, "measure-"+name, time.Duration(maxDuration*waves)*time.Second+time.Minute, args...)
		if err != nil {
			return nil, nil, err
		}
	}
	rows, d, err := auditBatch(ctx, out, ref, h.Fingerprint, tasks, r.opt.K, stage != training, r.proto)
	if err != nil {
		return nil, nil, fmt.Errorf("%s audit: %w", name, err)
	}
	// Preserve the old digest and mentor checkpoint hashes outside this opt-in experiment.
	if r.opt.Hook != "" {
		for i := range d {
			d[i].GroupTarget = experiments[r.opt.Hook].eligible(tasks[i/r.opt.K].Prompt)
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

func approvedCalculator(dir, ref string) (bool, error) {
	src, err := gitRead(dir, "show", ref+":"+hookDir+"/pipeline.go")
	if err != nil {
		return false, err
	}
	_, tail, ok := strings.Cut(src, "\nconst usageTip = ")
	if !ok {
		return false, nil
	}
	literal, _, _ := strings.Cut(tail, "\n")
	note, err := strconv.Unquote(literal)
	if err != nil {
		return false, err
	}
	_, want, err := renderAggregate(proposal{Component: "client_tool", Rule: note})
	if err != nil || src != string(want) {
		return false, fmt.Errorf("unexpected calculator template")
	}
	return true, nil
}
