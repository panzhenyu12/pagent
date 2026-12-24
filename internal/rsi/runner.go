package rsi

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/harness"
	"github.com/panzhenyu12/pagent/internal/harness/hooks"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/rsi/review"
	"github.com/panzhenyu12/pagent/internal/skill"
	"github.com/panzhenyu12/pagent/internal/tool"
)

// RunConfig configures a concurrent headless evaluation run over a task suite.
type RunConfig struct {
	reviews         map[string]*draftReplay
	SkillRoot       string
	skills          []skill.Skill
	Calculator      bool
	Tasks           []TaskSpec
	BaseDir         string // base dir for resolving relative TaskSpec.FixtureDir
	OutDir          string // run output dir (traces/, artifacts/, trials.jsonl)
	TrialsPerTask   int    // k (default 3)
	Concurrency     int    // worker pool limit (default 4)
	Harness         *harness.Harness
	HarnessCommit   string
	ProviderFactory func(ctx context.Context) (provider.Provider, error)
	PolicyProvider  string
	PolicyModel     string
	Temperature     *float64
	ThinkingLevel   provider.ThinkingLevel
	MaxSteps        int
	Budget          float64
	MaxRepeat       int
	MaxOutputTokens int
	Weights         provider.UsageWeights
	Retry           []TrialResult // when non-nil, keep all non-infrastructure rows
}

func (cfg RunConfig) limits() string {
	return fmt.Sprintf("%d/%g/%d/%d", cfg.MaxSteps, cfg.Budget, cfg.MaxRepeat, cfg.MaxOutputTokens)
}

type trialJob struct {
	task        TaskSpec
	trialIdx    int
	fixtureDir  string
	fixtureHash string
}

// RunEval executes all (task, trialIdx) jobs concurrently in isolated workspace
// copies and returns deterministically sorted TrialResult records.
func RunEval(ctx context.Context, cfg RunConfig) ([]TrialResult, error) {
	if len(cfg.Tasks) == 0 {
		return nil, fmt.Errorf("rsi eval: tasks must not be empty")
	}
	if cfg.ProviderFactory == nil {
		return nil, fmt.Errorf("rsi eval: ProviderFactory must not be nil")
	}
	if strings.TrimSpace(cfg.OutDir) == "" {
		return nil, fmt.Errorf("rsi eval: OutDir must not be empty")
	}
	if cfg.TrialsPerTask <= 0 {
		cfg.TrialsPerTask = 3
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 4
	}
	if cfg.Harness == nil {
		h, err := harness.LoadEmbedded()
		if err != nil {
			return nil, fmt.Errorf("load embedded harness: %w", err)
		}
		cfg.Harness = h
	}
	if cfg.SkillRoot != "" {
		root, err := filepath.Abs(cfg.SkillRoot)
		if err != nil {
			return nil, err
		}
		cfg.SkillRoot = root
		skills, err := skill.Discover(root, "skills")
		if err != nil {
			return nil, err
		}
		cfg.skills = skills
	}
	// Never mutate a shared harness when applying evaluation limits.
	limited := *cfg.Harness
	limited.Config = limited.Config.Limited()
	cfg.Harness = &limited
	cfg.MaxOutputTokens = limited.Config.EvalOutputTokens(cfg.MaxOutputTokens)
	if cfg.Weights == (provider.UsageWeights{}) {
		cfg.Weights = provider.DefaultUsageWeights()
	}

	if err := os.MkdirAll(filepath.Join(cfg.OutDir, "traces"), 0o755); err != nil {
		return nil, fmt.Errorf("create traces dir: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(cfg.OutDir, "artifacts"), 0o755); err != nil {
		return nil, fmt.Errorf("create artifacts dir: %w", err)
	}

	// Pre-resolve and hash fixtures once before spawning concurrent trials.
	jobs := make([]trialJob, 0, len(cfg.Tasks)*cfg.TrialsPerTask)
	slugs := make(map[string]bool)
	for _, task := range cfg.Tasks {
		slug := sanitizeTrialSlug(task.ID)
		if slugs[strings.ToLower(slug)] {
			return nil, fmt.Errorf("colliding trial paths for task %q", task.ID)
		}
		slugs[strings.ToLower(slug)] = true
		fdir := ResolveFixtureDir(task, cfg.BaseDir)
		fhash := ""
		if fdir != "" {
			h, err := HashDir(fdir)
			if err != nil {
				return nil, fmt.Errorf("task %q fixture: %w", task.ID, err)
			}
			if task.FixtureHash != "" && !strings.EqualFold(task.FixtureHash, h) {
				return nil, fmt.Errorf("task %q fixture hash mismatch: expected %s, got %s", task.ID, task.FixtureHash, h)
			}
			fhash = h
		}
		for t := 0; t < cfg.TrialsPerTask; t++ {
			path := filepath.Join(cfg.OutDir, "traces", fmt.Sprintf("%s_t%d.jsonl", slug, t))
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				return nil, fmt.Errorf("trial path %q exists or cannot be checked, use a new output directory", path)
			}
			jobs = append(jobs, trialJob{
				task:        task,
				trialIdx:    t,
				fixtureDir:  fdir,
				fixtureHash: fhash,
			})
		}
	}

	results := make([]TrialResult, len(jobs))
	if cfg.Retry != nil {
		if len(cfg.Retry) != len(jobs) {
			return nil, fmt.Errorf("reevaluate requires the same task set and k")
		}
		byKey := map[string]TrialResult{}
		for _, r := range cfg.Retry {
			if err := validateTrial(r); err != nil {
				return nil, err
			}
			key := fmt.Sprintf("%s#%d", r.TaskID, r.TrialIdx)
			if _, found := byKey[key]; found {
				return nil, fmt.Errorf("reevaluate: duplicate trial %s", key)
			}
			byKey[key] = r
		}
		for i, j := range jobs {
			r, ok := byKey[fmt.Sprintf("%s#%d", j.task.ID, j.trialIdx)]
			if !ok || r.TaskFingerprint != j.task.fingerprint() || r.FixtureHash != j.fixtureHash || r.HarnessFingerprint != cfg.Harness.Fingerprint || r.HarnessCommit != cfg.HarnessCommit ||
				r.Critical != j.task.Critical || r.ToolFree != j.task.ToolFree || r.Diagnostic != j.task.Diagnostic ||
				!samePolicy(r, TrialResult{PolicyModel: cfg.PolicyModel, PolicyProvider: cfg.PolicyProvider, Thinking: cfg.ThinkingLevel, Temperature: cfg.Temperature, Limits: cfg.limits()}) {
				return nil, fmt.Errorf("reevaluate: mismatched or legacy trial %s#%d", j.task.ID, j.trialIdx)
			}
			results[i] = r
		}
	}
	sem := make(chan struct{}, cfg.Concurrency)
	var wg sync.WaitGroup

	for i, job := range jobs {
		if cfg.Retry != nil && results[i].Validity != ValidityInfraFailure {
			continue
		}
		wg.Add(1)
		go func(idx int, j trialJob) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				results[idx] = canceledTrialResult(cfg, j, ctx.Err())
				return
			}
			results[idx] = runSingleTrial(ctx, cfg, j)
		}(i, job)
	}
	wg.Wait()

	sort.Slice(results, func(i, j int) bool {
		if results[i].TaskID != results[j].TaskID {
			return results[i].TaskID < results[j].TaskID
		}
		return results[i].TrialIdx < results[j].TrialIdx
	})
	return results, nil
}

func runSingleTrial(parentCtx context.Context, cfg RunConfig, j trialJob) TrialResult {
	start := time.Now()
	trialName := fmt.Sprintf("%s_t%d", sanitizeTrialSlug(j.task.ID), j.trialIdx)
	tracePath := filepath.Join(cfg.OutDir, "traces", trialName+".jsonl")
	artParent := filepath.Join(cfg.OutDir, "artifacts", trialName)

	res := TrialResult{
		TaskFingerprint:    j.task.fingerprint(),
		Thinking:           cfg.ThinkingLevel,
		Limits:             cfg.limits(),
		Diagnostic:         j.task.Diagnostic,
		SchemaVersion:      TrialSchemaVersion,
		TaskID:             j.task.ID,
		TrialIdx:           j.trialIdx,
		Critical:           j.task.Critical,
		ToolFree:           j.task.ToolFree,
		HarnessCommit:      cfg.HarnessCommit,
		HarnessFingerprint: cfg.Harness.Fingerprint,
		PolicyProvider:     cfg.PolicyProvider,
		PolicyModel:        cfg.PolicyModel,
		Temperature:        copyFloatPtr(cfg.Temperature),
		FixtureHash:        j.fixtureHash,
		TracePath:          tracePath,
		Validity:           ValidityAgentError,
	}

	workDir, err := os.MkdirTemp("", "pagent-rsi-work-*")
	if err != nil {
		res.Error = fmt.Sprintf("create workdir: %v", err)
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	defer os.RemoveAll(workDir)

	if j.fixtureDir != "" {
		if err := copyFixtureDir(j.fixtureDir, workDir); err != nil {
			res.Error = fmt.Sprintf("copy fixture: %v", err)
			res.DurationMs = time.Since(start).Milliseconds()
			return res
		}
	}

	if err := os.MkdirAll(artParent, 0o700); err != nil {
		res.Error = fmt.Sprintf("create artifacts dir: %v", err)
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	artifacts, err := tool.NewArtifactStore(artParent)
	if err != nil {
		res.Error = fmt.Sprintf("init artifact store: %v", err)
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	artifacts.SetKeepOnClose(true)
	res.ArtifactsDir = artifacts.Dir()
	defer artifacts.Close()

	store, err := agent.CreateTrialStore(tracePath)
	if err != nil {
		res.Error = fmt.Sprintf("open trace store: %v", err)
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	defer store.Close()

	trialCtx, cancel := context.WithTimeout(parentCtx, time.Duration(j.task.EffectiveTimeoutSec())*time.Second)
	defer cancel()

	p, err := cfg.ProviderFactory(trialCtx)
	if err != nil {
		res.Validity = ClassifyError(err)
		res.Error = fmt.Sprintf("init provider: %v", err)
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	if res.PolicyProvider == "" {
		res.PolicyProvider = p.Name()
	}
	if res.PolicyModel == "" {
		res.PolicyModel = p.Model()
	}
	var reviewPrompt string
	var onDemand bool
	var conflictGate string
	if replay := cfg.reviews[j.task.ID]; replay != nil {
		reviewPrompt = replay.note
		onDemand = replay.onDemand
		conflictGate = replay.conflictGate
		replay.Provider = p
		p = replay
	}

	sys := cfg.Harness.SystemPrompt
	reg := tool.NewRegistry()
	mode := agent.ModeReadOnly
	if !j.task.ToolFree {
		ogCfg := outputGuardFromHarness(cfg.Harness.Config)
		defs := []tool.ToolDef{tool.NewRGSearchToolWithGuard(workDir, ogCfg), tool.NewReadFileTool(workDir)}
		if len(cfg.skills) > 0 {
			sys += skill.FormatPromptSection(cfg.skills)
			defs = append(defs, evaluationReader(cfg.SkillRoot, cfg.skills))
		}
		if j.task.ReadOnly && cfg.Calculator {
			def, e := calculationTool(hooks.NewPipeline())
			if e != nil {
				res.Error = e.Error()
				return res
			}
			defs = append(defs, def)
		}
		if !j.task.ReadOnly {
			mode = agent.ModeYOLO
			defs = append(defs, tool.NewWriteFileTool(workDir), tool.NewExecTool(workDir))
		}
		for _, def := range defs {
			if cfg.reviews != nil {
				def = stableRead(def, workDir, cfg.reviews[j.task.ID])
			}
			var regErr error
			if replay := cfg.reviews[j.task.ID]; replay != nil && replay.probe == nil && (def.Name == "read_file" || def.Name == "rg_search") {
				regErr = reg.Register(replay.guardReplay(def, artifacts, ogCfg))
			} else {
				regErr = reg.RegisterWithGuard(def, artifacts, ogCfg)
			}
			if regErr != nil {
				res.Error = fmt.Sprintf("register tool %q: %v", def.Name, regErr)
				res.DurationMs = time.Since(start).Milliseconds()
				return res
			}
		}
		if regErr := reg.Register(tool.NewReadArtifactTool(artifacts)); regErr != nil {
			res.Error = fmt.Sprintf("register read_artifact: %v", regErr)
			res.DurationMs = time.Since(start).Milliseconds()
			return res
		}
	}

	guardCfg := loopGuardFromConfig(cfg)
	compCfg := compactionFromHarness(cfg.Harness.Config)

	continuations := 0
	if v := cfg.Harness.Config.MaxContinuations; v != nil {
		continuations = *v
		if continuations == 0 {
			continuations = -1
		}
	}
	timeout := agent.DefaultToolTimeout
	if v := cfg.Harness.Config.ToolTimeoutSecs; v != nil {
		timeout = time.Duration(*v) * time.Second
	}
	sess, err := (review.Options{ReviewOnDemand: onDemand, ConflictGate: conflictGate}).NewSession(agent.SessionConfig{
		SelfReviewPrompt: reviewPrompt,

		MaxContinuations: continuations, ToolTimeout: timeout,
		ID:                 trialName,
		SystemPrompt:       sys,
		Provider:           p,
		Registry:           reg,
		OutputGuard:        outputGuardFromHarness(cfg.Harness.Config),
		DisableExtraTools:  j.task.ToolFree || j.task.ReadOnly,
		Artifacts:          artifacts,
		Store:              store,
		RootDir:            workDir,
		ApprovalMode:       mode,
		GuardConfig:        guardCfg,
		Compaction:         compCfg,
		MaxOutputTokens:    cfg.MaxOutputTokens,
		ThinkingLevel:      cfg.ThinkingLevel,
		Temperature:        copyFloatPtr(cfg.Temperature),
		HarnessFingerprint: cfg.Harness.Fingerprint,
	})
	if err != nil {
		res.Error = fmt.Sprintf("init session: %v", err)
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	res.SessionID = sess.ID()

	turnRes, turnErr := sess.RunTurn(trialCtx, j.task.Prompt)
	res.DurationMs = time.Since(start).Milliseconds()
	res.Usage = sess.TotalUsage()
	res.WeightedUnits = res.Usage.WeightedUnits(cfg.Weights)

	if turnErr != nil {
		res.Validity = ClassifyError(turnErr)
		res.Error = turnErr.Error()
		res.Steps = turnRes.Steps
		res.StoppedByGuard = turnRes.StoppedByGuard
		res.StopReason = turnRes.StopReason
		return res
	}

	res.Validity = ValidityOK
	res.Answer = turnRes.Answer
	res.Steps = turnRes.Steps
	res.StoppedByGuard = turnRes.StoppedByGuard
	res.StopReason = turnRes.StopReason
	res.Truncated = turnRes.Truncated
	res.Compacted = turnRes.Compacted
	res.Grade = Grade(parentCtx, j.task.Grader, workDir, turnRes.Answer)
	return res
}

func canceledTrialResult(cfg RunConfig, j trialJob, err error) TrialResult {
	return TrialResult{
		TaskFingerprint:    j.task.fingerprint(),
		Thinking:           cfg.ThinkingLevel,
		Limits:             cfg.limits(),
		Diagnostic:         j.task.Diagnostic,
		SchemaVersion:      TrialSchemaVersion,
		TaskID:             j.task.ID,
		TrialIdx:           j.trialIdx,
		Critical:           j.task.Critical,
		ToolFree:           j.task.ToolFree,
		HarnessCommit:      cfg.HarnessCommit,
		HarnessFingerprint: cfg.Harness.Fingerprint,
		PolicyProvider:     cfg.PolicyProvider,
		PolicyModel:        cfg.PolicyModel,
		Temperature:        copyFloatPtr(cfg.Temperature),
		FixtureHash:        j.fixtureHash,
		Validity:           ClassifyError(err),
		Error:              err.Error(),
	}
}

func copyFixtureDir(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == src {
			return nil
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("fixture contains forbidden symlink %q", path)
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			_ = out.Close()
			return err
		}
		return out.Close()
	})
}

func loopGuardFromConfig(cfg RunConfig) agent.LoopGuardConfig {
	g := agent.DefaultLoopGuardConfig()
	if cfg.Harness != nil {
		hc := cfg.Harness.Config.Guard
		if hc.MaxSteps != nil && *hc.MaxSteps > 0 {
			g.MaxSteps = *hc.MaxSteps
		}
		if hc.MaxWeightedBudget != nil && *hc.MaxWeightedBudget > 0 {
			g.MaxWeightedBudget = *hc.MaxWeightedBudget
		}
		if hc.MaxRepeatCalls != nil && *hc.MaxRepeatCalls > 0 {
			g.MaxRepeatCalls = *hc.MaxRepeatCalls
		}
	}
	// Hard eval caps override harness config when explicitly provided (RSI_DESIGN.md §3.3).
	if cfg.MaxSteps > 0 && cfg.MaxSteps < g.MaxSteps {
		g.MaxSteps = cfg.MaxSteps
	}
	if cfg.Budget > 0 && cfg.Budget < g.MaxWeightedBudget {
		g.MaxWeightedBudget = cfg.Budget
	}
	if cfg.MaxRepeat > 0 && cfg.MaxRepeat < g.MaxRepeatCalls {
		g.MaxRepeatCalls = cfg.MaxRepeat
	}
	g.Weights = cfg.Weights
	return g
}

func outputGuardFromHarness(hc harness.Config) tool.OutputGuardConfig {
	og := tool.DefaultOutputGuardConfig()
	if hc.OutputGuard.MaxLines != nil && *hc.OutputGuard.MaxLines > 0 {
		og.MaxLines = *hc.OutputGuard.MaxLines
	}
	if hc.OutputGuard.MaxBytes != nil && *hc.OutputGuard.MaxBytes > 0 {
		og.MaxBytes = *hc.OutputGuard.MaxBytes
	}
	if hc.OutputGuard.HeadLines != nil && *hc.OutputGuard.HeadLines > 0 {
		og.HeadLines = *hc.OutputGuard.HeadLines
	}
	if hc.OutputGuard.TailLines != nil && *hc.OutputGuard.TailLines > 0 {
		og.TailLines = *hc.OutputGuard.TailLines
	}
	if hc.OutputGuard.HeadBytes != nil && *hc.OutputGuard.HeadBytes > 0 {
		og.HeadBytes = *hc.OutputGuard.HeadBytes
	}
	if hc.OutputGuard.TailBytes != nil && *hc.OutputGuard.TailBytes > 0 {
		og.TailBytes = *hc.OutputGuard.TailBytes
	}
	return og
}

func compactionFromHarness(hc harness.Config) agent.CompactionConfig {
	cc := agent.DefaultCompactionConfig()
	if hc.Compaction.MaxContextTokens != nil && *hc.Compaction.MaxContextTokens >= 0 {
		cc.MaxContextTokens = *hc.Compaction.MaxContextTokens
	}
	if hc.Compaction.TriggerRatio != nil && *hc.Compaction.TriggerRatio > 0 {
		cc.TriggerRatio = *hc.Compaction.TriggerRatio
	}
	if hc.Compaction.KeepRecentMessages != nil && *hc.Compaction.KeepRecentMessages > 0 {
		cc.KeepRecentMessages = *hc.Compaction.KeepRecentMessages
	}
	return cc
}

func sanitizeTrialSlug(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "task"
	}
	return b.String()
}

func copyFloatPtr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
