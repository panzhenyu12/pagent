package agent

import (
	"bufio"
	"encoding/json"
	"fmt"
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
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open session store %q: %w", path, err)
	}
	return &SessionStore{
		path: path,
		file: f,
	}, nil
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
func LoadSessionEvents(path string) ([]SessionEvent, error) {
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
	// 放宽单行上限到 4MB，防止较大 tool_result 触发默认 64KB 限制
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	lineNo := 0
	var lastBadLineErr error
	for scanner.Scan() {
		lineNo++
		raw := strings.TrimSpace(scanner.Text())
		if raw == "" {
			continue
		}
		// 若上一行损坏但后面还有有效行，说明文件中间已损坏，直接报错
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
	// 若只有最后一行半截残缺（lastBadLineErr != nil），容忍忽略，保留前面所有完整事件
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
//  2. 若进程在工具执行期间崩溃/SIGKILL 导致末尾悬挂未配对的 Assistant(ToolCalls)，
//     自动补齐一条 interrupted 错误 RoleTool，防止重启后下一轮调用直接触发上游 HTTP 400。
func ReplaySessionEvents(events []SessionEvent) (sessionID string, history []provider.Message, totalUsage provider.NormalizedUsage) {
	for _, ev := range events {
		switch ev.Type {
		case EventMeta:
			if ev.SessionID != "" {
				sessionID = ev.SessionID
			}
		case EventMessage:
			if ev.Message != nil {
				history = append(history, *ev.Message)
			}
		case EventUsage:
			if ev.Usage != nil {
				totalUsage = totalUsage.Add(*ev.Usage)
			}
		case EventCompaction:
			if ev.DroppedCount > 0 && ev.DroppedCount <= len(history) {
				history = buildCompactedHistory(ev.Summary, history[ev.DroppedCount:])
			}
		case EventReset:
			history = nil
		}
	}

	// 崩溃自愈：检查末尾是否悬挂未配对的 ToolCalls
	if len(history) > 0 {
		last := history[len(history)-1]
		if last.Role == provider.RoleAssistant && len(last.ToolCalls) > 0 {
			healed := make([]provider.ToolResult, 0, len(last.ToolCalls))
			for _, tc := range last.ToolCalls {
				healed = append(healed, provider.ToolResult{
					CallID:   tc.ID,
					ToolName: tc.Name,
					IsError:  true,
					Content:  `{"error":"interrupted","retryable":true,"hint":"previous tool execution was interrupted before completion; retry if still needed"}`,
				})
			}
			history = append(history, provider.NewToolResultsMessage(healed))
		}
	}

	return sessionID, history, totalUsage
}
