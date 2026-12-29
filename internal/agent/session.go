package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/panzhenyu12/pagent/internal/harness/hooks"
	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

// ToolEventItem 描述单次工具调用的观测摘要，供 CLI 渲染工具卡片与状态。
type ToolEventItem struct {
	CallID  string
	Name    string
	Args    string
	IsError bool
	Blocked bool
	Denied  bool
	Output  string
}

// TurnEvent 用于向 CLI / 调用方实时汇报 RunTurn 内部的步骤进展，保持内核与终端输出解耦。
type TurnEvent struct {
	Checkpoint *LearningSnapshot `json:"-"` // in-memory only, before folding an unfinished task
	Kind       string            // "step_start", "step_done", "tool_calls", "tool_approved", "tool_blocked", "tool_denied", "tool_progress", "tool_done", "guard_stop", "compacted", "final"
	Step       int
	Provider   string
	Model      string
	Message    string
	Usage      *provider.NormalizedUsage
	Duration   time.Duration
	Tools      []ToolEventItem
}

// SessionConfig 配置外层多轮会话所需的全部依赖与策略。
type SessionConfig struct {
	EvidenceReviewMinTools   int // zero disables automatic draft review
	ProgressReviewAfterTools int // zero disables in-loop reminders

	RecallSkills      RecallSkills
	SkillNames        func() []string // current catalog, names only
	SelfReviewPrompt  string
	CheckDraft        DraftCheck
	ReviewAdvice      DraftAdvice
	Pipeline          hooks.Pipeline
	OutputGuard       tool.OutputGuardConfig
	DisableExtraTools bool
	ID                string
	SystemPrompt      string
	Provider          provider.Provider
	Registry          *tool.Registry
	Artifacts         *tool.ArtifactStore
	Store             *SessionStore // 可选：非空时自动开启 JSONL 持久化与断点续跑
	RootDir           string        // 可选：用于审批预览（如判断 write_file 是新建还是覆盖已有文件）
	Approver          Approver      // 可选：非空时启用 HITL 工具审批门禁
	AutoReviewer      AutoReviewer  // 可选：ModeAuto 下的 AI 安全审查官；为 nil 时自动复用当前 Provider（无工具调用）
	ApprovalMode      ApprovalMode  // 可选：默认 ModeAsk（ask | auto | yolo | readonly）
	GuardConfig       LoopGuardConfig
	ToolTimeout       time.Duration
	Compaction        CompactionConfig
	// MaxOutputTokens 是单次模型调用的输出上限（<=0 时使用各 Provider 默认值，如 Anthropic 8192）。
	MaxOutputTokens int
	// ThinkingLevel 控制扩展思考档位（off/auto/low/medium/high）；零值等同于 auto。
	ThinkingLevel provider.ThinkingLevel
	// Temperature 可选采样温度；nil 使用 Provider 默认值，非 nil（含 0.0）显式指定。
	Temperature *float64
	// MaxContinuations 是输出被 max_tokens 截断后每次提问最多自动续写的次数（0 取默认值 2，<0 关闭续写）。
	MaxContinuations int
	// WebSearch 启用厂商原生联网搜索（仅 OpenAI Responses / Anthropic 生效，其余协议忽略）；可运行中通过 SetWebSearch 切换。
	WebSearch bool
	// HarnessFingerprint 标识产生本会话事件的 Harness 版本（system_prompt + config 的稳定短指纹）。
	// 由 CLI 从 internal/harness 解析结果注入；为空时事件中省略该字段。
	HarnessFingerprint string
	OnEvent            func(TurnEvent)
	OnDraft            func(string)               // optional transient preview only, never a committed answer
	OnDelta            func(provider.StreamDelta) // 可选：实时接收模型思考与正文流式增量
}

// Session 代表外层人机多轮会话，持久持有规范历史、ArtifactStore、JSONL 账本以及当前活跃 Provider。
//
// 并发模型（单写者 + 多读者）：同一时刻只允许一个 goroutine 执行 RunTurn / Compact / Reset / SwitchProvider，
// 该写者 goroutine 内部可直接读取字段；但 history、totalUsage、provider 的每次写入都必须持有 mu 写锁，
// 以便 TUI 渲染线程等外部读者通过 History() / TotalUsage() / Provider() 在回合进行中安全并发读取。
type Session struct {
	evidenceReviewMinTools   int
	progressReviewAfterTools int

	recall           RecallSkills
	skillNames       func() []string
	checkDraft       DraftCheck
	reviewAdvice     DraftAdvice
	selfReview       bool
	pipeline         hooks.Pipeline
	outputGuard      tool.OutputGuardConfig
	turnInput        string
	origins          []Origin
	mu               sync.RWMutex
	id               string
	nextSkillPrompt  string
	skillUpdates     []string
	systemPrompt     string
	provider         provider.Provider
	registry         *tool.Registry
	artifacts        *tool.ArtifactStore
	store            *SessionStore
	approvalGate     *ApprovalGate
	guardCfg         LoopGuardConfig
	toolTimeout      time.Duration
	compactionCfg    CompactionConfig
	onEvent          func(TurnEvent)
	onDraft          func(string)
	onDelta          func(provider.StreamDelta)
	history          []provider.Message
	totalUsage       provider.NormalizedUsage
	turnSteps        []provider.NormalizedUsage // completed main-loop calls in the most recent turn
	lastInputTokens  int
	lastUnfinished   bool
	maxOutputTokens  int
	thinkingLevel    provider.ThinkingLevel
	temperature      *float64
	maxContinuations int
	harnessFP        string
	turnSeq          atomic.Uint64
	webSearch        atomic.Bool
}

// NewSession 创建或从 JSONL 恢复一个会话。
// 若传入的 Store 中已有历史事件，会自动重放恢复 history 和 totalUsage（断点续跑）。
func NewSession(cfg SessionConfig) (*Session, error) {
	if cfg.Provider == nil {
		return nil, fmt.Errorf("session provider must not be nil")
	}
	if cfg.Registry == nil {
		cfg.Registry = tool.NewRegistry()
	}
	if cfg.ToolTimeout <= 0 {
		cfg.ToolTimeout = DefaultToolTimeout
	}

	s := &Session{
		evidenceReviewMinTools:   cfg.EvidenceReviewMinTools,
		progressReviewAfterTools: cfg.ProgressReviewAfterTools,

		recall:        cfg.RecallSkills,
		skillNames:    cfg.SkillNames,
		id:            cfg.ID,
		systemPrompt:  cfg.SystemPrompt,
		provider:      cfg.Provider,
		registry:      cfg.Registry,
		artifacts:     cfg.Artifacts,
		store:         cfg.Store,
		guardCfg:      cfg.GuardConfig.withDefaults(),
		toolTimeout:   cfg.ToolTimeout,
		compactionCfg: cfg.Compaction.withDefaults(),
		onEvent:       cfg.OnEvent,
		onDelta:       cfg.OnDelta,
		onDraft:       cfg.OnDraft,
	}
	s.outputGuard = cfg.OutputGuard
	s.maxOutputTokens = cfg.MaxOutputTokens
	s.thinkingLevel = cfg.ThinkingLevel
	// 拷贝指针值而非直接持有调用方的指针，避免调用方后续修改与回合内读取产生数据竞争
	if cfg.Temperature != nil {
		temperature := *cfg.Temperature
		s.temperature = &temperature
	}
	s.harnessFP = cfg.HarnessFingerprint
	s.webSearch.Store(cfg.WebSearch)
	switch {
	case cfg.MaxContinuations == 0:
		s.maxContinuations = DefaultMaxContinuations
	case cfg.MaxContinuations > 0:
		s.maxContinuations = cfg.MaxContinuations
	}
	reviewer := cfg.AutoReviewer
	if reviewer == nil {
		reviewer = NewProviderAutoReviewer(s.Provider)
	}
	s.approvalGate = NewApprovalGate(
		cfg.Approver,
		reviewer,
		func(u provider.NormalizedUsage) { _ = s.recordUsage(u) },
		cfg.RootDir,
		cfg.ApprovalMode,
	)

	// 若配置了 JSONL Store，尝试先加载既有事件实现断点续跑
	if s.store != nil {
		events, lastSeq, last, err := s.store.loadForResume()
		if err != nil {
			return nil, fmt.Errorf("load session history: %w", err)
		}
		// turn 序号接着文件中已有的最大值递增（Reset 也不清零），保证整份 JSONL 内序号全局单调。
		s.turnSeq.Store(lastSeq)
		if len(events) > 0 {
			restoredID, history, usage, origins := replayWithOrigins(events)
			if s.id == "" && restoredID != "" {
				s.id = restoredID
			}
			s.mu.Lock()
			s.history = history
			s.origins = origins
			s.totalUsage = usage
			s.turnSteps, s.lastUnfinished = last.steps, last.unfinished
			s.restoreWindowLocked(events)
			s.mu.Unlock()
		}
	}

	if s.id == "" {
		s.id = generateSessionID()
	}

	// 新会话写入首条 meta 事件
	if s.store != nil && len(s.history) == 0 {
		if err := s.store.Append(SessionEvent{
			Type:               EventMeta,
			SessionID:          s.id,
			HarnessFingerprint: s.harnessFP,
		}); err != nil {
			return nil, fmt.Errorf("write session meta: %w", err)
		}
	}

	if err := s.setupHooks(cfg); err != nil {
		return nil, err
	}
	return s, nil
}

// ID 返回会话唯一标识。
func (s *Session) ID() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.id
}

// Provider 返回当前绑定的模型适配器。
func (s *Session) Provider() provider.Provider {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.provider
}

// SwitchProvider 在会话中途热切换模型/协议（如从 claude 切换到 openai_responses 或 gemini）。
// Canonical History 保持不动，新适配器将自动完成协议转换并在需要时回退无状态全量重放。
func (s *Session) SwitchProvider(p provider.Provider) error {
	if p == nil {
		return fmt.Errorf("provider must not be nil")
	}
	s.mu.Lock()
	s.provider = p
	s.mu.Unlock()
	return nil
}

// History 返回当前规范对话历史的浅拷贝副本，防止外部意外修改污染会话状态。
func (s *Session) History() []provider.Message {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp := make([]provider.Message, len(s.history))
	copy(cp, s.history)
	return cp
}

// HistoryLen lets status displays count messages without copying every message.
func (s *Session) HistoryLen() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.history)
}

// TotalUsage 返回本会话累计消耗的归一化 Token 账单。
func (s *Session) TotalUsage() provider.NormalizedUsage {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.totalUsage
}

// UsageSnapshot returns a consistent ledger and the current (or last) turn's
// completed model steps. Auxiliary calls count only toward the session total.
func (s *Session) UsageSnapshot() (provider.NormalizedUsage, []provider.NormalizedUsage) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.totalUsage, append([]provider.NormalizedUsage(nil), s.turnSteps...)
}

// SystemPrompt 返回当前生效的 SystemPrompt 快照。
func (s *Session) SystemPrompt() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.systemPrompt
}

// SetSystemPrompt 线程安全地更新后续回合使用的 SystemPrompt（用于 /learn 热刷新技能索引）。
func (s *Session) SetSystemPrompt(prompt string) {
	s.mu.Lock()
	s.nextSkillPrompt = ""
	s.skillUpdates = nil
	s.systemPrompt = prompt
	s.mu.Unlock()
}

// RecordUsage 线程安全地将辅助操作（如 /learn）的 Token 消耗累加到本会话总账单中。
func (s *Session) RecordUsage(u provider.NormalizedUsage) {
	if u.TotalInput() == 0 && u.Output == 0 && u.Reasoning == 0 {
		return
	}
	_ = s.recordUsage(u)
}

// Compact 手动或由阈值触发执行上下文压缩，并将 compaction 事件追加到 JSONL 日志。
func (s *Session) Compact(ctx context.Context) (CompactionResult, error) {
	return s.compact(ctx, -1, false)
}

func (s *Session) compact(ctx context.Context, active int, checkpoint bool) (CompactionResult, error) {
	history := s.History()
	keep := s.compactionCfg.KeepRecentMessages
	var advice hooks.CompactAdvice
	if s.pipeline != nil {
		view := hooks.CompactView{Messages: len(history), KeepRecentMessages: keep}
		advice, _ = invoke(ctx, s, "BeforeCompact", func(c context.Context) hooks.CompactAdvice { return s.pipeline.BeforeCompact(c, view) })
		if len(advice.SummaryDirectives) > 4096 {
			advice.SummaryDirectives = ""
		}
	}
	split, pin := foldBoundary(history, s.origins, keep, advice.ProtectRecentTurns, active)
	if ctx.Err() != nil {
		return CompactionResult{}, ctx.Err()
	}
	if split <= 0 {
		return CompactionResult{}, nil
	}
	if checkpoint && active >= 0 && pin != 0 && s.onEvent != nil {
		snap := s.LearningSnapshot()
		s.emit(TurnEvent{Kind: "before_compact", Checkpoint: &snap})
	}
	res, err := compactAt(ctx, s.provider, history, s.origins, split, advice.SummaryDirectives, provider.TurnRequest{ThinkingLevel: s.ThinkingLevel(), Temperature: s.temperature, MaxTokens: s.maxOutputTokens})
	if res.Usage.TotalTokens() > 0 {
		if e := s.recordUsage(res.Usage); e != nil {
			return CompactionResult{Usage: res.Usage}, e
		}
	}
	if err != nil {
		return res, err
	}
	if ctx.Err() != nil {
		return CompactionResult{}, ctx.Err()
	}
	if s.store != nil {
		if err := s.store.Append(SessionEvent{Type: EventCompaction, DroppedCount: split, PinnedUser: pin, Summary: res.Summary, Origin: OriginCompaction, OriginSubtype: SubtypeCompaction, HarnessFingerprint: s.harnessFP}); err != nil {
			return CompactionResult{}, fmt.Errorf("persist compaction event: %w", err)
		}
	}
	s.mu.Lock()
	s.refreshPrefixLocked()
	s.history, s.origins = foldHistory(history, s.origins, split, pin, res.Summary)
	res.NewHistory = append([]provider.Message(nil), s.history...)
	s.lastInputTokens = 0
	s.mu.Unlock()
	if s.store != nil {
		// snapshot 追加在 compaction 之后，完整序列化压缩后的 history。
		// 下次启动时 loadForResume 只回放 snapshot 起的事件，跳过之前所有旧事件，
		// 使回放成本从 O(全部历史) 降为 O(当前 history + snapshot 后的新事件)。
		snapHistory := s.History()
		// buildCompactedHistory 固定把摘要对放在前两位，逐条打上 compaction 来源标签。
		snapOrigins := append([]Origin(nil), s.origins...)
		for i, o := range snapOrigins {
			if o == OriginUser {
				snapOrigins[i] = ""
			}
		}
		if err := s.store.Append(SessionEvent{
			Type:               EventSnapshot,
			Snapshot:           snapHistory,
			SnapshotOrigins:    snapOrigins,
			HarnessFingerprint: s.harnessFP,
		}); err != nil {
			s.emit(TurnEvent{Kind: "compact_warning", Message: "Summary saved. Snapshot unavailable. Resume will replay the log."})
		}
	}
	s.emit(TurnEvent{
		Kind:    "compacted",
		Message: fmt.Sprintf("compacted %d earlier messages into summary (%d chars)", res.DroppedCount, len(res.Summary)),
		Usage:   &res.Usage,
	})
	return res, nil
}

// ApprovalMode 返回当前会话的审批模式。
func (s *Session) ApprovalMode() ApprovalMode {
	if s.approvalGate == nil {
		return ModeAsk
	}
	return s.approvalGate.Mode()
}

// WebSearchEnabled 返回是否开启了原生联网搜索开关（是否实际生效取决于当前 Provider 是否支持）。
func (s *Session) WebSearchEnabled() bool {
	return s.webSearch.Load()
}

// SetWebSearch 运行中切换原生联网搜索开关。
func (s *Session) SetWebSearch(on bool) {
	s.webSearch.Store(on)
}

// ThinkingLevel 返回当前扩展思考档位。
func (s *Session) ThinkingLevel() provider.ThinkingLevel {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.thinkingLevel
}

// SetThinkingLevel 运行中切换扩展思考档位。
func (s *Session) SetThinkingLevel(level provider.ThinkingLevel) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.thinkingLevel = level
}

// SetApprovalMode 运行中动态切换当前会话的审批模式（ask | auto | yolo | readonly）。
func (s *Session) SetApprovalMode(mode ApprovalMode) {
	if s.approvalGate != nil {
		s.approvalGate.SetMode(mode)
	}
}

// SessionApprovals 返回本会话通过 AllowSession 记住的放行规则键列表。
func (s *Session) SessionApprovals() []string {
	if s.approvalGate == nil {
		return nil
	}
	return s.approvalGate.SessionAllows()
}

// ResetApprovals 清空本会话记住的 AllowSession 放行规则。
func (s *Session) ResetApprovals() {
	if s.approvalGate != nil {
		s.approvalGate.ResetSessionAllows()
	}
}

// Reset 清空当前活跃对话历史与会话级审批白名单，并向 JSONL 追加 EventReset（重启不会诈尸）。
func (s *Session) Reset() {
	s.mu.Lock()
	s.refreshPrefixLocked()
	s.history = nil
	s.lastUnfinished = false
	s.origins = nil
	s.turnSteps = nil
	s.lastInputTokens = 0
	s.mu.Unlock()
	s.ResetApprovals()
	if s.store != nil {
		_ = s.store.Append(SessionEvent{Type: EventReset, HarnessFingerprint: s.harnessFP})
	}
}

// Close 释放会话持有的 ArtifactStore 与 SessionStore 资源。
func (s *Session) Close() error {
	var firstErr error
	if s.store != nil {
		if err := s.store.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if s.artifacts != nil {
		if err := s.artifacts.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// messageTag 描述一条消息的旁路标注：只写入 JSONL 信封，绝不进入 provider.Message。
type messageTag struct {
	origin        Origin
	originSubtype OriginSubtype
	toolResults   []TraceToolResult
}

// appendMessage 追加一条未标注的消息（模型输出、普通工具结果）。
func (s *Session) appendMessage(msg provider.Message) error {
	return s.appendTaggedMessage(msg, messageTag{})
}

// appendTaggedMessage 追加一条带来源标注的消息。
// 标注只落在 SessionEvent 信封上，history 与发往模型的请求字节保持不变。
func (s *Session) appendTaggedMessage(msg provider.Message, tag messageTag) error {
	s.mu.Lock()
	s.history = append(s.history, msg)
	s.origins = append(s.origins, tag.origin)
	s.lastInputTokens += unseenTools(msg)
	s.mu.Unlock()
	if s.store != nil {
		msgCopy := msg
		if err := s.store.Append(SessionEvent{
			Type:               EventMessage,
			Message:            &msgCopy,
			Origin:             tag.origin,
			OriginSubtype:      tag.originSubtype,
			ToolResults:        tag.toolResults,
			HarnessFingerprint: s.harnessFP,
		}); err != nil {
			return fmt.Errorf("persist message: %w", err)
		}
	}
	return nil
}

// appendStepTrace 落盘单步模型调用的请求参数与用量（与 EventUsage 互斥，同一次调用只写其一）。
// 写入失败按持久化失败处理并向上传播（与原先 persist usage 的 fail-fast 行为一致）。
func (s *Session) appendStepTrace(st StepTrace) error {
	if s.store == nil {
		return nil
	}
	if err := s.store.Append(SessionEvent{
		Type:               EventStep,
		Provider:           st.Provider,
		Model:              st.Model,
		Step:               &st,
		HarnessFingerprint: s.harnessFP,
	}); err != nil {
		return fmt.Errorf("persist step trace: %w", err)
	}
	return nil
}

// appendTurnTrace 落盘一次 RunTurn 的终态摘要（best-effort：答案已产出，不因摘要写盘失败而让整轮失败）。
func (s *Session) appendTurnTrace(tt TurnTrace) {
	s.mu.Lock()
	s.lastUnfinished = tt.unfinished()
	s.mu.Unlock()
	if s.store == nil {
		return
	}
	_ = s.store.Append(SessionEvent{
		Type:               EventTurn,
		Turn:               &tt,
		HarnessFingerprint: s.harnessFP,
	})
}

func (s *Session) recordUsage(u provider.NormalizedUsage) error {
	s.mu.RLock()
	p, store := s.provider, s.store
	s.mu.RUnlock()
	return s.recordUsageFor(p, store, u)
}

// Background work may complete after a provider or session switch.
func (s *Session) recordUsageFor(p provider.Provider, store *SessionStore, u provider.NormalizedUsage) error {
	s.mu.Lock()
	if store == s.store {
		s.totalUsage = s.totalUsage.Add(u)
	}
	s.mu.Unlock()
	if store != nil && u.TotalTokens() > 0 {
		uCopy := u
		if err := store.Append(SessionEvent{
			Type:               EventUsage,
			Provider:           p.Name(),
			Model:              p.Model(),
			Usage:              &uCopy,
			HarnessFingerprint: s.harnessFP,
		}); err != nil {
			return fmt.Errorf("persist usage: %w", err)
		}
	}
	return nil
}

func (s *Session) emit(ev TurnEvent) {
	if s.onEvent != nil {
		s.onEvent(ev)
	}
}

func generateSessionID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("sess_%s_%s", time.Now().UTC().Format("20060102_150405"), hex.EncodeToString(b[:]))
}
