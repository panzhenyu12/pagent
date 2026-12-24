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
	apply := flags.Bool("apply", false, "confirm the visibility or import operation")
	flags.Usage = func() {
		fmt.Fprintln(out, "pagent skills [-root DIR] [-learn-dir DIR] [-apply] list | share NAME | unshare NAME | import NAME")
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
	if flags.NArg() == 0 || flags.Arg(0) == "list" && flags.NArg() == 1 {
		visible, err := discoverAllSkills(*root, "", private)
		if err != nil {
			return err
		}
		for _, s := range visible {
			version, err := learn.LibraryVersion(s)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "%s\t%s\t%s\t%s\n", s.Scope, s.Name, version, s.Description)
		}
		return nil
	}
	if flags.NArg() != 2 {
		return fmt.Errorf("expected list, share NAME, unshare NAME or import NAME")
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
