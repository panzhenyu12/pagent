package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/panzhenyu12/pagent/internal/agent"
)

// Numbers refer to the last printed list even if another terminal creates a log.
type sessionPicker struct {
	dir string
	ids []string
}

func openCLISession(root, path string, auto bool) (*agent.SessionStore, string, *sessionPicker, error) {
	if strings.TrimSpace(path) != "" {
		store, err := agent.OpenSessionStore(path)
		return store, "", nil, err
	}
	if !auto {
		return nil, "", nil, nil
	}
	dir, err := agent.SessionsDir(root)
	if err != nil {
		return nil, "", nil, err
	}
	store, id, err := agent.NewDailyStore(dir)
	return store, id, &sessionPicker{dir: dir}, err
}

func (p *sessionPicker) notice() string {
	if p == nil {
		return ""
	}
	return "Auto-saving local messages and tool output (plaintext, -auto-session=false to disable): " + p.dir
}

func (p *sessionPicker) command(s *agent.Session, args []string) (string, bool, error) {
	if p == nil {
		return "", false, fmt.Errorf("/sessions needs automatic saving (start with -auto-session and no -session)")
	}
	switch len(args) {
	case 0:
		logs, err := agent.ListSessions(p.dir)
		if err != nil {
			return "", false, err
		}
		p.ids = nil
		var b strings.Builder
		fmt.Fprintf(&b, "Current: %s\nSaved sessions for this workspace (/sessions <number> to resume):", s.ID())
		for _, log := range logs {
			if log.ID == s.ID() {
				continue
			}
			p.ids = append(p.ids, log.ID)
			fmt.Fprintf(&b, "\n  %d  %s  %s  %d KiB", len(p.ids), log.Modified.Local().Format("2006-01-02 15:04"), log.ID, (log.Bytes+1023)/1024)
		}
		if len(p.ids) == 0 {
			b.WriteString("\n  No other saved sessions.")
		}
		return b.String(), false, nil
	case 1:
		id := args[0]
		if n, err := strconv.Atoi(id); err == nil {
			if n < 1 || n > len(p.ids) {
				return "", false, fmt.Errorf("run /sessions and choose a listed number")
			}
			id = p.ids[n-1]
		}
		if err := s.ResumeDaily(id); err != nil {
			return "", false, err
		}
		p.ids = nil
		return fmt.Sprintf("Resumed %s (%d messages · mode %s · session approvals cleared). Use /history to inspect.", s.ID(), len(s.History()), s.ApprovalMode()), true, nil
	default:
		return "", false, fmt.Errorf("usage: /sessions [number|id]")
	}
}
