package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/curation"
	"github.com/panzhenyu12/pagent/internal/provider"
)

func TestOfflineExport(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := t.TempDir()
	learnDir := filepath.Join(home, "personal")
	dir, _ := agent.SessionsDir(root)
	store, id, err := agent.NewDailyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := store.Path()
	user := provider.NewUserMessage("curated request")
	a := provider.Message{Role: provider.RoleAssistant, Content: "answer", ProviderMeta: &provider.ProviderMeta{ReasoningContent: "plan"}}
	events := []agent.SessionEvent{{Type: agent.EventMeta, SessionID: id}, {Type: agent.EventMessage, Message: &user, Origin: agent.OriginUser}, {Type: agent.EventMessage, Message: &a}, {Type: agent.EventTurn, Turn: &agent.TurnTrace{Seq: 1}}}
	for _, e := range events {
		if err = store.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	all, err := agent.LoadAllSessionEvents(path)
	if err != nil {
		t.Fatal(err)
	}
	ref := agent.ReferenceTurn(all)
	if err = curation.Append(learnDir, root, id, ref, curation.Helpful, "demo", "v1", "helpful", "private"); err != nil {
		t.Fatal(err)
	}
	if err = store.Append(agent.SessionEvent{Type: agent.EventReset}); err != nil {
		t.Fatal(err)
	}
	user.Content = "unrated"
	events[3].Turn.Seq = 2
	for _, e := range events[1:] {
		if err = store.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, string, error) {
		var stdout, stderr bytes.Buffer
		err := runCLI(t.Context(), append([]string{"export", "-learn-dir", learnDir}, args...), &stdout, &stderr)
		return stdout.String(), stderr.String(), err
	}
	var expected string
	for _, source := range [][]string{{"-in", path}, {"-root", root}, {"-all-workspaces"}} {
		out, stats, err := run(append(source, "--format", "sft", "-curated-only")...)
		if err != nil || !strings.Contains(out, `"curated":true`) || strings.Contains(out, "unrated") || !strings.Contains(out, "<think>") || !strings.Contains(stats, `"dropped_uncurated":1`) {
			t.Fatal(err, out, stats)
		}
		if expected != "" && expected != out {
			t.Fatal("nondeterministic")
		}
		expected = out
	}
	data, report := filepath.Join(home, "training", "data.jsonl"), filepath.Join(home, "training", "stats.json")
	stdout, stderr, err := run("-format", "sft", "-in", path, "-pure-chatml", "-keep-reasoning=false", "-out", data, "-stats", report)
	if err != nil || stdout != "" || stderr != "" {
		t.Fatal(err, stdout, stderr)
	}
	for _, p := range []string{data, report} {
		if st, err := os.Stat(p); err != nil || st.Mode().Perm() != 0600 {
			t.Fatal("unsafe output", err)
		}
	}
	raw, _ := os.ReadFile(data)
	stats, _ := os.ReadFile(report)
	if bytes.Contains(raw, []byte("plan")) || bytes.Contains(raw, []byte("meta")) || bytes.Count(raw, []byte("\n")) != 2 || !json.Valid(stats) || !bytes.Contains(stats, []byte(`"exported":2`)) {
		t.Fatal(string(raw), string(stats))
	}
	if out, s, err := run("-format", "dpo", "-in", path); out != "" || err != nil || !strings.Contains(s, `"dropped_unpaired":2`) {
		t.Fatal(out, s, err)
	}
	link := filepath.Join(home, "sym")
	if err = os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-in", path, "-out", path}, {"-in", path, "-stats", link}, {"-in", link}, {"-in", path, "-all-workspaces"}, {"-in", path, "-root", root}, {"-in", path, "-out", data}, {"-reasoning-format", "invalid"}, {"-format", "invalid"}} {
		if _, _, err := run(append([]string{"-format", "sft"}, args...)...); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("modified source")
	}
	copyPath := filepath.Join(home, "other.jsonl")
	if err = os.WriteFile(copyPath, bytes.Replace(before, []byte("curated request"), []byte("edited"), 1), 0600); err != nil {
		t.Fatal(err)
	}
	if out, _, err := run("-format", "sft", "-in", copyPath, "-curated-only"); out != "" || err != nil {
		t.Fatal("trusted mismatched digest", err)
	}
}
