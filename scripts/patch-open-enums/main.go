// Command patch-open-enums keeps the generated models from rejecting enum values a newer server
// adds.
//
// From openapi-generator 7.26, a model with string enum properties validates them before it
// decodes, in a validateStringEnumValues method:
//
//	if raw := fields.Status; raw != nil {
//		...
//		if value != "scheduled" && value != "running" && value != "completed" {
//			return fmt.Errorf("invalid value %q for property %s", value, "status")
//		}
//	}
//
// One value added to TaskStatus after this client was generated then fails the whole response, and
// enumUnknownDefaultCase, which the enum types still honor, never sees it. After this patch, a
// property that allows several values is no longer checked there: its enum type decodes an unknown
// value and keeps it as received (see patch-openapi-permissive-decode.sh).
//
// A property that allows a single value keeps its check. It is a literal tag, such as the type of
// an ActivityTask, and a value other than the literal means the payload is another variant: that
// check is what lets the generated union decoders tell variants apart.
//
// The patch locates the methods with go/ast, removes only the source spans of the checks, and is
// idempotent: a patched method has no multi-value check left.
package main

import (
	"flag"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
)

const method = "validateStringEnumValues"

type span struct{ start, end int }

// allowedValues counts the `value != "literal"` comparisons under n: how many values a check
// allows.
func allowedValues(n ast.Node) int {
	count := 0
	ast.Inspect(n, func(node ast.Node) bool {
		binary, ok := node.(*ast.BinaryExpr)
		if !ok || binary.Op != token.NEQ {
			return true
		}
		ident, ok := binary.X.(*ast.Ident)
		if !ok || ident.Name != "value" {
			return true
		}
		if literal, ok := binary.Y.(*ast.BasicLit); ok && literal.Kind == token.STRING {
			count++
		}
		return true
	})
	return count
}

// isPropertyCheck matches `if raw := fields.F; raw != nil { ... }`.
func isPropertyCheck(stmt ast.Stmt) (*ast.IfStmt, bool) {
	ifStmt, ok := stmt.(*ast.IfStmt)
	if !ok || ifStmt.Else != nil {
		return nil, false
	}
	init, ok := ifStmt.Init.(*ast.AssignStmt)
	if !ok || init.Tok != token.DEFINE || len(init.Lhs) != 1 || len(init.Rhs) != 1 {
		return nil, false
	}
	if lhs, ok := init.Lhs[0].(*ast.Ident); !ok || lhs.Name != "raw" {
		return nil, false
	}
	selector, ok := init.Rhs[0].(*ast.SelectorExpr)
	if !ok {
		return nil, false
	}
	if fields, ok := selector.X.(*ast.Ident); !ok || fields.Name != "fields" {
		return nil, false
	}
	return ifStmt, true
}

// patchSource returns src without the checks of the properties that allow several values.
func patchSource(path string, src []byte) ([]byte, bool, error) {
	fset := token.NewFileSet()
	tree, err := parser.ParseFile(fset, path, src, parser.ParseComments)
	if err != nil {
		return nil, false, err
	}
	var removals []span
	for _, decl := range tree.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != method || fn.Recv == nil || fn.Body == nil {
			continue
		}
		for _, stmt := range fn.Body.List {
			check, ok := isPropertyCheck(stmt)
			if !ok || allowedValues(check.Body) < 2 {
				continue
			}
			removals = append(removals, span{fset.Position(stmt.Pos()).Offset, fset.Position(stmt.End()).Offset})
		}
	}
	if len(removals) == 0 {
		return src, false, nil
	}
	sort.Slice(removals, func(i, j int) bool { return removals[i].start > removals[j].start })
	output := append([]byte{}, src...)
	for _, r := range removals {
		output = append(output[:r.start:r.start], output[r.end:]...)
	}
	output, err = format.Source(output)
	if err != nil {
		return nil, false, fmt.Errorf("%s: %w", path, err)
	}
	return output, true, nil
}

func patchFile(path string) error {
	src, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	output, changed, err := patchSource(path, src)
	if err != nil || !changed {
		return err
	}
	return os.WriteFile(path, output, 0644)
}

func main() {
	dir := flag.String("dir", "", "generated openapi package directory")
	flag.Parse()
	if *dir == "" {
		flag.Usage()
		os.Exit(2)
	}
	models, err := filepath.Glob(filepath.Join(*dir, "model_*.go"))
	if err == nil {
		for _, model := range models {
			if err = patchFile(model); err != nil {
				break
			}
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
