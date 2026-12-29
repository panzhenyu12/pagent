package agent

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/skill"
)

// EventType 定义 JSONL 会话日志中的事件类型（Append-Only 事件流）。
type EventType string

const (
	EventMeta       EventType = "meta"
	EventMessage    EventType = "message"
	EventUsage      EventType = "usage"
	EventCompaction EventType = "compaction"
	EventReset      EventType = "reset"
	// EventSnapshot 在 Compact() 成功后追加，完整序列化当前压缩后的 history。
	// 加载时定位到文件中最后一条 EventSnapshot，从它开始回放，跳过之前所有旧事件，
	// 使回放阶段的成本从 O(全部历史) 降为 O(当前 history + snapshot 后的新事件)。
	EventSnapshot EventType = "snapshot"
	// EventTurn 记录一次 RunTurn 的终态摘要（答案、停止原因、步数、是否熔断等），供 Trace 重建使用。
	EventTurn EventType = "turn"
	// EventStep 记录单步模型调用的请求参数与用量（Trace 重建用）；其 Usage 与 EventUsage 等价，
	// 回放时二者都会累加，同一次调用只写其中一种，避免重复记账。
	EventStep EventType = "step"
	EventHook EventType = "hook"
)

// CurrentSchemaVersion 是当前事件信封的 Schema 版本。
// 一旦开始积累历史数据就不能随意变更；新增字段必须保持向后兼容（旧文件缺省值即旧行为）。
const CurrentSchemaVersion = 1

// Origin 标记一条消息的来源，用于区分真实用户输入与内核脚手架注入。
// 关键设计：它是 Trace/SessionEvent 信封的旁路字段，绝不写入 provider.Message，
// 因此四家官方 SDK 适配层与字节级请求重放在打标后保持零变化。
type Origin string

const (
	// OriginUser 是真实用户（或任务指令）输入。
	OriginUser Origin = "user"
	// OriginSynthetic 是内核注入的脚手架消息：目前只有 continuationPrompt。
	OriginSynthetic Origin = "synthetic"
	// OriginCompaction 是 Compact() 生成的 [Conversation Summary] 摘要对。
	OriginCompaction Origin = "compaction"
	// OriginHook 标注 L2 钩子注入的消息。
	OriginHook Origin = "hook"
)

// OriginSubtype 细分脚手架消息的具体触发原因。
type OriginSubtype string

const (
	SubtypeNone           OriginSubtype = ""
	SubtypeContinuation   OriginSubtype = "continuation" // max_tokens 截断后的自动续写指令
	SubtypeGuardStop      OriginSubtype = "guard_stop"   // 旧版本写入的熔断收尾通知；已不再产生，回放时丢弃
	SubtypeCompaction     OriginSubtype = "compaction"   // 压缩摘要
	SubtypeDevCheck       OriginSubtype = "dev_check"
	SubtypeOutcomeCheck   OriginSubtype = "outcome_check"
	SubtypeSkillRecall    OriginSubtype = "skill_recall"
	SubtypeSkillUpdate    OriginSubtype = "skill_update"
	SubtypeProgressReview OriginSubtype = "progress_review"
	SubtypeBeforeModel    OriginSubtype = "before_model"
	SubtypeBeforeComplete OriginSubtype = "before_complete" // 预留给 L2 BeforeComplete 钩子
)

// ToolResultOrigin 标记一条 ToolResult 的处置来源（审批/护栏事件流）。
type ToolResultOrigin string

const (
	ToolResultExecuted       ToolResultOrigin = "executed"
	ToolResultBlocked        ToolResultOrigin = "guard_blocked"   // LoopGuard 指纹拦截
	ToolResultDeniedUser     ToolResultOrigin = "user_denied"     // 人工拒绝
	ToolResultDeniedAI       ToolResultOrigin = "ai_denied"       // ModeAuto 下 AI 审查官拒绝
	ToolResultDeniedReadOnly ToolResultOrigin = "readonly_denied" // readonly 模式直接拒绝
	ToolResultCanceled       ToolResultOrigin = "canceled"        // 审批/执行期间被取消
)

// TraceToolResult 是 EventMessage 中 ToolResult 的旁路标注（按 CallID 配对，不改动 wire 结构）。
type TraceToolResult struct {
	CallID  string           `json:"call_id"`
	Outcome ToolResultOrigin `json:"outcome"`
	Reason  string           `json:"reason,omitempty"` // 拒绝理由等人工纠偏信息（Step-DPO 黄金对来源）
}

// SessionEvent 是写入 JSONL 的单行事件信封。
// 原始消息永远只追加不删除，压缩仅追加一条 EventCompaction，兼具可审计性与断点续跑能力。
type SessionEvent struct {
	Hook        string    `json:"hook,omitempty"`
	HookFailure string    `json:"hook_failure,omitempty"`
	Type        EventType `json:"type"`
	Timestamp   time.Time `json:"ts"`
	// SchemaVersion 标识信封结构版本；旧文件缺省为 0，读取方按 v1 语义处理。
	SchemaVersion int                       `json:"schema_version,omitempty"`
	SessionID     string                    `json:"session_id,omitempty"`
	Message       *provider.Message         `json:"message,omitempty"`
	Provider      string                    `json:"provider,omitempty"`
	Model         string                    `json:"model,omitempty"`
	Usage         *provider.NormalizedUsage `json:"usage,omitempty"`
	PinnedUser    int                       `json:"pinned_user,omitempty"` // 1-based position in pre-fold history for an active task
	DroppedCount  int                       `json:"dropped_count,omitempty"`
	Summary       string                    `json:"summary,omitempty"`
	// Snapshot 仅在 EventSnapshot 事件中非空，存储完整压缩后的 Canonical History。
	Snapshot []provider.Message `json:"snapshot,omitempty"`
	// SnapshotOrigins 与 Snapshot 等长，逐条标注来源（摘要对为 compaction，另保留 hook 和 synthetic）。
	// 用于恢复完整轮次边界和 Trace 重建 /
	// SFT 导出时按来源剥离摘要对。缺省或长度不符一律视为未标注，保证旧文件仍可回放。
	SnapshotOrigins []Origin `json:"snapshot_origins,omitempty"`

	// ── 以下为 Trace 旁路字段（不回放进 history，不参与请求序列化）──

	// Origin / OriginSubtype 标注 Message 的来源。零值表示未标注（模型输出、工具结果与旧文件）。
	Origin        Origin        `json:"origin,omitempty"`
	OriginSubtype OriginSubtype `json:"origin_subtype,omitempty"`
	// ToolResults 标注 Message 中每条 ToolResult 的处置来源（仅 EventMessage + RoleTool 时有值）。
	ToolResults []TraceToolResult `json:"tool_results,omitempty"`
	// Turn 记录一次 RunTurn 的终态（仅 EventTurn 有值）。
	Turn *TurnTrace `json:"turn,omitempty"`
	// Step 记录单步模型调用的请求参数与用量（仅 EventStep 有值）。
	Step *StepTrace `json:"step,omitempty"`
	// HarnessFingerprint 标识产生本次事件的 Harness 版本（system_prompt + config 的稳定短指纹）。
	// 每次写入都带上，因为会话续跑期间 Harness 可能已变更。
	HarnessFingerprint string `json:"harness_fingerprint,omitempty"`
}

// TurnTrace 是一次 RunTurn 的终态摘要，使日志在没有内存状态的情况下也能重建完整轨迹。
type TurnTrace struct {
	EvidenceReview string        `json:"evidence_review,omitempty"`
	VisibleSkills  []string      `json:"visible_skills,omitempty"`
	Skills         []skill.Use   `json:"skills,omitempty"`
	OutcomeCheck   *OutcomeCheck `json:"outcome_check,omitempty"`
	Seq            uint64        `json:"seq"`
	Answer         string        `json:"answer"`
	Steps          int           `json:"steps"`
	StoppedByGuard bool          `json:"stopped_by_guard,omitempty"`
	StepLimited    bool          `json:"step_limited,omitempty"`
	StopReason     string        `json:"stop_reason,omitempty"`
	Truncated      bool          `json:"truncated,omitempty"`
	Compacted      bool          `json:"compacted,omitempty"`
	DurationMs     int64         `json:"duration_ms"`
	Continuations  int           `json:"continuations,omitempty"`
	// Error 记录 RunTurn 以错误结束时的问题描述（成功时为空）。
	Error string `json:"error,omitempty"`
}

// StepTrace 是单步模型调用的可观测记录：模型当时看到的请求参数 + 本步用量。
type StepTrace struct {
	// Trial-only evidence from the actual provider request, without copying prompt content.
	SystemSHA256   string                   `json:"system_sha256,omitempty"`
	ToolsSHA256    string                   `json:"tools_sha256,omitempty"`
	Step           int                      `json:"step"`
	Provider       string                   `json:"provider"`
	Model          string                   `json:"model"`
	Phase          string                   `json:"phase,omitempty"` // "loop" | "finish_without_tools" | "evidence_review"
	Thinking       string                   `json:"thinking,omitempty"`
	MaxTokens      int                      `json:"max_tokens,omitempty"`
	Temperature    *float64                 `json:"temperature,omitempty"` // nil = Provider 默认值；0.0 等显式值照常落盘
	WebSearch      bool                     `json:"web_search,omitempty"`
	DisableToolUse bool                     `json:"disable_tool_use,omitempty"`
	Tools          []string                 `json:"tools,omitempty"` // 有序工具名列表（Prefix Cache 漂移诊断）
	HistoryLen     int                      `json:"history_len"`
	StopReason     string                   `json:"stop_reason,omitempty"`
	Usage          provider.NormalizedUsage `json:"usage"`
	WeightedUnits  float64                  `json:"weighted_units"`
	DurationMs     int64                    `json:"duration_ms"`
}

// SessionStore 管理单个会话的追加写 JSONL 持久化文件。
type SessionStore struct {
	index     turnIndex
	trial     bool
	path      string
	mu        sync.Mutex
	file      *os.File
	daily     bool
	emptySize int64 // only newly created auto logs containing exactly one meta event
}

// OpenSessionStore 打开或创建 JSONL 会话文件（O_APPEND 崩溃安全追加写）。
func OpenSessionStore(path string) (*SessionStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("session store path must not be empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create session dir: %w", err)
	}
	return openSessionStore(path, os.O_CREATE, false)
}

// CreateTrialStore must never resume a prior evaluation or append to a concurrent run.
func CreateTrialStore(path string) (*SessionStore, error) {
	s, err := openSessionStore(path, os.O_CREATE|os.O_EXCL, false)
	if err == nil {
		s.trial = true
	}
	return s, err
}

func openSessionStore(path string, flags int, daily bool) (*SessionStore, error) {
	if daily {
		flags |= syscall.O_NOFOLLOW
	}
	f, err := os.OpenFile(path, flags|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open session store %q: %w", path, err)
	}
	// An explicit -session can point at a daily log. Lock before any repair.
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("session in use or cannot lock: %w", err)
	}
	if err := repairTornTail(f); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("repair session store %q: %w", path, err)
	}
	store := &SessionStore{path: path, file: f, daily: daily}
	if daily && flags&os.O_EXCL != 0 {
		store.emptySize = -1
	}
	return store, nil
}

// repairTornTail 修复上次进程崩溃留下的「无换行结尾」尾行，保证后续 O_APPEND 写入总是从新行开始。
// 否则新事件会被拼接到半截残行之后，形成一条位于文件中部的损坏行，导致下次 LoadSessionEvents 直接报错、会话无法续跑。
//   - 尾行是完整 JSON（仅缺换行）：补一个 '\n' 保留该事件；
//   - 尾行是半截 JSON：截断到最后一个 '\n' 之后丢弃残片（LoadSessionEvents 本就会忽略它）。
func repairTornTail(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	size := info.Size()
	if size == 0 {
		return nil
	}

	const chunkSize = 64 * 1024
	var tail []byte
	lineStart := int64(0) // 尾行起始偏移（最后一个 '\n' 之后）
	for end := size; end > 0; {
		start := max(0, end-chunkSize)
		buf := make([]byte, end-start)
		if _, err := f.ReadAt(buf, start); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if i := bytes.LastIndexByte(buf, '\n'); i >= 0 {
			tail = append(buf[i+1:], tail...)
			lineStart = start + int64(i) + 1
			break
		}
		tail = append(buf, tail...)
		end = start
	}
	if len(tail) == 0 {
		return nil // 已以 '\n' 结尾
	}

	trimmed := bytes.TrimSpace(tail)
	if len(trimmed) == 0 || json.Valid(trimmed) {
		_, err := f.Write([]byte{'\n'})
		return err
	}
	return f.Truncate(lineStart)
}

// Path 返回 JSONL 文件路径。
func (s *SessionStore) Path() string {
	return s.path
}

// Append 将一条事件序列化为单行 JSON 并追加落盘。
func (s *SessionStore) Append(ev SessionEvent) error {
	if s == nil {
		return nil
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	if ev.SchemaVersion == 0 {
		ev.SchemaVersion = CurrentSchemaVersion
	}
	line, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("marshal session event: %w", err)
	}
	line = append(line, '\n')

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.file == nil {
		return fmt.Errorf("session store is closed")
	}
	if _, err := s.file.Write(line); err != nil {
		return fmt.Errorf("write session event: %w", err)
	}
	s.index.add(ev, line)
	if s.emptySize == -1 && ev.Type == EventMeta {
		s.emptySize = int64(len(line))
	} else {
		s.emptySize = 0
	}
	return nil
}

// LoadEventsWithTurnSeq 返回用于回放的事件（已按最后一条 snapshot 截取）以及
// 整个文件中已落盘的最大 turn 序号。序号必须跨 snapshot 统计：续跑后的 turn.seq
// 要接着已有最大值递增，否则同一份 JSONL 里会出现重复序号，Trace 重建无法排序去重。
//
// 代价：整份文件只做一次全量解析，截取与取最大序号都在内存切片上扫一遍。
// 启动时磁盘解析仍是 O(文件大小)，O(当前 history) 只对回放阶段成立。
func (s *SessionStore) LoadEventsWithTurnSeq() ([]SessionEvent, uint64, error) {
	events, seq, _, err := s.loadForResume()
	return events, seq, err
}

type resumedTurn struct {
	steps      []provider.NormalizedUsage
	unfinished bool
}

func (s *SessionStore) loadForResume() ([]SessionEvent, uint64, resumedTurn, error) {
	var last resumedTurn
	if s == nil {
		return nil, 0, last, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := LoadAllSessionEvents(s.path)
	if err != nil {
		return nil, 0, last, err
	}
	s.index = turnIndex{}
	// Only the last task can receive a new vote after resume.
	start := len(all)
	for start > 0 {
		start--
		if IsUserInput(all[start]) || all[start].Type == EventReset {
			break
		}
	}
	for _, ev := range all[start:] {
		s.index.add(ev, nil)
		// Preserve the terminal status even if a later snapshot hides it.
		// A log ending mid-operation has no final turn record.
		if ev.Type == EventTurn && ev.Turn != nil {
			last.unfinished = ev.Turn.unfinished()
		} else if msg := ev.Message; ev.Type == EventMessage && msg != nil && msg.Role != provider.RoleUser {
			last.unfinished = msg.Role == provider.RoleTool || len(msg.ToolCalls) > 0
		}
	}
	// A manual compaction can follow the last turn. Recover its steps
	// before dropping pre-snapshot events, without replaying their messages.
	for i := len(all) - 1; i >= 0; i-- {
		ev := &all[i]
		if ev.Type == EventReset || (ev.Type == EventMessage && ev.Message != nil && ev.Message.Role == provider.RoleUser && ev.Origin != OriginSynthetic && ev.Origin != OriginHook) {
			break
		}
		if ev.Type == EventStep && ev.Step != nil {
			last.steps = append(last.steps, ev.Step.Usage)
			if ev.Step.Step == 1 {
				break
			}
		}
	}
	slices.Reverse(last.steps)
	return truncateToLastSnapshot(all), maxTurnSeq(all), last, nil
}

// LoadSessionEvents 读取指定路径的 JSONL 会话事件列表。
// 若文件中存在 EventSnapshot 事件，只返回最后一条 snapshot 及其之后的事件，
// 跳过之前所有旧 message/usage/compaction。
// 注意：截取发生在解析之后，所以磁盘解析仍是整份文件；省下的是回放阶段
// （ReplaySessionEvents 只处理 O(当前 history) 条事件）与后续每轮请求的 history 体积。
// 崩溃安全策略：若最后一行因进程异常退出而写入半截导致 JSON 损坏，则优雅忽略该残缺尾行；
// 位于文件中部的损坏行一律报错，避免把写坏的日志静默当成合法会话续跑。
func LoadSessionEvents(path string) ([]SessionEvent, error) {
	all, err := LoadAllSessionEvents(path)
	if err != nil {
		return nil, err
	}
	return truncateToLastSnapshot(all), nil
}

// LoadAllSessionEvents 读取文件中的全部事件，不做 snapshot 截取。
// Trace 重建、训练数据导出与 /recompact 都需要完整事件流，因此作为库外可用的入口导出。
func LoadAllSessionEvents(path string) ([]SessionEvent, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("open session log %q: %w", path, err)
	}
	defer f.Close()
	return ReadSessionEvents(f)
}

// ReadSessionEvents decodes a read-only stream without opening a writable store.
func ReadSessionEvents(f io.Reader) ([]SessionEvent, error) {
	var events []SessionEvent
	scanner := bufio.NewScanner(f)
	// 放宽单行上限到 16MB，snapshot 行可能较大（含完整 history 序列化）
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)

	lineNo := 0
	var lastBadLineErr error
	for scanner.Scan() {
		lineNo++
		raw := strings.TrimSpace(scanner.Text())
		if raw == "" {
			continue
		}
		if lastBadLineErr != nil {
			return nil, lastBadLineErr
		}
		var ev SessionEvent
		if err := json.Unmarshal([]byte(raw), &ev); err != nil {
			lastBadLineErr = fmt.Errorf("corrupt session event at line %d: %w", lineNo, err)
			continue
		}
		events = append(events, ev)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan session log: %w", err)
	}
	return events, nil
}

// truncateToLastSnapshot 从最后一条 snapshot 事件处截取；没有 snapshot 时原样返回。
func truncateToLastSnapshot(all []SessionEvent) []SessionEvent {
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].Type == EventSnapshot {
			// Snapshots contain history only. Carry forward metadata and billing
			// in memory, including for old logs, without replaying old messages.
			var usage provider.NormalizedUsage
			for _, ev := range all[:i] {
				switch ev.Type {
				case EventMeta:
					if ev.SessionID != "" {
						all[i].SessionID = ev.SessionID
					}
				case EventUsage:
					if ev.Usage != nil {
						usage = usage.Add(*ev.Usage)
					}
				case EventStep:
					if ev.Step != nil {
						usage = usage.Add(ev.Step.Usage)
					}
				}
			}
			all[i].Usage = &usage
			return all[i:]
		}
	}
	return all
}

// maxTurnSeq 返回事件流中已落盘的最大 turn 序号（没有 turn 事件时为 0）。
func maxTurnSeq(events []SessionEvent) uint64 {
	var hi uint64
	for _, ev := range events {
		if ev.Type == EventTurn && ev.Turn != nil && ev.Turn.Seq > hi {
			hi = ev.Turn.Seq
		}
	}
	return hi
}

// Close 关闭底层文件句柄。
func (s *SessionStore) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.file == nil {
		return nil
	}
	// Opening the picker and switching immediately must not leave a blank session.
	if s.emptySize > 0 {
		if fi, err := s.file.Stat(); err == nil && fi.Size() == s.emptySize {
			if disk, err := os.Lstat(s.path); err == nil && os.SameFile(fi, disk) {
				_ = os.Remove(s.path)
				_ = syscall.Rmdir(ArtifactDir(s.path)) // empty directory only
			}
		}
	}
	err := s.file.Close()
	s.file = nil
	return err
}

// ReplaySessionEvents 将 JSONL 事件流重放为当前活跃的 Canonical History 与累计 Usage。
// 内置两项断点续跑一致性保障：
//  1. 正确处理 EventReset，避免 /reset 后重启历史诈尸或后续 EventCompaction 索引错位；
//  2. 若进程在工具执行期间崩溃/SIGKILL 导致悬挂未配对的 Assistant(ToolCalls)，
//     自动补齐一条 interrupted 错误 RoleTool，防止重启后下一轮调用直接触发上游 HTTP 400。
//     自愈仅存在于内存、不回写日志，因此每次重放都必须在「同一位置」确定性地重新补齐：
//     不仅检查末尾，还要在悬挂 ToolCalls 之后出现非 RoleTool 消息或 EventCompaction 时就地补齐，
//     这样续跑后追加的新消息与 DroppedCount 索引在下一次重启时依然与运行时内存历史一致。
func ReplaySessionEvents(events []SessionEvent) (sessionID string, history []provider.Message, totalUsage provider.NormalizedUsage) {
	sessionID, history, totalUsage, _ = replayWithOrigins(events)
	return
}

func replayWithOrigins(events []SessionEvent) (sessionID string, history []provider.Message, totalUsage provider.NormalizedUsage, origins []Origin) {
	heal := func() {
		history = healDanglingToolCalls(history)
		if len(origins) < len(history) {
			origins = append(origins, "")
		}
	}
	for _, ev := range events {
		switch ev.Type {
		case EventMeta:
			if ev.SessionID != "" {
				sessionID = ev.SessionID
			}
		case EventMessage:
			if ev.Message == nil {
				continue
			}
			// 旧版本在熔断收尾时往 history 追加过 "[SYSTEM NOTICE: ... Tool use is now disabled]"，
			// 之后每一轮模型都照做、不再调用工具。现在熔断只由代码收口，不再产生这条消息；
			// 这里按 origin 标签把历史文件里的残留通知摘掉，让被污染的会话续跑时恢复工具能力。
			if ev.Origin == OriginSynthetic && ev.OriginSubtype == SubtypeGuardStop {
				continue
			}
			if ev.Message.Role != provider.RoleTool {
				heal()
			}
			history = append(history, *ev.Message)
			origins = append(origins, ev.Origin)
		case EventUsage:
			if ev.Usage != nil {
				totalUsage = totalUsage.Add(*ev.Usage)
			}
		case EventStep:
			// 单步记录携带与 EventUsage 等价的账单（同一调用只写其一），不参与 history 回放
			if ev.Step != nil {
				totalUsage = totalUsage.Add(ev.Step.Usage)
			}
		case EventCompaction:
			heal()
			if ev.DroppedCount > 0 && ev.DroppedCount <= len(history) {
				history, origins = foldHistory(history, origins, ev.DroppedCount, ev.PinnedUser, ev.Summary)
			}
		case EventSnapshot:
			if ev.SessionID != "" {
				sessionID = ev.SessionID
			}
			if ev.Usage != nil {
				totalUsage = *ev.Usage
			}
			if len(ev.Snapshot) > 0 {
				history = make([]provider.Message, len(ev.Snapshot))
				copy(history, ev.Snapshot)
				origins = make([]Origin, len(history))
				if len(ev.SnapshotOrigins) == len(history) {
					copy(origins, ev.SnapshotOrigins)
				}
			}
		case EventReset:
			history = nil
			origins = nil
		case EventTurn:
			// 终态摘要仅供 Trace 重建，不参与 history 回放
		}
	}

	heal()
	return
}

// healDanglingToolCalls 若 history 末尾是未配对的 Assistant(ToolCalls)，为其补齐一条 interrupted 错误 RoleTool。
func healDanglingToolCalls(history []provider.Message) []provider.Message {
	if len(history) == 0 {
		return history
	}
	last := history[len(history)-1]
	if last.Role != provider.RoleAssistant || len(last.ToolCalls) == 0 {
		return history
	}
	healed := make([]provider.ToolResult, 0, len(last.ToolCalls))
	for _, tc := range last.ToolCalls {
		healed = append(healed, provider.ToolResult{
			CallID:   tc.ID,
			ToolName: tc.Name,
			IsError:  true,
			Content:  `{"error":"interrupted","retryable":true,"hint":"previous tool execution was interrupted before completion; retry if still needed"}`,
		})
	}
	return append(history, provider.NewToolResultsMessage(healed))
}
