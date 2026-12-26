package service

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"strings"
	"testing"
)

// aside are the functions that reach the open project without [enter], and why an agent
// reads nothing there that has to be masked.
var aside = map[string]string{
	"enter":     "it is the way in",
	"use":       "it is what enter goes through",
	"Follow":    "it records the call, whose answer comes from an operation",
	"Hold":      "it refuses an agent",
	"Release":   "it refuses an agent",
	"Route":     "for the proxy",
	"Report":    "for the proxy",
	"Rebuild":   "it answers with a number",
	"Watch":     "it tells the name of the project",
	"Projects":  "it lists the names of the projects",
	"Open":      "it answers with the name of the project",
	"Stop":      "it answers nothing",
	"Recording": "for the daemon, which logs it",
}

// An operation that takes the project another way than by enter works, and answers with
// the secrets in clear: nothing else would tell.
func TestOperationsEnter(t *testing.T) {
	packages, err := parser.ParseDir(token.NewFileSet(), ".", func(f fs.FileInfo) bool { return !strings.HasSuffix(f.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, file := range packages["service"].Files {
		for _, declared := range file.Decls {
			function, ok := declared.(*ast.FuncDecl)
			if !ok || function.Body == nil || !hasService(function) {
				continue
			}
			ast.Inspect(function.Body, func(n ast.Node) bool {
				selected, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if of, ok := selected.X.(*ast.Ident); ok && of.Name == "s" && (selected.Sel.Name == "use" || selected.Sel.Name == "project") {
					found[function.Name.Name] = true
				}
				return true
			})
		}
	}
	for name := range found {
		if aside[name] == "" {
			t.Errorf("%s reaches the project without enter: an agent would read secrets. Use enter, or say above why not", name)
		}
	}
	for name := range aside {
		if !found[name] {
			t.Errorf("%s does not reach the project any more: take it out of the list", name)
		}
	}
}

// hasService reports whether "s" is a [Service] in a function.
func hasService(function *ast.FuncDecl) bool {
	lists := []*ast.FieldList{function.Recv, function.Type.Params}
	for _, list := range lists {
		if list == nil {
			continue
		}
		for _, field := range list.List {
			pointer, ok := field.Type.(*ast.StarExpr)
			if !ok {
				continue
			}
			if of, ok := pointer.X.(*ast.Ident); ok && of.Name == "Service" && len(field.Names) == 1 && field.Names[0].Name == "s" {
				return true
			}
		}
	}
	return false
}
