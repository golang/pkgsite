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
	"slices"
	"strings"

	"golang.org/x/pkgsite/internal/godoc"
)

// aliasInfo records a top-level type alias declaration for expanding type
// names without retaining AST nodes.
type aliasInfo struct {
	exported   bool
	typeParams []syntaxType
	target     syntaxType
}

// An API contains the exported symbols for a package.
type API struct {
	packagePath     string
	packageDoc      string
	version         string
	symbols         *symbolSet
	aliases         map[string]aliasInfo  // all top-level type aliases, exported and unexported
	unexportedNamed map[string]*namedType // unexported defined types targeted by an exported alias
}

// isExportedNamed reports whether name is an exported, named type in a.
func (a *API) isExportedNamed(name string) bool {
	if a == nil || a.symbols == nil || !ast.IsExported(name) {
		return false
	}
	sym := a.symbols.symbols[name]
	if sym == nil {
		return false
	}
	_, ok := sym.stype.(*namedType)
	return ok
}

// namedTypeFor returns the *namedType for a top-level defined type (exported, or
// unexported when targeted by an exported alias), or nil if not found.
func (a *API) namedTypeFor(name string) *namedType {
	if a == nil {
		return nil
	}
	if a.symbols != nil {
		if sym := a.symbols.symbols[name]; sym != nil {
			if nt, ok := sym.stype.(*namedType); ok {
				return nt
			}
		}
	}
	return a.unexportedNamed[name]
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
// It does not mutate or retain the input AST nodes.
func NewAPI(packagePath, version string, files []*ast.File) (*API, error) {
	defs, err := newDefs(files)
	if err != nil {
		return nil, err
	}

	// Build a table of all top-level type aliases (exported and unexported) so
	// comparisons can expand aliases without AST nodes.
	aliases := map[string]aliasInfo{}
	for name, td := range defs.types {
		if td.spec.Assign.IsValid() {
			at := newAliasType(td.spec, td.imports, defs)
			aliases[name] = aliasInfo{
				exported:   td.spec.Name.IsExported(),
				typeParams: at.typeParams,
				target:     at.target,
			}
		}
	}
	// Cyclic aliases are invalid Go. Nothing below would loop forever on them
	// (resolveAliases is bounded and the defs lookups track visited names), but
	// the results would be meaningless, so report an error now rather than
	// silently producing them. This is also where the previous AST-based
	// substitution reported the same condition.
	if err := checkAliasCycles(aliases); err != nil {
		return nil, err
	}

	// Collect package doc comments and all top-level exported symbols from each file.
	syms := newSymbolSet()
	var docComments []string
	for i, file := range files {
		bctx := buildCtx{defs: defs, imports: defs.fileImports[i]}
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
						for j, name := range spec.Names {
							if name.IsExported() {
								var val ast.Expr
								if j < len(spec.Values) {
									val = spec.Values[j]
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
								syms.add(spec.Name.Name, doc, token.TYPE, newAliasType(spec, bctx.imports, defs))
							} else {
								syms.add(spec.Name.Name, doc, token.TYPE, newNamedType(spec, bctx.imports, defs))
							}
						}
					}
				}
			}
		}
	}

	api := &API{
		packagePath: packagePath,
		packageDoc:  strings.Join(docComments, "\n\n"),
		version:     version,
		symbols:     syms,
		aliases:     aliases,
	}

	// Retain *namedType definitions for any unexported local type targeted by an
	// exported alias so Changes can compare `type Old struct{...}` against
	// `type old struct{...}; type Old = old` without keeping AST pointers.
	for _, a := range aliases {
		if !a.exported {
			continue
		}
		u := resolveAliases(a.target, api)
		name, ok := localDefinedTarget(u, len(a.typeParams))
		if !ok || ast.IsExported(name) {
			continue
		}
		if td := defs.typeFor(name); td != nil && !td.spec.Assign.IsValid() {
			if api.unexportedNamed == nil {
				api.unexportedNamed = map[string]*namedType{}
			}
			if _, exists := api.unexportedNamed[name]; !exists {
				api.unexportedNamed[name] = newNamedType(td.spec, td.imports, defs)
			}
		}
	}

	return api, nil
}

// checkAliasCycles reports an error if any type alias in aliases references
// itself directly or indirectly (through other aliases). Defined (non-alias)
// types break cycles as in Go.
func checkAliasCycles(aliases map[string]aliasInfo) error {
	if len(aliases) == 0 {
		return nil
	}
	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)
	state := make(map[string]int, len(aliases))
	var visit func(name string) bool
	visit = func(name string) bool {
		switch state[name] {
		case visiting:
			return true
		case visited:
			return false
		}
		a, ok := aliases[name]
		if !ok {
			return false
		}
		state[name] = visiting
		hasCycle := false
		for _, tp := range a.typeParams {
			walkLocalNames(tp, func(localName string) {
				if hasCycle {
					return
				}
				if _, isAlias := aliases[localName]; isAlias && visit(localName) {
					hasCycle = true
				}
			})
		}
		walkLocalNames(a.target, func(localName string) {
			if hasCycle {
				return
			}
			if _, isAlias := aliases[localName]; isAlias && visit(localName) {
				hasCycle = true
			}
		})
		state[name] = visited
		return hasCycle
	}
	for name := range aliases {
		if state[name] == unvisited && visit(name) {
			return errors.New("alias cycle")
		}
	}
	return nil
}

// walkLocalNames calls fn for every local typeName appearing anywhere inside t.
// It is used by checkAliasCycles to find the aliases that an alias's target and
// type parameter constraints refer to.
func walkLocalNames(t syntaxType, fn func(string)) {
	if t == nil {
		return
	}
	switch x := t.(type) {
	case *typeName:
		if x.kind == nameLocal {
			fn(x.name)
		}
	case *pointerType:
		walkLocalNames(x.elem, fn)
	case *sliceType:
		walkLocalNames(x.elem, fn)
	case *arrayType:
		walkLocalNames(x.elem, fn)
	case *mapType:
		walkLocalNames(x.key, fn)
		walkLocalNames(x.elem, fn)
	case *chanType:
		walkLocalNames(x.elem, fn)
	case *ellipsisType:
		walkLocalNames(x.elem, fn)
	case *instanceType:
		walkLocalNames(x.base, fn)
		for _, a := range x.args {
			walkLocalNames(a, fn)
		}
	case *approxType:
		walkLocalNames(x.elem, fn)
	case *unionType:
		for _, tm := range x.terms {
			walkLocalNames(tm, fn)
		}
	case *funcType:
		for _, p := range x.typeParams {
			walkLocalNames(p, fn)
		}
		for _, p := range x.params {
			walkLocalNames(p, fn)
		}
		for _, r := range x.results {
			walkLocalNames(r, fn)
		}
	case *structType:
		for _, f := range x.fields {
			walkLocalNames(f.typ, fn)
		}
	case *interfaceType:
		for _, sig := range x.allMethods {
			walkLocalNames(sig, fn)
		}
		for _, e := range x.embeds {
			walkLocalNames(e, fn)
		}
	}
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

// Changes returns an iterator over the breaking, call-compatible, and exempt
// changes between two APIs (which should be two versions of the same package).
// The first value of each item is the name of the top-level exported symbol,
// or the dotted name of one of its fields or methods. If the entire package
// is exempt and there is at least one change, a single ("", ChangeExempt)
// item is yielded instead of the individual changes.
//
// Exemption status is taken from the old API only: the compatibility promise
// that matters is the one users saw in the version they depend on. A symbol
// first marked exempt in the new version is still reported as breaking, and
// one whose exemption was removed in the new version is still exempt.
func (old *API) Changes(newa *API) iter.Seq2[string, ChangeKind] {
	return func(yield func(string, ChangeKind) bool) {
		env := &changeEnv{old: old, new: newa}
		pkgExempt := old.PackageExemptReason() != ""
		seen := map[string]bool{}
		for name, kind := range old.symbols.changes(newa.symbols, env) {
			// There is at least one change. If the old package is exempt,
			// report that and stop.
			if pkgExempt {
				yield("", ChangeExempt)
				return
			}
			if seen[name] {
				continue
			}
			seen[name] = true
			if old.SymbolExemptReason(name) != "" || old.addedMethodExemptReason(name) != "" {
				kind = ChangeExempt
			}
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

	return a.memberDefinition(top, member, st)
}

func (a *API) memberDefinition(top, member string, st syntaxType) string {
	switch t := resolveAliases(st, a).(type) {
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
			return a.memberDefinition(top, member, t.underlying)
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
				return a.memberDefinition(top+"."+first, rest, fType)
			}
			if fType := t.selectableFields.stype(first); fType != nil {
				return a.memberDefinition(top+"."+first, rest, fType)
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
		// A method of an embedded interface defined in this package.
		if ft, ok := t.flatten(a).methods[member].(*funcType); ok {
			return fmt.Sprintf("%s.%s%s", top, member, ft.sigString())
		}

	case *aliasType:
		if t.target != nil {
			u := resolveAliases(t.target, a)
			if name, ok := localDefinedTarget(u, len(t.typeParams)); ok {
				if nt := a.namedTypeFor(name); nt != nil {
					return a.memberDefinition(top, member, nt)
				}
			}
			return a.memberDefinition(top, member, u)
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
	return a.memberDoc(sym.stype, member)
}

func (a *API) memberDoc(st syntaxType, member string) string {
	switch t := resolveAliases(st, a).(type) {
	case *namedType:
		if t.methods != nil {
			if m := t.methods.symbols[member]; m != nil {
				return m.doc
			}
		}
		if t.underlying != nil {
			return a.memberDoc(t.underlying, member)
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
		return a.memberDoc(f.stype, rest)
	case *interfaceType:
		if t.methods != nil {
			if m := t.methods.symbols[member]; m != nil {
				return m.doc
			}
		}
	case *aliasType:
		if t.target != nil {
			u := resolveAliases(t.target, a)
			if name, ok := localDefinedTarget(u, len(t.typeParams)); ok {
				if nt := a.namedTypeFor(name); nt != nil {
					return a.memberDoc(nt, member)
				}
			}
			return a.memberDoc(u, member)
		}
	}
	return ""
}

// typeDef is a top-level type declaration together with the import mapping
// (local identifier -> import path) of the file that declares it.
// The map is shared with other entries from the same file and must not be modified.
type typeDef struct {
	spec    *ast.TypeSpec
	imports map[string]string
}

// methodDef is an exported method declaration together with the import mapping
// (local identifier -> import path) of the file that declares it.
// The map is shared with other entries from the same file and must not be modified.
type methodDef struct {
	decl    *ast.FuncDecl
	imports map[string]string
}

// defs holds all the top-level type and method definitions in a package,
// alongside the import identifier -> import path map of their declaring file.
type defs struct {
	types       map[string]typeDef     // all top-level types by name
	methods     map[string][]methodDef // exported methods by resolved receiver type name
	fileImports []map[string]string    // import mapping of each file, in the order given to newDefs
}

func newDefs(files []*ast.File) (*defs, error) {
	d := &defs{
		types:       map[string]typeDef{},
		methods:     map[string][]methodDef{},
		fileImports: make([]map[string]string, len(files)),
	}
	// First pass: collect all top-level type declarations before scanning
	// methods, so a method declared on a local type alias can be attached to its
	// target defined type regardless of file order. Each entry keeps its declaring
	// file's import mapping (local identifier -> import path) so cross-file
	// lookups (aliases, embedded structs, and methods declared in another file)
	// resolve qualified type names against the file where they were written.
	for i, file := range files {
		imports := fileImports(file)
		d.fileImports[i] = imports
		for _, decl := range file.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				spec := spec.(*ast.TypeSpec)
				d.types[spec.Name.Name] = typeDef{spec: spec, imports: imports}
			}
		}
	}
	// Second pass: collect exported methods keyed by their resolved base type.
	for i, file := range files {
		imports := d.fileImports[i]
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || !fn.Name.IsExported() {
				continue
			}
			if len(fn.Recv.List) == 0 {
				return nil, fmt.Errorf("bad receiver: %+v", fn.Recv)
			}
			name, hasSel := baseTypeName(fn.Recv.List[0].Type)
			if name == "" || hasSel {
				return nil, fmt.Errorf("bad receiver: %+v", fn.Recv)
			}
			target := d.resolveAliasName(name)
			d.methods[target] = append(d.methods[target], methodDef{decl: fn, imports: imports})
		}
	}
	return d, nil
}

// resolveAliasName follows local non-pointer type aliases starting at name and
// returns the terminal local type name (stopping at pointers, cross-package
// aliases, or a cycle). The seen map only guards against infinite loops in
// malformed inputs before checkAliasCycles performs full cycle detection across
// all aliases (including those with no methods or compound types).
func (d *defs) resolveAliasName(name string) string {
	seen := map[string]bool{}
	cur := name
	for !seen[cur] {
		seen[cur] = true
		td, ok := d.types[cur]
		if !ok || !td.spec.Assign.IsValid() {
			return cur
		}
		expr := ast.Unparen(td.spec.Type)
		switch t := expr.(type) {
		case *ast.IndexExpr:
			expr = ast.Unparen(t.X)
		case *ast.IndexListExpr:
			expr = ast.Unparen(t.X)
		}
		id, ok := expr.(*ast.Ident)
		if !ok {
			return cur
		}
		cur = id.Name
	}
	return cur
}

// embeddedStruct resolves a local embedded field name (following local type
// aliases, including pointer aliases) to its underlying *ast.StructType and
// declaring file's imports, or (nil, nil) if it does not refer to a local struct.
func (d *defs) embeddedStruct(name string) (*ast.StructType, map[string]string) {
	if d == nil {
		return nil, nil
	}
	seen := map[string]bool{}
	cur := name
	for !seen[cur] {
		seen[cur] = true
		td, ok := d.types[cur]
		if !ok {
			return nil, nil
		}
		expr := ast.Unparen(td.spec.Type)
		if st, ok := expr.(*ast.StructType); ok {
			return st, td.imports
		}
		if !td.spec.Assign.IsValid() {
			return nil, nil
		}
		next, hasSel := baseTypeName(expr)
		if next == "" || hasSel {
			return nil, nil
		}
		cur = next
	}
	return nil, nil
}

// typeFor returns the typeDef for the type with the given name, or nil if none.
func (d *defs) typeFor(name string) *typeDef {
	if d == nil {
		return nil
	}
	td, ok := d.types[name]
	if !ok {
		return nil
	}
	return &td
}

// methodsFor returns the exported method declarations for the type with the given name,
// or nil if there are none.
func (d *defs) methodsFor(name string) []methodDef {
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

// exprString formats a non-type expression, such as the length expression in an
// array type like [p.N]T or [p.S.N]int, substituting file-local import
// identifiers with their import paths wherever they appear at the head of a
// selector expression.
func exprString(expr ast.Expr, imports map[string]string) string {
	switch e := expr.(type) {
	case nil:
		return "?"
	case *ast.Ellipsis:
		if e.Elt == nil {
			return "..."
		}
		return "..." + exprString(e.Elt, imports)
	case *ast.ParenExpr:
		return "(" + exprString(e.X, imports) + ")"
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		if id, ok := e.X.(*ast.Ident); ok {
			if p, ok := imports[id.Name]; ok {
				return p + "." + e.Sel.Name
			}
		}
		return exprString(e.X, imports) + "." + e.Sel.Name
	case *ast.UnaryExpr:
		return e.Op.String() + exprString(e.X, imports)
	case *ast.BinaryExpr:
		return exprString(e.X, imports) + " " + e.Op.String() + " " + exprString(e.Y, imports)
	case *ast.CallExpr:
		args := make([]string, len(e.Args))
		for i, a := range e.Args {
			args[i] = exprString(a, imports)
		}
		return exprString(e.Fun, imports) + "(" + strings.Join(args, ", ") + ")"
	case *ast.IndexExpr:
		return exprString(e.X, imports) + "[" + exprString(e.Index, imports) + "]"
	case *ast.IndexListExpr:
		indices := make([]string, len(e.Indices))
		for i, idx := range e.Indices {
			indices[i] = exprString(idx, imports)
		}
		return exprString(e.X, imports) + "[" + strings.Join(indices, ", ") + "]"
	case *ast.KeyValueExpr:
		return exprString(e.Key, imports) + ": " + exprString(e.Value, imports)
	case *ast.CompositeLit:
		if e.Type != nil {
			elts := make([]string, len(e.Elts))
			for i, el := range e.Elts {
				elts[i] = exprString(el, imports)
			}
			return exprString(e.Type, imports) + "{" + strings.Join(elts, ", ") + "}"
		}
		return nodeString(e)
	default:
		return nodeString(e)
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
