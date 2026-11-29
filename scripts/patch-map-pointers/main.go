// Command patch-map-pointers keeps the map properties of the generated models as plain maps.
//
// openapi-generator 7.22 generated a map property, and its accessors, with the map itself, which a
// nil value already leaves out of the request:
//
//	NamespaceOverrides map[string]string `json:"namespace_overrides,omitempty"`
//	func (o *X) GetNamespaceOverridesOk() (map[string]string, bool)
//
// Later releases generate a pointer to the map instead, with no change in the spec:
//
//   - an optional property is a *map[string]string, GetXOk returns the pointer and SetX stores &v.
//     SetX(nil) then stores a pointer to a nil map, which the request writes as null instead of
//     leaving the property out;
//   - GetXOk of a required property returns &o.X.
//
// That changes the public Go API of every map property, and the pointer adds no state a map lacks:
// nil leaves the property out, and an empty map sends {}. After this patch the fields and their
// accessors use the map again, as 7.22 wrote them. A field is optional when its JSON tag has
// omitempty, which is how the generator writes optional fields.
//
// The patch locates declarations and expressions with go/ast, replaces only their source spans,
// and is idempotent: a patched file has no pointer to a map property left.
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
	"reflect"
	"sort"
	"strconv"
	"strings"
)

type edit struct {
	start, end int
	text       string
}

type source struct {
	fset  *token.FileSet
	src   []byte
	edits []edit
}

func (s *source) offset(pos token.Pos) int { return s.fset.Position(pos).Offset }

func (s *source) text(n ast.Node) string { return string(s.src[s.offset(n.Pos()):s.offset(n.End())]) }

// unwrap replaces the source of outer with the source of inner, such as *T with T.
func (s *source) unwrap(outer, inner ast.Node) {
	s.edits = append(s.edits, edit{s.offset(outer.Pos()), s.offset(outer.End()), s.text(inner)})
}

func optional(field *ast.Field) bool {
	if field.Tag == nil {
		return false
	}
	raw, err := strconv.Unquote(field.Tag.Value)
	if err != nil {
		return false
	}
	tag, ok := reflect.StructTag(raw).Lookup("json")
	if !ok {
		return false
	}
	_, options, _ := strings.Cut(tag, ",")
	for _, option := range strings.Split(options, ",") {
		if option == "omitempty" {
			return true
		}
	}
	return false
}

// mapPointer returns the map type when expr is *map[K]V.
func mapPointer(expr ast.Expr) (*ast.StarExpr, *ast.MapType, bool) {
	star, ok := expr.(*ast.StarExpr)
	if !ok {
		return nil, nil, false
	}
	mapType, ok := star.X.(*ast.MapType)
	return star, mapType, ok
}

// mapProperty is a struct field that holds a map.
type mapProperty struct {
	mapType *ast.MapType
	// pointer is set for an optional property declared as a pointer to the map.
	pointer bool
}

// mapProperties returns, for each struct type of the file, its fields that hold a map, and records
// the edits of the optional ones declared as a pointer to a map.
func (s *source) mapProperties(tree *ast.File) map[string]map[string]mapProperty {
	types := map[string]map[string]mapProperty{}
	for _, decl := range tree.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, spec := range gen.Specs {
			typeSpec := spec.(*ast.TypeSpec)
			structType, ok := typeSpec.Type.(*ast.StructType)
			if !ok {
				continue
			}
			for _, field := range structType.Fields.List {
				if len(field.Names) != 1 {
					continue
				}
				var property mapProperty
				if star, mapType, isPointer := mapPointer(field.Type); isPointer {
					if !optional(field) {
						continue
					}
					property = mapProperty{mapType, true}
					s.unwrap(star, mapType)
				} else if mapType, isMap := field.Type.(*ast.MapType); isMap {
					property = mapProperty{mapType, false}
				} else {
					continue
				}
				if types[typeSpec.Name.Name] == nil {
					types[typeSpec.Name.Name] = map[string]mapProperty{}
				}
				types[typeSpec.Name.Name][field.Names[0].Name] = property
			}
		}
	}
	return types
}

func receiver(fn *ast.FuncDecl) (typeName, name string, ok bool) {
	if fn.Recv == nil || len(fn.Recv.List) != 1 || len(fn.Recv.List[0].Names) != 1 {
		return "", "", false
	}
	expr := fn.Recv.List[0].Type
	if star, isStar := expr.(*ast.StarExpr); isStar {
		expr = star.X
	}
	ident, isIdent := expr.(*ast.Ident)
	if !isIdent {
		return "", "", false
	}
	return ident.Name, fn.Recv.List[0].Names[0].Name, true
}

// field returns the property when expr is recv.Field and Field is one of properties.
func field(expr ast.Expr, recv string, properties map[string]mapProperty) (mapProperty, bool) {
	selector, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return mapProperty{}, false
	}
	ident, ok := selector.X.(*ast.Ident)
	if !ok || ident.Name != recv {
		return mapProperty{}, false
	}
	property, known := properties[selector.Sel.Name]
	return property, known
}

// patchOk makes GetXOk return the map, and the empty map when the property is not set, as 7.22 did.
func (s *source) patchOk(fn *ast.FuncDecl, recv string, properties map[string]mapProperty) {
	name, ok := strings.CutPrefix(fn.Name.Name, "Get")
	if !ok || !strings.HasSuffix(name, "Ok") {
		return
	}
	property, known := properties[strings.TrimSuffix(name, "Ok")]
	if !known || fn.Type.Results == nil || len(fn.Type.Results.List) != 2 {
		return
	}
	star, _, isPointer := mapPointer(fn.Type.Results.List[0].Type)
	if !isPointer {
		return
	}
	s.unwrap(star, star.X)
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		ret, isReturn := n.(*ast.ReturnStmt)
		if !isReturn || len(ret.Results) != 2 {
			return true
		}
		switch value := ret.Results[0].(type) {
		case *ast.Ident:
			if value.Name == "nil" {
				s.edits = append(s.edits, edit{s.offset(value.Pos()), s.offset(value.End()),
					s.text(property.mapType) + "{}"})
			}
		case *ast.UnaryExpr:
			// &o.X of a required property.
			if _, isField := field(value.X, recv, properties); isField && value.Op == token.AND {
				s.unwrap(value, value.X)
			}
		}
		return true
	})
}

// patchPointers makes the accessors of an optional property read and store the map itself.
func (s *source) patchPointers(fn *ast.FuncDecl, recv string, properties map[string]mapProperty) {
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.StarExpr:
			// *o.X reads the map.
			if property, ok := field(node.X, recv, properties); ok && property.pointer {
				s.unwrap(node, node.X)
				return false
			}
		case *ast.AssignStmt:
			// o.X = &v stores the map.
			if len(node.Lhs) != 1 || len(node.Rhs) != 1 {
				return true
			}
			if property, ok := field(node.Lhs[0], recv, properties); !ok || !property.pointer {
				return true
			}
			if unary, ok := node.Rhs[0].(*ast.UnaryExpr); ok && unary.Op == token.AND {
				s.unwrap(unary, unary.X)
			}
		}
		return true
	})
}

// patchSource returns src with the map properties declared and accessed as maps.
func patchSource(path string, src []byte) ([]byte, bool, error) {
	fset := token.NewFileSet()
	tree, err := parser.ParseFile(fset, path, src, parser.ParseComments)
	if err != nil {
		return nil, false, err
	}
	s := &source{fset: fset, src: src}
	types := s.mapProperties(tree)
	for _, decl := range tree.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		typeName, recv, ok := receiver(fn)
		if !ok || types[typeName] == nil {
			continue
		}
		s.patchOk(fn, recv, types[typeName])
		s.patchPointers(fn, recv, types[typeName])
	}
	if len(s.edits) == 0 {
		return src, false, nil
	}
	sort.Slice(s.edits, func(i, j int) bool { return s.edits[i].start > s.edits[j].start })
	output := append([]byte{}, src...)
	for _, e := range s.edits {
		output = append(output[:e.start:e.start], append([]byte(e.text), output[e.end:]...)...)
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
