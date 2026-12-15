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
	"strings"
	"sync"
	"time"

	"github.com/panzhenyu12/pagent/internal/provider"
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
	// LoadEvents 加载时直接定位到文件中最后一条 EventSnapshot，从它开始回放，
	// 跳过之前所有旧事件，使启动成本从 O(全部历史) 降为 O(当前 history + snapshot 后的新事件)。
	EventSnapshot EventType = "snapshot"
)

// SessionEvent 是写入 JSONL 的单行事件信封。
// 原始消息永远只追加不删除，压缩仅追加一条 EventCompaction，兼具可审计性与断点续跑能力。
type SessionEvent struct {
	Type         EventType                 `json:"type"`
	Timestamp    time.Time                 `json:"ts"`
	SessionID    string                    `json:"session_id,omitempty"`
	Message      *provider.Message         `json:"message,omitempty"`
	Provider     string                    `json:"provider,omitempty"`
	Model        string                    `json:"model,omitempty"`
	Usage        *provider.NormalizedUsage `json:"usage,omitempty"`
	DroppedCount int                       `json:"dropped_count,omitempty"`
	Summary      string                    `json:"summary,omitempty"`
	// Snapshot 仅在 EventSnapshot 事件中非空，存储完整压缩后的 Canonical History。
	Snapshot []provider.Message `json:"snapshot,omitempty"`
}

// SessionStore 管理单个会话的追加写 JSONL 持久化文件。
type SessionStore struct {
	path string
	mu   sync.Mutex
	file *os.File
}

// OpenSessionStore 打开或创建 JSONL 会话文件（O_APPEND 崩溃安全追加写）。
func OpenSessionStore(path string) (*SessionStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("session store path must not be empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create session dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open session store %q: %w", path, err)
	}
	if err := repairTornTail(f); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("repair session store %q: %w", path, err)
	}
	return &SessionStore{
		path: path,
		file: f,
	}, nil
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
	return nil
}

// LoadEvents 从头读取 JSONL 事件流。
// 崩溃安全策略：若最后一行因进程异常退出而写入半截导致 JSON 损坏，则优雅忽略该残缺尾行。
func (s *SessionStore) LoadEvents() ([]SessionEvent, error) {
	if s == nil {
		return nil, nil
	}
	return LoadSessionEvents(s.path)
}

// LoadSessionEvents 读取指定路径的 JSONL 会话事件列表。
// 若文件中存在 EventSnapshot 事件，只返回最后一条 snapshot 及其之后的事件，
// 跳过之前所有旧 message/usage/compaction，使回放成本从 O(全部历史) 降为 O(当前 history)。
func LoadSessionEvents(path string) ([]SessionEvent, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("open session log %q: %w", path, err)
	}
	defer f.Close()

	var allEvents []SessionEvent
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
		allEvents = append(allEvents, ev)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan session log: %w", err)
	}

	// 找最后一条 snapshot 事件，从它开始截取（跳过之前所有旧事件）
	snapshotIdx := -1
	for i := len(allEvents) - 1; i >= 0; i-- {
		if allEvents[i].Type == EventSnapshot {
			snapshotIdx = i
			break
		}
	}
	if snapshotIdx >= 0 {
		return allEvents[snapshotIdx:], nil
	}
	return allEvents, nil
}
// loadAllSessionEvents 读取全部事件，不做 snapshot 截取，供测试和 /recompact 使用。
func loadAllSessionEvents(path string) ([]SessionEvent, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("open session log %q: %w", path, err)
	}
	defer f.Close()

	var events []SessionEvent
	scanner := bufio.NewScanner(f)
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
	for _, ev := range events {
		switch ev.Type {
		case EventMeta:
			if ev.SessionID != "" {
				sessionID = ev.SessionID
			}
		case EventMessage:
			if ev.Message != nil {
				if ev.Message.Role != provider.RoleTool {
					history = healDanglingToolCalls(history)
				}
				history = append(history, *ev.Message)
			}
		case EventUsage:
			if ev.Usage != nil {
				totalUsage = totalUsage.Add(*ev.Usage)
			}
		case EventCompaction:
			history = healDanglingToolCalls(history)
			if ev.DroppedCount > 0 && ev.DroppedCount <= len(history) {
				history = buildCompactedHistory(ev.Summary, history[ev.DroppedCount:])
			}
		case EventSnapshot:
			// snapshot 直接替换 history（usage 从快照后的事件重新累计，快照前的已包含在内）
			if len(ev.Snapshot) > 0 {
				history = make([]provider.Message, len(ev.Snapshot))
				copy(history, ev.Snapshot)
			}
		case EventReset:
			history = nil
		}
	}

	return sessionID, healDanglingToolCalls(history), totalUsage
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
