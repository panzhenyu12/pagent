package rsi

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"slices"
	"strings"
)

// The reserved memory and subcall components are unavailable until a later milestone.
func components() []string {
	return []string{"prompt", "config", "skill", "control_flow", "output_plumbing", "context_mgmt", "client_tool"}
}

type Changes struct {
	Components []string `json:"components"`
	Added      []string `json:"added_hooks,omitempty"`
	Base       string   `json:"base,omitempty"`
	Head       string   `json:"head,omitempty"`
}

func (c Changes) Novel(history []Entry) bool {
	for _, hook := range c.Added {
		tried := slices.ContainsFunc(history, func(e Entry) bool {
			return !e.Diagnostic && !e.Decision.Comparison.Invalid && slices.Contains(e.Changes.Added, hook)
		})
		if !tried {
			return true
		}
	}
	return false
}

func component(method string) string {
	switch method {
	case "BeforeModelCall", "BeforeComplete":
		return "control_flow"
	case "BeforeCompact":
		return "context_mgmt"
	case "PostProcessToolOutput":
		return "output_plumbing"
	case "RegisterExtraTools":
		return "client_tool"
	}
	return ""
}

func uniquePush(list []string, name string) []string {
	if name != "" && !slices.Contains(list, name) {
		return append(list, name)
	}
	return list
}

type hookSource struct {
	factory string
	methods map[string]map[string]string
	active  map[string]bool
}

func meaningful(d *ast.FuncDecl) bool {
	found := false
	ast.Inspect(d.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ReturnStmt:
			if len(x.Results) != 1 {
				return true
			}
			switch v := x.Results[0].(type) {
			case *ast.CompositeLit:
				for _, field := range v.Elts {
					if pair, ok := field.(*ast.KeyValueExpr); ok {
						field = pair.Value
					}
					if lit, ok := field.(*ast.BasicLit); ok && (lit.Value == "\"\"" || lit.Value == "0" || lit.Value == "``") {
						continue
					}
					found = true
				}
			case *ast.BasicLit:
				found = found || v.Value != "\"\""
			case *ast.CallExpr:
				found = true
			}
		case *ast.CallExpr:
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Register" {
				found = true
			}
		}
		return !found
	})
	return found
}

func typeName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.UnaryExpr:
		return typeName(x.X)
	case *ast.CompositeLit:
		return typeName(x.Type)
	case *ast.StarExpr:
		return typeName(x.X)
	case *ast.Ident:
		return x.Name
	}
	return ""
}

// Only direct constructor returns and concrete methods are eligible for a
// structural bonus. Comments, helpers, unused receivers and renames don't count.
func (h *hookSource) parse(name string, data []byte) error {
	fs := token.NewFileSet()
	f, err := parser.ParseFile(fs, name, data, 0)
	if err != nil {
		return err
	}
	for _, decl := range f.Decls {
		d, ok := decl.(*ast.FuncDecl)
		if !ok || d.Body == nil {
			continue
		}
		if d.Name.Name == "NewPipeline" && d.Recv == nil && len(d.Body.List) == 1 {
			if ret, ok := d.Body.List[0].(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
				h.factory = typeName(ret.Results[0])
			}
		}
		if d.Recv == nil || component(d.Name.Name) == "" {
			continue
		}
		receiver := typeName(d.Recv.List[0].Type)
		if h.active == nil {
			h.active = map[string]bool{}
		}
		h.active[receiver+"."+d.Name.Name] = meaningful(d)
		if h.methods == nil {
			h.methods = map[string]map[string]string{}
		}
		if h.methods[receiver] == nil {
			h.methods[receiver] = map[string]string{}
		}
		var buf bytes.Buffer
		if err := format.Node(&buf, fs, d.Body); err != nil {
			return err
		}
		h.methods[receiver][d.Name.Name] = buf.String()
	}
	return nil
}

func (c *Changes) tagHooks(old, new hookSource) {
	for _, m := range []string{"BeforeModelCall", "BeforeComplete", "BeforeCompact", "PostProcessToolOutput", "RegisterExtraTools"} {
		a, b := old.methods[old.factory][m], new.methods[new.factory][m]
		if a == b {
			continue
		}
		c.Components = uniquePush(c.Components, component(m))
		if a == "" && old.factory != "" && new.active[new.factory+"."+m] {
			c.Added = append(c.Added, m)
		}
	}
}

func (c *Changes) tagPath(name string) error {
	if !editable(name) {
		return fmt.Errorf("frozen path %s", name)
	}
	switch {
	case name == "harness/system_prompt.md":
		c.Components = uniquePush(c.Components, "prompt")
	case name == "harness/config.json":
		c.Components = uniquePush(c.Components, "config")
	case strings.HasPrefix(name, "harness/skills/"):
		c.Components = uniquePush(c.Components, "skill")
	}
	return nil
}
