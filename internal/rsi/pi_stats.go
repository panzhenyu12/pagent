package rsi

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/panzhenyu12/pagent/internal/agent"
)

// PIStats is deliberately separate from pagent JSONL accounting. It counts
// recorded events, not ultimate task failures, and emits only fixed labels.
type PIStats struct {
	agent.RetryStats
	Sessions     int                     `json:"sessions"`
	UserTurns    int                     `json:"user_messages"`
	ToolResults  int                     `json:"tool_results"`
	ToolErrors   int                     `json:"tool_errors"`
	ModelErrors  int                     `json:"model_errors"`
	Aborted      int                     `json:"aborted"`
	Signals      map[string]FailureCount `json:"signals"`
	ToolFamilies map[string]PiToolFamily `json:"tool_families"`
}

type PiToolFamily struct {
	Results  int            `json:"results"`
	Errors   FailureCount   `json:"errors"`
	BySignal map[string]int `json:"by_signal,omitempty"`
}

// Never expose a raw tool name. Names can include a private MCP server or project.
func piFamily(name string) string {
	name = strings.ToLower(name)
	switch {
	case strings.Contains(name, "browser"):
		return "browser"
	case name == "bash", name == "ctx_execute", name == "mcp":
		return name
	default:
		return "other"
	}
}

type FailureCount struct {
	Events   int `json:"events"`
	Sessions int `json:"sessions"`
	Turns    int `json:"user_turns"`
}
type piEvent struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	Message struct {
		ToolCallID   string          `json:"toolCallId"`
		Role         string          `json:"role"`
		ToolName     string          `json:"toolName"`
		StopReason   string          `json:"stopReason"`
		IsError      bool            `json:"isError"`
		ErrorMessage string          `json:"errorMessage"`
		Content      json.RawMessage `json:"content"`
	} `json:"message"`
}

func (s *PIStats) readSession(path string, ids map[string]bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 32*1024*1024)
	sessions, turns := map[string]bool{}, map[string]bool{}
	hasTurn := false
	count := func(key string, c FailureCount) FailureCount {
		c.Events++
		if !sessions[key] {
			c.Sessions++
			sessions[key] = true
		}
		if hasTurn && !turns[key] {
			c.Turns++
			turns[key] = true
		}
		return c
	}
	var retry agent.RetryTracker
	first := true
	for scanner.Scan() {
		var e piEvent
		if err := json.Unmarshal(scanner.Bytes(), &e); err != nil {
			return fmt.Errorf("malformed Pi event")
		}
		if first {
			first = false
			if e.Type != "session" || e.ID == "" {
				return fmt.Errorf("expected a Pi session header")
			}
			if ids[e.ID] {
				return nil
			}
			ids[e.ID] = true
			s.Sessions++
			continue
		}
		if e.Type != "message" {
			continue
		}
		m := e.Message
		var kind string
		switch m.Role {
		case "user":
			s.UserTurns++
			retry = agent.RetryTracker{}
			hasTurn = true
			clear(turns)
			continue
		case "assistant":
			var parts []struct {
				Type, ID, Name string
				Arguments      json.RawMessage
			}
			if json.Unmarshal(m.Content, &parts) == nil {
				retry.BeginBatch()
				for _, part := range parts {
					if part.Type == "toolCall" {
						retry.Call(part.ID, part.Name, part.Arguments)
					}
				}
			}
			if m.StopReason == "aborted" {
				s.Aborted++
				continue
			}
			if m.StopReason != "error" {
				continue
			}
			s.ModelErrors++
			msg := strings.ToLower(m.ErrorMessage)
			switch {
			case strings.Contains(msg, "401"):
				kind = "model_401"
			case strings.Contains(msg, "fetch failed") || strings.Contains(msg, "failed to fetch"):
				kind = "model_fetch"
			case strings.Contains(msg, "stream") && strings.Contains(msg, "failed"):
				kind = "model_stream"
			case strings.Contains(msg, "connect"):
				kind = "model_connection"
			case strings.Contains(msg, "timeout") || strings.Contains(msg, "timed out"):
				kind = "model_timeout"
			case strings.Contains(msg, "400"):
				kind = "model_400"
			default:
				kind = "model_other"
			}
		case "toolResult":
			s.ToolResults++
			retry.Result(&s.RetryStats, m.ToolCallID, m.ToolName, m.IsError)
			family := piFamily(m.ToolName)
			group := s.ToolFamilies[family]
			group.Results++
			if !m.IsError {
				s.ToolFamilies[family] = group
				continue
			}
			s.ToolErrors++
			content := strings.ToLower(string(m.Content))
			switch {
			case strings.Contains(content, "validation") || strings.Contains(content, "invalid arguments"):
				kind = "tool_validation"
			case strings.Contains(content, "timed out") || strings.Contains(content, "timeout"):
				kind = "tool_timeout"
			case strings.Contains(content, "exited") || strings.Contains(content, "exit code"):
				kind = "tool_exit"
			default:
				kind = "tool_other"
			}
			group.Errors = count("family/"+family, group.Errors)
			if group.BySignal == nil {
				group.BySignal = make(map[string]int)
			}
			group.BySignal[kind]++
			s.ToolFamilies[family] = group
		default:
			continue
		}
		s.Signals[kind] = count(kind, s.Signals[kind])
	}
	return scanner.Err()
}

func AnalyzePi(dir string) (PIStats, error) {
	stats := PIStats{Signals: make(map[string]FailureCount), ToolFamilies: make(map[string]PiToolFamily)}
	ids := map[string]bool{}
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() {
		return stats, fmt.Errorf("expected a Pi session directory")
	}
	err = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() || filepath.Ext(path) != ".jsonl" {
			return nil
		}
		return stats.readSession(path, ids)
	})
	return stats, err
}
