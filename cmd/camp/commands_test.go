package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Commands camp suggests are written `camp open x`, which review.Rich
// shows in bold. This finds ones without the backticks in message strings
// (help text and flag descriptions are cobra's, and styled by help.go).
func TestSuggestedCommandsAreMarked(t *testing.T) {
	var verbs []string
	for _, c := range newRoot().Commands() {
		if !strings.HasPrefix(c.Name(), "_") {
			verbs = append(verbs, c.Name())
		}
	}
	bare := regexp.MustCompile("(^|[^`\\w-])camp (" + strings.Join(verbs, "|") + `)\b`)
	for _, dir := range []string{".", "../../internal/flow", "../../internal/host/project"} {
		filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(f, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.KeyValueExpr:
					if k, ok := n.Key.(*ast.Ident); ok && (k.Name == "Long" || k.Name == "Short" || k.Name == "Example") {
						return false
					}
				case *ast.AssignStmt:
					if s, ok := n.Lhs[0].(*ast.SelectorExpr); ok && (s.Sel.Name == "Long" || s.Sel.Name == "Short") {
						return false
					}
				case *ast.CallExpr:
					if s, ok := n.Fun.(*ast.SelectorExpr); ok && strings.HasSuffix(s.Sel.Name, "Var") {
						return false // a flag's description
					}
				case *ast.BasicLit:
					if n.Kind != token.STRING || strings.HasPrefix(n.Value, "`") { // raw: scripts and files
						return true
					}
					if s, _ := strconv.Unquote(n.Value); bare.MatchString(s) {
						t.Errorf("%s: %q: put the command in backticks", fset.Position(n.Pos()), s)
					}
				}
				return true
			})
			return nil
		})
	}
}
