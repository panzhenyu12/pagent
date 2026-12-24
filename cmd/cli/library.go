package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/panzhenyu12/pagent/internal/learn"
	"github.com/panzhenyu12/pagent/internal/skill"
)

// Library administration is local and never starts a provider, tools or a session.
func manageSkills(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("pagent skills", flag.ContinueOnError)
	flags.SetOutput(out)
	root := flags.String("root", ".", "workspace directory")
	dir := flags.String("learn-dir", strings.TrimSpace(os.Getenv("PAGENT_LEARN_DIR")), "personal library root")
	projects := flags.String("skills", "skills", "project Skill directories, comma separated (empty to disable)")
	apply := flags.Bool("apply", false, "confirm the management operation")
	flags.Usage = func() {
		fmt.Fprintln(out, "pagent skills [-root DIR] [-learn-dir DIR] [-skills DIRS] [-apply] list | updates | link NAME | share NAME | unshare NAME | import NAME")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	base, cases, err := learn.DefaultDirs(*dir)
	if err != nil {
		return err
	}
	private, cases, err := scopedLibrary(base, cases, *root, "workspace")
	if err != nil {
		return err
	}
	op := flags.Arg(0)
	if op == "" {
		op = "list"
	}
	switch op {
	case "list", "updates", "link":
		if op == "link" && flags.NArg() != 2 || op != "link" && flags.NArg() > 1 {
			return fmt.Errorf("expected list, updates or link NAME")
		}
		visible, err := discoverAllSkills(*root, *projects, private)
		if err != nil {
			return err
		}
		if op == "link" {
			s, ok := skill.NewCatalog(visible).Get(flags.Arg(1))
			if !ok {
				return fmt.Errorf("unknown Skill %q", flags.Arg(1))
			}
			text, err := learn.LinkProject(private, cases, s, *apply)
			if err == nil {
				fmt.Fprintln(out, text)
			}
			return err
		}
		for _, s := range visible {
			info, err := learn.InspectSkill(s)
			if err != nil {
				return err
			}
			if op == "updates" && !info.Update {
				continue
			}
			fmt.Fprintf(out, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", s.Scope, s.Name, info.Version, info.Kind, info.Source, info.Status, s.Description)
		}
		return nil
	}
	if flags.NArg() != 2 {
		return fmt.Errorf("expected share NAME, unshare NAME or import NAME")
	}
	message, err := learn.ManageLibrary(private, cases, flags.Arg(0), flags.Arg(1), *apply)
	if message != "" {
		fmt.Fprintln(out, message)
	}
	return err
}

func discoverAllSkills(rootDir, skillsFlag, learnSkillsDir string) ([]skill.Skill, error) {
	var groups [][]skill.Skill
	add := func(scope string, dirs ...string) error {
		items, err := skill.Discover(rootDir, dirs...)
		if err != nil {
			return err
		}
		for i := range items {
			items[i].Scope = scope
		}
		groups = append(groups, items)
		return nil
	}
	if learnSkillsDir != "" {
		shared := learn.SharedDir(learnSkillsDir)
		scope := "workspace"
		if shared == "" {
			scope = "legacy"
		}
		if err := add(scope, learnSkillsDir); err != nil {
			return nil, err
		}
		if shared != "" {
			if err := add("shared", shared); err != nil {
				return nil, err
			}
		}
	}
	var dirs []string
	for _, d := range strings.Split(skillsFlag, ",") {
		if d = strings.TrimSpace(d); d != "" {
			dirs = append(dirs, d)
		}
	}
	if len(dirs) > 0 {
		if err := add("project", dirs...); err != nil {
			return nil, err
		}
	}
	return learn.SortedUniqueSkills(groups...), nil
}

func previewTarget(root string, p *learn.Proposal) string {
	dest, _ := p.Destination(root, "")
	path := filepath.Join(dest, p.SkillName, "SKILL.md")
	if dest != root {
		return "[SHARED · all workspaces] " + path
	}
	return path
}

func skillLabel(s skill.Skill) string {
	info, err := learn.InspectSkill(s)
	if err != nil {
		return s.Location() + " · " + err.Error()
	}
	label := s.Scope + " · " + info.Kind + " · " + info.Version
	if info.Source != s.Scope {
		label += " · " + info.Source
	}
	if info.Status != "" {
		label += " · " + info.Status
	}
	return label
}
