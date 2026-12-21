// Static preflight for editable hook code. No candidate is executed here.
package rsi

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const hookDir = "internal/harness/hooks"
const internalPath = "github.com/panzhenyu12/pagent/internal/"

func lintGo(file string, src []byte) []string {
	fs := token.NewFileSet()
	f, err := parser.ParseFile(fs, file, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return []string{fmt.Sprintf("%s: syntax: %v", file, err)}
	}
	var issues []string
	reject := func(n ast.Node, why string) {
		issues = append(issues, fmt.Sprintf("%s: %s", fs.Position(n.Pos()), why))
	}
	if f.Name.Name != "hooks" {
		reject(f, "unexpected package")
	}
	aliases := map[string]string{}
	for _, spec := range f.Imports {
		path, _ := strconv.Unquote(spec.Path.Value)
		name := filepath.Base(path)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		if name == "." || name == "_" {
			reject(spec, "dot or blank import")
			continue
		}
		switch path {
		case "strings", "strconv", "regexp", "sort", "slices", "maps", "context", "time", "encoding/json", "unicode/utf8", "fmt", "errors", "math", "bytes", "crypto/sha256", "encoding/hex", internalPath + "tool", internalPath + "provider":
			aliases[name] = path
		default:
			reject(spec, "forbidden import "+path)
		}
	}
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			if strings.HasPrefix(c.Text, "//go:") || strings.HasPrefix(c.Text, "// +build") {
				reject(c, "compiler directive")
			}
		}
	}
	for _, d := range f.Decls {
		switch decl := d.(type) {
		case *ast.GenDecl:
			if decl.Tok == token.VAR {
				reject(decl, "global variable")
			}
		case *ast.FuncDecl:
			if decl.Recv == nil && decl.Name.Name == "init" {
				reject(decl, "init function")
			}
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.GoStmt:
			reject(x, "goroutine")
		case *ast.SelectorExpr:
			id, ok := x.X.(*ast.Ident)
			if !ok {
				break
			}
			path, name := aliases[id.Name], x.Sel.Name
			switch path {
			case "time", "context":
				if name == "Sleep" {
					reject(x, "blocking sleep")
				}
				if name == "AfterFunc" {
					reject(x, "goroutine callback")
				}
			case "fmt":
				switch name {
				case "Print", "Printf", "Println", "Scan", "Scanf", "Scanln":
					reject(x, "process I/O")
				}
			case internalPath + "provider", internalPath + "tool":
				switch name {
				case "NormalizedUsage", "UsageWeights", "Role", "StopReason", "RiskLevel":
				default:
					reject(x, "type-only import")
				}
			}
		}
		return true
	})
	return issues
}

func editable(name string) bool {
	if name == "harness/config.json" || name == "harness/system_prompt.md" {
		return true
	}
	if strings.HasPrefix(name, "harness/skills/") && strings.HasSuffix(name, "/SKILL.md") && strings.Count(name, "/") == 3 {
		return true
	}
	return filepath.Dir(name) == hookDir && filepath.Ext(name) == ".go" && !strings.HasSuffix(name, "_test.go") && filepath.Base(name) != "contract.go"
}

// Compare the actual working tree (including staged deletions and new files)
// with a caller-supplied trusted parent. Rename detection must not hide deletions.
func changedFiles(root, base string) ([]string, error) {
	git := func(args ...string) ([]byte, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		return cmd.Output()
	}
	prefix, err := git("rev-parse", "--show-prefix")
	if err != nil || len(bytes.TrimSpace(prefix)) > 0 {
		return nil, fmt.Errorf("expected a repository root")
	}
	rev, err := git("rev-parse", "--verify", "--end-of-options", base+"^{commit}")
	if err != nil {
		return nil, fmt.Errorf("invalid trusted base: %w", err)
	}
	diff, err := git("diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--name-only", "-z", strings.TrimSpace(string(rev)), "--")
	if err != nil {
		return nil, err
	}
	added, err := git("ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	return strings.Split(string(append(diff, added...)), "\x00"), nil
}

// Lint always scans the editable hook sources. Supplying base additionally
// enforces the writable path boundary across the entire candidate worktree.
func Lint(root, base string) ([]string, error) {
	var problems []string
	dir := filepath.Join(root, hookDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || !strings.HasSuffix(name, ".go") {
			problems = append(problems, "unexpected hook entry "+name)
			continue
		}
		if name == "contract.go" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		problems = append(problems, lintGo(hookDir+"/"+name, data)...)
	}
	if base != "" {
		changed, err := changedFiles(root, base)
		if err != nil {
			return nil, err
		}
		for _, name := range changed {
			if name == "" {
				continue
			}
			if !editable(name) {
				problems = append(problems, "frozen path "+name)
				continue
			}
			fi, err := os.Lstat(filepath.Join(root, name))
			if err != nil && !os.IsNotExist(err) {
				return nil, err
			}
			if err == nil && !fi.Mode().IsRegular() {
				problems = append(problems, "not a regular file "+name)
			}
		}
	}
	sort.Strings(problems)
	return problems, nil
}
