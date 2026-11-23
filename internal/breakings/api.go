// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package breakings finds the API of a package: the set of exported
// symbols and their types.
package breakings

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/printer"
	"go/token"
	"iter"
	"reflect"
	"slices"
	"strings"

	"golang.org/x/pkgsite/internal/godoc"
	"golang.org/x/tools/go/ast/astutil"
)

// An API contains the exported symbols for a package.
type API struct {
	packagePath string
	packageDoc  string
	version     string
	symbols     *symbolSet
}

// NewAPIFromPackage constructs an API from a [godoc.Package].
func NewAPIFromPackage(packagePath, version string, pkg *godoc.Package) (*API, error) {
	pfiles := slices.Clone(pkg.Files)
	slices.SortFunc(pfiles, func(a, b *godoc.File) int {
		return cmp.Compare(a.Name, b.Name)
	})
	var files []*ast.File
	for _, f := range pfiles {
		if !strings.HasSuffix(f.Name, "_test.go") {
			files = append(files, f.AST)
		}
	}
	return NewAPI(packagePath, version, files)
}

// NewAPI constructs an API from the AST of a package.
func NewAPI(packagePath, version string, files []*ast.File) (*API, error) {
	files = cloneFiles(files)
	defs, err := newDefs(files)
	if err != nil {
		return nil, err
	}
	syms := newSymbolSet()
	var docComments []string
	for _, file := range files {
		bctx := buildCtx{defs: defs}
		if text := cleanDoc(file.Doc); text != "" {
			docComments = append(docComments, text)
		}
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				// Exported functions only.
				if decl.Recv != nil || !decl.Name.IsExported() {
					continue
				}
				syms.add(decl.Name.Name, cleanDoc(decl.Doc), token.FUNC, newFuncType(decl.Type, bctx))
			case *ast.GenDecl:
				switch decl.Tok {
				case token.CONST, token.VAR:
					for _, spec := range decl.Specs {
						spec := spec.(*ast.ValueSpec)
						doc := symbolDoc(decl.Doc, spec.Doc)
						for i, name := range spec.Names {
							if name.IsExported() {
								var val ast.Expr
								if i < len(spec.Values) {
									val = spec.Values[i]
								}
								syms.add(name.Name, doc, decl.Tok, newValueSpecType(decl.Tok, spec.Type, val, bctx))
							}
						}
					}
				case token.TYPE:
					// Top-level named type or alias.
					for _, spec := range decl.Specs {
						spec := spec.(*ast.TypeSpec)
						if spec.Name.IsExported() {
							doc := symbolDoc(decl.Doc, spec.Doc)
							if spec.Assign.IsValid() {
								syms.add(spec.Name.Name, doc, token.TYPE, newAliasType(spec, defs))
							} else {
								syms.add(spec.Name.Name, doc, token.TYPE, newNamedType(spec, defs))
							}
						}
					}
				}
			}
		}
	}
	return &API{
		packagePath: packagePath,
		packageDoc:  strings.Join(docComments, "\n\n"),
		version:     version,
		symbols:     syms,
	}, nil
}

// newValueSpecType determines the syntaxType for a const or var spec.
// If there is an explicit type, this is easy. If not, we have to do some work.
//
// Constants can only be a handful of types, but untyped constants behave specially,
// so record them as untypedType because any change from typed to untyped or vice versa
// is breaking.
//
// Variables can be assigned many values without a type. Don't try to figure them all out, just
// do common ones.
func newValueSpecType(tok token.Token, typ, value ast.Expr, bctx buildCtx) syntaxType {
	if typ != nil {
		return newType(typ, bctx)
	}
	if value == nil {
		return &unknownType{text: "?"}
	}
	// Strip outer parentheses and simple unary operators (+x, -x, !true, !false)
	// so signed numeric literals and negated booleans infer the same type as the
	// underlying literal.
	val := ast.Unparen(value)
	if u, ok := val.(*ast.UnaryExpr); ok {
		switch u.Op {
		case token.ADD, token.SUB:
			val = ast.Unparen(u.X)
		case token.NOT:
			if id, ok := ast.Unparen(u.X).(*ast.Ident); ok && (id.Name == "true" || id.Name == "false") {
				val = id
			}
		}
	}
	switch tok {
	case token.CONST:
		// Unannotated constants initialized from literals are untyped, which affects
		// assignability. Use BasicLit's token kind for numeric/rune/string literals.
		if lit, ok := val.(*ast.BasicLit); ok {
			return &untypedType{kind: strings.ToLower(lit.Kind.String())}
		}
		// In go/ast, true and false are predeclared identifiers rather than BasicLits.
		if id, ok := val.(*ast.Ident); ok && (id.Name == "true" || id.Name == "false") {
			return &untypedType{kind: "bool"}
		}
	case token.VAR:
		// Variables assigned untyped literals take the literal's default type in the
		// universe block (not any package-local shadowing declaration).
		switch val := val.(type) {
		case *ast.BasicLit:
			switch val.Kind {
			case token.INT:
				return &typeName{kind: nameUniverse, name: "int"}
			case token.FLOAT:
				return &typeName{kind: nameUniverse, name: "float64"}
			case token.IMAG:
				return &typeName{kind: nameUniverse, name: "complex128"}
			case token.CHAR:
				return &typeName{kind: nameUniverse, name: "int32"}
			case token.STRING:
				return &typeName{kind: nameUniverse, name: "string"}
			}
		case *ast.Ident:
			if val.Name == "true" || val.Name == "false" {
				return &typeName{kind: nameUniverse, name: "bool"}
			}
		case *ast.CompositeLit:
			if val.Type != nil {
				return newType(val.Type, bctx)
			}
		case *ast.FuncLit:
			return newFuncType(val.Type, bctx)
		}
	}
	return &unknownType{text: "?"}
}

// Changes returns an iterator over the breaking and call-compatible changes between
// two APIs (which should be two versions of the same package). The first value of
// each item is the name of the top-level exported symbol, or the dotted name of
// one of its fields or methods.
func (old *API) Changes(newa *API) iter.Seq2[string, ChangeKind] {
	return func(yield func(string, ChangeKind) bool) {
		seen := map[string]bool{}
		for name, kind := range old.symbols.changes(newa.symbols) {
			if seen[name] {
				continue
			}
			seen[name] = true
			if !yield(name, kind) {
				return
			}
		}
	}
}

// Definition returns a string representing the definition of the symbol,
// or the empty string if the symbol is not defined in the API.
// The symbol name may be a top-level symbol (e.g. "Foo") or a member
// (e.g. "MyStruct.Field" or "MyType.Method").
func (a *API) Definition(name string) string {
	top, member, hasMember := strings.Cut(name, ".")
	sym := a.symbols.symbols[top]
	if sym == nil || sym.stype == nil {
		return ""
	}
	st := sym.stype
	if !hasMember {
		switch sym.kind {
		case token.FUNC:
			if ft, ok := st.(*funcType); ok {
				return fmt.Sprintf("func %s%s", top, ft.sigString())
			}
			return fmt.Sprintf("func %s %s", top, st.String())
		case token.VAR:
			return fmt.Sprintf("var %s %s", top, st.String())
		case token.CONST:
			return fmt.Sprintf("const %s %s", top, st.String())
		case token.TYPE:
			if alias, ok := st.(*aliasType); ok {
				tp := ""
				if len(alias.typeParams) > 0 {
					tp = "[" + joinTypeStrings(alias.typeParams, ", ") + "]"
				}
				return fmt.Sprintf("type %s%s = %s", top, tp, alias.target.String())
			}
			if named, ok := st.(*namedType); ok {
				tp := ""
				if len(named.typeParams) > 0 {
					tp = "[" + joinTypeStrings(named.typeParams, ", ") + "]"
				}
				if named.underlying != nil {
					return fmt.Sprintf("type %s%s %s", top, tp, named.underlying.String())
				}
			}
			return fmt.Sprintf("type %s %s", top, st.String())
		default:
			return st.String()
		}
	}

	return memberDefinition(top, member, st)
}

func memberDefinition(top, member string, st syntaxType) string {
	switch t := st.(type) {
	case *namedType:
		if mType := t.methods.stype(member); mType != nil {
			recv := top
			if !t.valueMethodNames[member] {
				recv = "*" + top
			}
			if ft, ok := mType.(*funcType); ok {
				return fmt.Sprintf("func (%s) %s%s", recv, member, ft.sigString())
			}
			return fmt.Sprintf("func (%s) %s %s", recv, member, mType.String())
		}
		if t.underlying != nil {
			return memberDefinition(top, member, t.underlying)
		}

	case *structType:
		if fType := t.topLevelFields.stype(member); fType != nil {
			return fmt.Sprintf("%s.%s %s", top, member, fType.String())
		}
		if fType := t.selectableFields.stype(member); fType != nil {
			return fmt.Sprintf("%s.%s %s (promoted)", top, member, fType.String())
		}
		if first, rest, ok := strings.Cut(member, "."); ok {
			if fType := t.topLevelFields.stype(first); fType != nil {
				return memberDefinition(top+"."+first, rest, fType)
			}
			if fType := t.selectableFields.stype(first); fType != nil {
				return memberDefinition(top+"."+first, rest, fType)
			}
		}

	case *interfaceType:
		if mType := t.methods.stype(member); mType != nil {
			if ft, ok := mType.(*funcType); ok {
				return fmt.Sprintf("%s.%s%s", top, member, ft.sigString())
			}
			return fmt.Sprintf("%s.%s %s", top, member, mType.String())
		}
		if member == t.unexportedMethod {
			return fmt.Sprintf("%s.%s(...)", top, member)
		}

	case *aliasType:
		if t.target != nil {
			return memberDefinition(top, member, t.target)
		}
	}
	return ""
}

// Doc returns the documentation comment for the named symbol (e.g. "Foo",
// "MyStruct.Field", "MyType.Method"), or the package documentation when name
// is empty. It returns "" if the symbol is not found or has no documentation.
func (a *API) Doc(name string) string {
	if a == nil {
		return ""
	}
	if name == "" {
		return a.packageDoc
	}
	if a.symbols == nil {
		return ""
	}
	top, member, hasMember := strings.Cut(name, ".")
	sym := a.symbols.symbols[top]
	if sym == nil {
		return ""
	}
	if !hasMember {
		return sym.doc
	}
	if sym.stype == nil {
		return ""
	}
	return memberDoc(sym.stype, member)
}

func memberDoc(st syntaxType, member string) string {
	switch t := st.(type) {
	case *namedType:
		if t.methods != nil {
			if m := t.methods.symbols[member]; m != nil {
				return m.doc
			}
		}
		if t.underlying != nil {
			return memberDoc(t.underlying, member)
		}
	case *structType:
		if t.selectableFields == nil {
			return ""
		}
		first, rest, ok := strings.Cut(member, ".")
		f := t.selectableFields.symbols[first]
		if f == nil {
			return ""
		}
		if !ok {
			return f.doc
		}
		return memberDoc(f.stype, rest)
	case *interfaceType:
		if t.methods != nil {
			if m := t.methods.symbols[member]; m != nil {
				return m.doc
			}
		}
	case *aliasType:
		if t.target != nil {
			return memberDoc(t.target, member)
		}
	}
	return ""
}

// defs holds all the top-level type and method definitions in a package.
type defs struct {
	types   map[string]*ast.TypeSpec   // all top-level types by name
	methods map[string][]*ast.FuncDecl // exported methods by type name
}

func newDefs(files []*ast.File) (*defs, error) {
	aliases := map[string]ast.Expr{
		"byte": &ast.Ident{Name: "uint8"},
		"rune": &ast.Ident{Name: "int32"},
		"any":  &ast.InterfaceType{Methods: &ast.FieldList{}},
	}
	for _, file := range files {
		for _, decl := range file.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				spec := spec.(*ast.TypeSpec)
				if spec.Assign.IsValid() {
					aliases[spec.Name.Name] = spec.Type
				} else {
					delete(aliases, spec.Name.Name)
				}
			}
		}
	}

	if err := substituteAliases(files, aliases); err != nil {
		return nil, err
	}

	defs := &defs{
		types:   map[string]*ast.TypeSpec{},
		methods: map[string][]*ast.FuncDecl{},
	}
	for _, file := range files {
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				// We only want exported methods.
				if decl.Recv != nil && decl.Name.IsExported() {
					name, _ := baseTypeName(decl.Recv.List[0].Type)
					if name == "" {
						return nil, fmt.Errorf("bad receiver: %+v", decl.Recv)
					}
					defs.methods[name] = append(defs.methods[name], decl)
				}
			case *ast.GenDecl:
				if decl.Tok != token.TYPE {
					continue
				}
				for _, spec := range decl.Specs {
					spec := spec.(*ast.TypeSpec)
					defs.types[spec.Name.Name] = spec
				}
			}
		}
	}
	return defs, nil
}

func cloneFiles(files []*ast.File) []*ast.File {
	res := make([]*ast.File, len(files))
	for i, f := range files {
		res[i] = cloneNode(f)
	}
	return res
}

func substituteAliases(files []*ast.File, aliases map[string]ast.Expr) error {
	if len(aliases) == 0 {
		return nil
	}
	// The alias dependency graph is a DAG (cycles are illegal in Go), so the
	// maximum chain length is len(aliases). Each pass resolves at least one level
	// of alias indirection, so at most len(aliases) passes are needed to resolve
	// all aliases, plus one pass to detect that no further changes occurred.
	// The bound also guarantees termination in case of malformed code with cycles.
	for range len(aliases) + 1 {
		changed := false
		for _, file := range files {
			astutil.Apply(file, func(c *astutil.Cursor) bool {
				// Don't substitute identifiers that declare a name (such as the alias
				// itself or function/variable/field names) or selector fields.
				if isDeclarationOrSelectorName(c) {
					return true
				}
				if id, ok := c.Node().(*ast.Ident); ok {
					if target, ok := aliases[id.Name]; ok {
						c.Replace(cloneNode(target))
						changed = true
						return false
					}
				}
				return true
			}, nil)
		}
		if !changed {
			return nil
		}
	}
	return errors.New("substituteAliases: alias cycle")
}

// isDeclarationOrSelectorName reports whether c points to an identifier that
// declares a name (such as a type, function, variable, field, parameter,
// import, package, or label) or is part of a selector expression (such as
// pkg.Type), and therefore should not be replaced during alias substitution.
func isDeclarationOrSelectorName(c *astutil.Cursor) bool {
	switch c.Parent().(type) {
	case *ast.TypeSpec:
		return c.Name() == "Name"
	case *ast.FuncDecl:
		return c.Name() == "Name"
	case *ast.ValueSpec:
		return c.Name() == "Names"
	case *ast.Field:
		return c.Name() == "Names"
	case *ast.SelectorExpr:
		return true
	case *ast.ImportSpec:
		return c.Name() == "Name"
	case *ast.File:
		return c.Name() == "Name"
	case *ast.BranchStmt, *ast.LabeledStmt:
		return c.Name() == "Label"
	}
	return false
}

// typeFor returns the TypeSpec for the type with the given name,
// or nil if there is none.
func (d *defs) typeFor(name string) *ast.TypeSpec {
	if d == nil {
		return nil
	}
	return d.types[name]
}

// methodsFor returns the exported method declarations for the type with the given name,
// or nil if there are none.
func (d *defs) methodsFor(name string) []*ast.FuncDecl {
	if d == nil {
		return nil
	}
	return d.methods[name]
}

// baseTypeName returns the base type name of an expression (e.g. an embedded field or receiver).
// It returns the empty string if there is no base name.
// It also reports whether there was a selector expression.
func baseTypeName(typeExpr ast.Expr) (string, bool) {
	for {
		switch t := typeExpr.(type) {
		case *ast.ParenExpr:
			typeExpr = t.X
		case *ast.StarExpr:
			typeExpr = t.X
		case *ast.IndexExpr:
			typeExpr = t.X
		case *ast.IndexListExpr:
			typeExpr = t.X
		case *ast.SelectorExpr:
			return t.Sel.Name, true
		case *ast.Ident:
			return t.Name, false
		default:
			return "", false
		}
	}
}

// nodeString returns a string for node.
func nodeString(node ast.Node) string {
	var buf bytes.Buffer
	if err := printer.Fprint(&buf, token.NewFileSet(), node); err != nil {
		return fmt.Sprintf("<ERROR:%s>", err)
	}
	return buf.String()
}

// cloneNode returns a deep copy of a Node.
// It omits pointers to ast.{Scope,Object} variables.
// Copied from golang.org/x/tools/internal/astutil.CloneNode.
func cloneNode[T ast.Node](n T) T {
	var clone func(x reflect.Value) reflect.Value
	set := func(dst, src reflect.Value) {
		src = clone(src)
		if src.IsValid() {
			dst.Set(src)
		}
	}
	clone = func(x reflect.Value) reflect.Value {
		switch x.Kind() {
		case reflect.Pointer:
			if x.IsNil() {
				return x
			}
			// Skip fields of types potentially involved in cycles.
			switch x.Interface().(type) {
			//lint:ignore SA1019 ast.Object and ast.Scope are deprecated
			case *ast.Object, *ast.Scope:
				return reflect.Zero(x.Type())
			}
			y := reflect.New(x.Type().Elem())
			set(y.Elem(), x.Elem())
			return y

		case reflect.Struct:
			y := reflect.New(x.Type()).Elem()
			for i := 0; i < x.Type().NumField(); i++ {
				set(y.Field(i), x.Field(i))
			}
			return y

		case reflect.Slice:
			if x.IsNil() {
				return x
			}
			y := reflect.MakeSlice(x.Type(), x.Len(), x.Cap())
			for i := 0; i < x.Len(); i++ {
				set(y.Index(i), x.Index(i))
			}
			return y

		case reflect.Interface:
			y := reflect.New(x.Type()).Elem()
			set(y, x.Elem())
			return y

		case reflect.Array, reflect.Chan, reflect.Func, reflect.Map, reflect.UnsafePointer:
			panic(x) // unreachable in AST

		default:
			return x // bool, string, number
		}
	}
	return clone(reflect.ValueOf(n)).Interface().(T)
}
