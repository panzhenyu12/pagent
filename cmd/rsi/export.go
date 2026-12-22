package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/panzhenyu12/pagent/internal/agent"
	"github.com/panzhenyu12/pagent/internal/curation"
	"github.com/panzhenyu12/pagent/internal/learn"
)

func runExport(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	var o curation.Options
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.Format, "format", "", "sft or dpo")
	in := fs.String("in", "", "one session JSONL")
	root := fs.String("root", "", "workspace (default current directory)")
	all := fs.Bool("all-workspaces", false, "all automatic workspace logs")
	dir := fs.String("learn-dir", os.Getenv("PAGENT_LEARN_DIR"), "private skills parent containing .curation")
	fs.BoolVar(&o.CuratedOnly, "curated-only", false, "only verified positive turns")
	fs.BoolVar(&o.Strip, "strip-scaffolding", true, "remove injected prompts, skill reads and citations")
	fs.BoolVar(&o.KeepReasoning, "keep-reasoning", true, "include recorded assistant reasoning")
	fs.StringVar(&o.ReasoningFormat, "reasoning-format", "think_tags", "think_tags or field")
	fs.BoolVar(&o.TRL, "trl", false, "wrap each DPO completion in a single-message list")
	fs.BoolVar(&o.PureChatML, "pure-chatml", false, "omit SFT metadata")
	out := fs.String("out", "", "new private dataset file (default stdout)")
	stats := fs.String("stats", "", "new private statistics file (default stderr)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *in != "" && *root != "" || *all && (*in != "" || *root != "") {
		return errors.New("expected at most one of -in, -root, -all-workspaces")
	}
	if *root == "" {
		*root = "."
	}
	learnRoot, _, err := learn.DefaultDirs(*dir)
	if err != nil {
		return err
	}
	data, err := newOutput(*out, stdout)
	if err != nil {
		return err
	}
	defer data.close()
	report, err := newOutput(*stats, stderr)
	if err != nil {
		return err
	}
	defer report.close()
	if data.path != "" && data.path == report.path {
		return errors.New("dataset and statistics require separate paths")
	}
	x, err := curation.NewExporter(o, data.w)
	if err != nil {
		return err
	}
	switch {
	case *in != "":
		keys, err := curation.WorkspaceKeys(learnRoot, "")
		if err != nil {
			return err
		}
		if err = x.File(ctx, *in, learnRoot, keys); err != nil {
			return err
		}
	case *all:
		dirs, err := agent.WorkspaceSessionDirs()
		if err != nil {
			return err
		}
		for _, d := range dirs {
			keys, err := curation.WorkspaceKeys(learnRoot, filepath.Base(d))
			if err != nil {
				return err
			}
			if err = exportDir(ctx, x, d, learnRoot, keys); err != nil {
				return err
			}
		}
	default:
		hash, err := curation.WorkspaceHash(*root)
		if err != nil {
			return err
		}
		d, err := agent.SessionsDir(*root)
		if err != nil {
			return err
		}
		if err = exportDir(ctx, x, d, learnRoot, []string{hash}); err != nil {
			return err
		}
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = data.publish(); err != nil {
		return err
	}
	if err = json.NewEncoder(report.w).Encode(x.Stats()); err != nil {
		return err
	}
	return report.publish()
}

func exportDir(ctx context.Context, x *curation.Exporter, dir, learnRoot string, keys []string) error {
	st, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return errors.New("invalid workspace directory")
	}
	sessions, err := agent.ListSessions(dir)
	if err != nil {
		return err
	}
	// Modification times change after every append; session IDs are stable.
	slices.SortFunc(sessions, func(a, b agent.SavedSession) int { return strings.Compare(a.ID, b.ID) })
	for _, s := range sessions {
		if err := x.File(ctx, filepath.Join(dir, s.ID+".jsonl"), learnRoot, keys); err != nil {
			return err
		}
	}
	return nil
}

// Publish by hard link so an existing file (especially an input log or a
// symlink to one) can never be overwritten, even by a racing writer.
type privateOutput struct {
	w    io.Writer
	file *os.File
	path string
}

func newOutput(path string, fallback io.Writer) (*privateOutput, error) {
	if path == "" || path == "-" {
		return &privateOutput{w: fallback}, nil
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if _, err = os.Lstat(abs); !os.IsNotExist(err) {
		return nil, fmt.Errorf("output must be a new file")
	}
	dir := filepath.Dir(abs)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("expected output directory, not a symlink")
	}
	f, err := os.CreateTemp(dir, ".rsi-export-*")
	if err != nil {
		return nil, err
	}
	return &privateOutput{w: f, file: f, path: abs}, nil
}
func (o *privateOutput) close() {
	if o.file != nil {
		_ = o.file.Close()
		_ = os.Remove(o.file.Name())
	}
}
func (o *privateOutput) publish() error {
	if o.file == nil {
		return nil
	}
	if err := o.file.Sync(); err != nil {
		return err
	}
	if err := o.file.Close(); err != nil {
		return err
	}
	return os.Link(o.file.Name(), o.path)
}
