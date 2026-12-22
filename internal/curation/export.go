package curation

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/panzhenyu12/pagent/internal/agent"
)

type Options struct {
	Format, ReasoningFormat                       string
	Strip, KeepReasoning, CuratedOnly, PureChatML bool
	TRL                                           bool
}
type Stats struct {
	Sessions    int            `json:"sessions_scanned"`
	Exported    int            `json:"exported"`
	Secret      int            `json:"dropped_secret"`
	Incomplete  int            `json:"dropped_incomplete"`
	Unpaired    int            `json:"dropped_unpaired"`
	Empty       int            `json:"dropped_empty"`
	NotCurated  int            `json:"dropped_uncurated"`
	Negative    int            `json:"dropped_negative"`
	AvgMessages float64        `json:"sft_avg_messages"`
	AvgChars    float64        `json:"sft_avg_chars"`
	Sources     map[string]int `json:"dpo_sources"`
}
type Exporter struct {
	opts            Options
	enc             *json.Encoder
	stats           Stats
	messages, chars int
}

func NewExporter(o Options, out io.Writer) (*Exporter, error) {
	if o.Format != "sft" && o.Format != "dpo" {
		return nil, errors.New("expected -format sft|dpo")
	}
	if o.ReasoningFormat == "" {
		o.ReasoningFormat = "think_tags"
	}
	if o.ReasoningFormat != "field" && o.ReasoningFormat != "think_tags" {
		return nil, errors.New("expected -reasoning-format think_tags|field")
	}
	if o.PureChatML && o.Format != "sft" {
		return nil, errors.New("-pure-chatml requires sft")
	}
	if o.TRL && o.Format != "dpo" {
		return nil, errors.New("-trl requires dpo")
	}
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	return &Exporter{opts: o, enc: enc, stats: Stats{Sources: map[string]int{hitl: 0, retry: 0}}}, nil
}
func (x *Exporter) Stats() Stats {
	s := x.stats
	if s.Exported > 0 && x.opts.Format == "sft" {
		s.AvgMessages = float64(x.messages) / float64(s.Exported)
		s.AvgChars = float64(x.chars) / float64(s.Exported)
	}
	return s
}

// File never opens SessionStore (which can repair a torn tail on resume).
// Process one log at a time and look up labels only in the specified workspaces.
func (x *Exporter) File(ctx context.Context, path, root string, hashes []string) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return errors.New("expected regular session file")
	}
	events, err := agent.ReadSessionEvents(f)
	if err != nil {
		return errors.New("cannot decode session events")
	}
	id := ""
	for _, e := range events {
		if e.Type == agent.EventMeta && e.SessionID != "" {
			if !validID.MatchString(e.SessionID) || id != "" && e.SessionID != id {
				return errors.New("invalid or mixed session identity")
			}
			id = e.SessionID
		}
	}
	labels := map[uint64][]Label{}
	if id != "" {
		for _, key := range hashes {
			ls, err := Load(root, key, id)
			if err != nil {
				return err
			}
			for _, l := range ls {
				labels[l.TurnStart] = append(labels[l.TurnStart], l)
			}
		}
	}
	return x.session(ctx, id, events, labels)
}

// Each sample starts with the real task. Never join a dangling call to a later
// task, a new segment, or a snapshot's replay of an earlier tool result.
func (x *Exporter) session(ctx context.Context, id string, events []agent.SessionEvent, labels map[uint64][]Label) error {
	x.stats.Sessions++
	start := -1
	model := ""
	prelude := -1
	turns := 0
	for i, e := range events {
		if err := ctx.Err(); err != nil {
			return err
		}
		switch e.Type {
		case agent.EventCompaction, agent.EventReset:
			if start >= 0 {
				x.stats.Incomplete++
				turns++
			}
			start, prelude, model = -1, -1, ""
		case agent.EventMessage:
			if agent.IsUserInput(e) {
				if start >= 0 {
					x.stats.Incomplete++
					turns++
				}
				start = i
				if prelude >= 0 {
					start = prelude
				}
				prelude = -1
			} else if start < 0 && prelude < 0 && e.Message != nil && (e.Message.Role == "system" || !x.opts.Strip && e.Origin == agent.OriginHook) {
				prelude = i
			}
		case agent.EventTurn:
			if start < 0 {
				prelude = -1
				continue
			}
			turns++
			turn := events[start : i+1]
			start = -1
			if failed(e.Turn) {
				x.stats.Incomplete++
				continue
			}
			curated, negative := false, false
			if ls := labels[e.Turn.Seq]; len(ls) > 0 {
				ref := agent.ReferenceTurn(turn)
				for _, l := range ls {
					if ref.Seq == l.TurnStart && ref.Count == l.MsgCount && ref.Digest == l.Digest {
						if l.Kind == Negative {
							negative = true
						} else {
							curated = true
						}
					}
				}
			}
			if x.opts.Format == "sft" && negative {
				x.stats.Negative++
				continue
			}
			if x.opts.CuratedOnly && (!curated || negative) {
				x.stats.NotCurated++
				continue
			}
			if err := x.emit(id, turn, model, curated); err != nil {
				return err
			}
		}
		if e.Type == agent.EventStep && e.Step != nil && e.Step.Model != "" {
			model = e.Step.Model
		} else if e.Model != "" && (e.Type == agent.EventMeta || e.Type == agent.EventStep) {
			model = e.Model
		}
	}
	if start >= 0 {
		x.stats.Incomplete++
	} else if turns == 0 {
		x.stats.Empty++
	}
	return nil
}

func failed(t *agent.TurnTrace) bool {
	if t == nil || t.StoppedByGuard || t.Truncated || t.Error != "" {
		return true
	}
	switch strings.ToLower(t.StopReason) {
	case "", "end_turn", "stop", "completed", "success":
		return false
	default:
		return true
	}
}

type sftMeta struct {
	SessionID string `json:"session_id"`
	Curated   bool   `json:"curated"`
	Model     string `json:"model"`
}
type sftRow struct {
	Messages []message `json:"messages"`
	Meta     *sftMeta  `json:"meta,omitempty"`
}
type dpoMeta struct {
	Source    string `json:"source"`
	SessionID string `json:"session_id"`
	Reason    string `json:"reason"`
}
type dpoRow struct {
	Prompt   []message `json:"prompt"`
	Chosen   message   `json:"chosen"`
	Rejected message   `json:"rejected"`
	Meta     dpoMeta   `json:"meta"`
}

func (x *Exporter) emit(id string, events []agent.SessionEvent, model string, curated bool) error {
	t, why := x.opts.clean(events, model)
	if secret(id) || secret(t.model) {
		why = sensitive
	}
	switch why {
	case sensitive:
		x.stats.Secret++
		return nil
	case incomplete:
		x.stats.Incomplete++
		return nil
	case empty:
		x.stats.Empty++
		return nil
	case unpaired:
		x.stats.Unpaired++
		return nil
	}
	if x.opts.Format == "dpo" {
		return x.pairs(id, t)
	}
	row := sftRow{Messages: t.messages}
	if !x.opts.PureChatML {
		row.Meta = &sftMeta{id, curated, t.model}
	}
	if err := x.enc.Encode(row); err != nil {
		return err
	}
	x.stats.Exported++
	x.messages += len(t.messages)
	for _, m := range t.messages {
		x.chars += utf8.RuneCountInString(m.Content) + utf8.RuneCountInString(m.Reasoning)
		for _, c := range m.Calls {
			x.chars += utf8.RuneCountInString(c.Function.Arguments)
		}
	}
	return nil
}

// Cross-tool fixes must reference the same explicit target. An unrelated
// successful lookup is not evidence that the failed operation was fixed.
func sameTarget(a, b function) bool {
	var left, right map[string]json.RawMessage
	if json.Unmarshal([]byte(a.Arguments), &left) != nil || json.Unmarshal([]byte(b.Arguments), &right) != nil {
		return false
	}
	for _, key := range []string{"path", "file_path", "filename", "url"} {
		var value string
		if json.Unmarshal(left[key], &value) == nil && strings.TrimSpace(value) != "" && string(right[key]) == string(left[key]) {
			return true
		}
	}
	return false
}

// Only compare adjacent, unambiguous tool steps. Neither the rejection,
// its result nor the user's reason may leak into the shared prefix.
func (x *Exporter) pairs(id string, t trajectory) error {
	before := x.stats.Exported
	for i, bad := range t.steps {
		if bad.source == "" || i+1 == len(t.steps) {
			continue
		}
		good := t.steps[i+1]
		if !good.success || good.index != bad.index+2 {
			continue
		}
		a, b := t.messages[bad.index], t.messages[good.index]
		if len(b.Calls) != 1 || a.Calls[0].Function == b.Calls[0].Function {
			continue
		}
		if bad.source == retry && a.Calls[0].Function.Name != b.Calls[0].Function.Name && !sameTarget(a.Calls[0].Function, b.Calls[0].Function) {
			continue
		}
		meta := dpoMeta{bad.source, id, bad.reason}
		var row any = dpoRow{t.messages[:bad.index], b, a, meta}
		if x.opts.TRL {
			row = struct {
				Prompt   []message `json:"prompt"`
				Chosen   []message `json:"chosen"`
				Rejected []message `json:"rejected"`
				Meta     dpoMeta   `json:"meta"`
			}{t.messages[:bad.index], []message{b}, []message{a}, meta}
		}
		if err := x.enc.Encode(row); err != nil {
			return err
		}
		x.stats.Sources[bad.source]++
		x.stats.Exported++
	}
	if before == x.stats.Exported {
		x.stats.Unpaired++
	}
	return nil
}
