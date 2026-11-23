// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This file contains syntax-only representations of types.

package breakings

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	"iter"
	"slices"
	"strconv"
	"strings"
)

// ChangeKind is the kind of change between two API elements.
type ChangeKind int

const (
	ChangeOther          ChangeKind = iota // no change or compatible change
	ChangeCallCompatible                   // technically a breaking change, but calls will compile
	ChangeBreaking
)

func (c ChangeKind) String() string {
	switch c {
	case ChangeOther:
		return "other"
	case ChangeCallCompatible:
		return "call-compatible"
	case ChangeBreaking:
		return "breaking"
	default:
		return fmt.Sprintf("ChangeKind(%d)", c)
	}
}

// buildCtx holds the context needed when turning an ast.Expr into a syntaxType.
type buildCtx struct {
	defs       *defs
	typeParams map[string]int // in-scope type parameter name -> index (#N)
}

func (c buildCtx) withTypeParams(tpm map[string]int) buildCtx {
	c.typeParams = tpm
	return c
}

// syntaxType is a Go type extracted from syntax.
type syntaxType interface {
	// changes returns an iterator over all breaking and call-compatible changes
	// between the receiver, which is the older version, and the argument. Each change's
	// first value is a struct field or interface method. For other types, there
	// is only one result, with first value "".
	changes(newType syntaxType) iter.Seq2[string, ChangeKind]
	// equal reports whether the receiver and other are identical Go types.
	equal(other syntaxType) bool
	String() string
}

// universeTypes is the set of Go's predeclared type names in the universe block.
var universeTypes = map[string]bool{
	"any":        true,
	"bool":       true,
	"byte":       true,
	"comparable": true,
	"complex64":  true,
	"complex128": true,
	"error":      true,
	"float32":    true,
	"float64":    true,
	"int":        true,
	"int8":       true,
	"int16":      true,
	"int32":      true,
	"int64":      true,
	"rune":       true,
	"string":     true,
	"uint":       true,
	"uint8":      true,
	"uint16":     true,
	"uint32":     true,
	"uint64":     true,
	"uintptr":    true,
}

func isUniverseType(name string) bool {
	return universeTypes[name]
}

// newType constructs a syntaxType from an ast.Expr.
func newType(e ast.Expr, bctx buildCtx) syntaxType {
	if e == nil {
		return &unknownType{text: "?"}
	}
	switch e := ast.Unparen(e).(type) {
	case *ast.Ident:
		if idx, ok := bctx.typeParams[e.Name]; ok {
			return &typeParamType{index: idx}
		}
		if isUniverseType(e.Name) && bctx.defs.typeFor(e.Name) == nil {
			return &typeName{kind: nameUniverse, name: e.Name}
		}
		return &typeName{kind: nameLocal, name: e.Name}
	case *ast.SelectorExpr:
		if id, ok := ast.Unparen(e.X).(*ast.Ident); ok {
			return &typeName{kind: nameExternal, pkg: id.Name, name: e.Sel.Name}
		}
		return &unknownType{text: nodeString(e)}
	case *ast.StarExpr:
		return &pointerType{elem: newType(e.X, bctx)}
	case *ast.ArrayType:
		if e.Len == nil {
			return &sliceType{elem: newType(e.Elt, bctx)}
		}
		lenStr := nodeString(ast.Unparen(e.Len))
		if el, ok := ast.Unparen(e.Len).(*ast.Ellipsis); ok && el.Elt == nil {
			lenStr = "..."
		}
		return &arrayType{length: lenStr, elem: newType(e.Elt, bctx)}
	case *ast.MapType:
		return &mapType{key: newType(e.Key, bctx), elem: newType(e.Value, bctx)}
	case *ast.ChanType:
		return &chanType{dir: e.Dir, elem: newType(e.Value, bctx)}
	case *ast.Ellipsis:
		if e.Elt == nil {
			return &ellipsisType{}
		}
		return &ellipsisType{elem: newType(e.Elt, bctx)}
	case *ast.IndexExpr:
		return &instanceType{base: newType(e.X, bctx), args: []syntaxType{newType(e.Index, bctx)}}
	case *ast.IndexListExpr:
		args := make([]syntaxType, len(e.Indices))
		for i, idx := range e.Indices {
			args[i] = newType(idx, bctx)
		}
		return &instanceType{base: newType(e.X, bctx), args: args}
	case *ast.UnaryExpr:
		if e.Op == token.TILDE {
			return &approxType{elem: newType(e.X, bctx)}
		}
		return &unknownType{text: nodeString(e)}
	case *ast.BinaryExpr:
		if e.Op == token.OR {
			var terms []syntaxType
			appendUnionTerms(e, bctx, &terms)
			return &unionType{terms: terms}
		}
		return &unknownType{text: nodeString(e)}
	case *ast.FuncType:
		return newFuncType(e, bctx)
	case *ast.InterfaceType:
		return newInterfaceType(e, bctx)
	case *ast.StructType:
		return newStructType(e, bctx)
	default:
		return &unknownType{text: nodeString(e)}
	}
}

func appendUnionTerms(e ast.Expr, bctx buildCtx, terms *[]syntaxType) {
	if bin, ok := ast.Unparen(e).(*ast.BinaryExpr); ok && bin.Op == token.OR {
		appendUnionTerms(bin.X, bctx, terms)
		appendUnionTerms(bin.Y, bctx, terms)
		return
	}
	*terms = append(*terms, newType(e, bctx))
}

func joinTypeStrings(ts []syntaxType, sep string) string {
	parts := make([]string, len(ts))
	for i, t := range ts {
		parts[i] = t.String()
	}
	return strings.Join(parts, sep)
}

// equalChanges reports a single breaking change at "" if oldT and newT are not equal.
func equalChanges(oldT, newT syntaxType) iter.Seq2[string, ChangeKind] {
	return func(yield func(string, ChangeKind) bool) {
		if !typesEqual(oldT, newT) {
			yield("", ChangeBreaking)
		}
	}
}

// typesEqual reports whether oldT and newT are identical types. An unknownType
// on either side is treated as equal to anything, since we cannot tell whether
// it changed and prefer to miss a breaking change rather than report a false one.
func typesEqual(oldT, newT syntaxType) bool {
	if oldT == nil || newT == nil {
		return oldT == newT
	}
	if isUnknown(oldT) || isUnknown(newT) {
		return true
	}
	return oldT.equal(newT)
}

// isUnknown reports whether t is an unknownType.
func isUnknown(t syntaxType) bool {
	_, ok := t.(*unknownType)
	return ok
}

// typeChanges returns the changes from oldT to newT. If either is an
// unknownType there are no changes; see typesEqual.
func typeChanges(oldT, newT syntaxType) iter.Seq2[string, ChangeKind] {
	if isUnknown(oldT) || isUnknown(newT) {
		return func(func(string, ChangeKind) bool) {}
	}
	return oldT.changes(newT)
}

// typesSliceEqual reports whether a and b have the same length and pairwise equal elements.
func typesSliceEqual(a, b []syntaxType) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !typesEqual(a[i], b[i]) {
			return false
		}
	}
	return true
}

// nameKind distinguishes the scope of a typeName.
type nameKind uint8

const (
	nameLocal    nameKind = iota // unqualified type declared in (or assumed local to) this package
	nameExternal                 // qualified type from an imported package
	nameUniverse                 // predeclared type in the Go universe block (int, string, byte, rune, any, ...)
)

// typeName is a type written by name in a type expression (e.g. int, Foo, pkg.T).
// Unlike namedType (a top-level `type T U` declaration with methods), typeName
// represents an occurrence of a type name inside another declaration or type.
type typeName struct {
	kind nameKind
	pkg  string // package identifier when kind == nameExternal
	name string
}

func (r *typeName) equal(other syntaxType) bool {
	o, ok := other.(*typeName)
	if !ok {
		return false
	}
	return r.kind == o.kind && r.pkg == o.pkg && r.name == o.name
}

func (r *typeName) changes(newType syntaxType) iter.Seq2[string, ChangeKind] {
	return equalChanges(r, newType)
}

func (r *typeName) String() string {
	if r == nil {
		return ""
	}
	if r.kind == nameExternal {
		return r.pkg + "." + r.name
	}
	return r.name
}

// typeParamType is a normalized reference to a generic type parameter (#0, #1, ...).
type typeParamType struct {
	index int
}

func (t *typeParamType) equal(other syntaxType) bool {
	o, ok := other.(*typeParamType)
	return ok && t.index == o.index
}

func (t *typeParamType) changes(newType syntaxType) iter.Seq2[string, ChangeKind] {
	return equalChanges(t, newType)
}

func (t *typeParamType) String() string {
	return fmt.Sprintf("#%d", t.index)
}

// untypedType is the type of an untyped constant literal (e.g. "untyped int").
type untypedType struct {
	kind string
}

func (u *untypedType) equal(other syntaxType) bool {
	o, ok := other.(*untypedType)
	return ok && u.kind == o.kind
}

func (u *untypedType) changes(newType syntaxType) iter.Seq2[string, ChangeKind] {
	return equalChanges(u, newType)
}

func (u *untypedType) String() string {
	return "untyped " + u.kind
}

// unknownType is a placeholder for an expression whose type we cannot determine
// from syntax alone, such as a const or var initialized from another package
// (var V = other.V), or an omitted initializer. It compares equal to every type
// (see typesEqual), so a declaration whose type we cannot infer is never reported
// as a breaking change.
type unknownType struct {
	text string
}

func (u *unknownType) equal(other syntaxType) bool {
	return true
}

func (u *unknownType) changes(newType syntaxType) iter.Seq2[string, ChangeKind] {
	return equalChanges(u, newType)
}

func (u *unknownType) String() string {
	if u == nil {
		return ""
	}
	return u.text
}

// pointerType represents *elem.
type pointerType struct {
	elem syntaxType
}

func (p *pointerType) equal(other syntaxType) bool {
	o, ok := other.(*pointerType)
	return ok && typesEqual(p.elem, o.elem)
}

func (p *pointerType) changes(newType syntaxType) iter.Seq2[string, ChangeKind] {
	return equalChanges(p, newType)
}

func (p *pointerType) String() string {
	return "*" + p.elem.String()
}

// sliceType represents []elem.
type sliceType struct {
	elem syntaxType
}

func (s *sliceType) equal(other syntaxType) bool {
	o, ok := other.(*sliceType)
	return ok && typesEqual(s.elem, o.elem)
}

func (s *sliceType) changes(newType syntaxType) iter.Seq2[string, ChangeKind] {
	return equalChanges(s, newType)
}

func (s *sliceType) String() string {
	return "[]" + s.elem.String()
}

// arrayType represents [length]elem (including [...]elem in composite literals).
type arrayType struct {
	length string
	elem   syntaxType
}

func (a *arrayType) equal(other syntaxType) bool {
	o, ok := other.(*arrayType)
	return ok && a.length == o.length && typesEqual(a.elem, o.elem)
}

func (a *arrayType) changes(newType syntaxType) iter.Seq2[string, ChangeKind] {
	return equalChanges(a, newType)
}

func (a *arrayType) String() string {
	return "[" + a.length + "]" + a.elem.String()
}

// mapType represents map[key]elem.
type mapType struct {
	key  syntaxType
	elem syntaxType
}

func (m *mapType) equal(other syntaxType) bool {
	o, ok := other.(*mapType)
	return ok && typesEqual(m.key, o.key) && typesEqual(m.elem, o.elem)
}

func (m *mapType) changes(newType syntaxType) iter.Seq2[string, ChangeKind] {
	return equalChanges(m, newType)
}

func (m *mapType) String() string {
	return "map[" + m.key.String() + "]" + m.elem.String()
}

// chanType represents a channel type (chan elem, <-chan elem, or chan<- elem).
// Technically dropping a direction on a channel can be compatible, but that's
// rare enough that we treat any change as breaking.
type chanType struct {
	dir  ast.ChanDir
	elem syntaxType
}

func (c *chanType) equal(other syntaxType) bool {
	o, ok := other.(*chanType)
	return ok && c.dir == o.dir && typesEqual(c.elem, o.elem)
}

func (c *chanType) changes(newType syntaxType) iter.Seq2[string, ChangeKind] {
	return equalChanges(c, newType)
}

func (c *chanType) String() string {
	switch c.dir {
	case ast.RECV:
		return "<-chan " + c.elem.String()
	case ast.SEND:
		return "chan<- " + c.elem.String()
	default:
		if inner, ok := c.elem.(*chanType); ok && inner.dir == ast.RECV {
			return "chan (" + c.elem.String() + ")"
		}
		return "chan " + c.elem.String()
	}
}

// ellipsisType represents a variadic parameter type (...elem) or bare "...".
type ellipsisType struct {
	elem syntaxType // nil only for bare "..."
}

func (e *ellipsisType) equal(other syntaxType) bool {
	o, ok := other.(*ellipsisType)
	return ok && typesEqual(e.elem, o.elem)
}

func (e *ellipsisType) changes(newType syntaxType) iter.Seq2[string, ChangeKind] {
	return equalChanges(e, newType)
}

func (e *ellipsisType) String() string {
	if e.elem == nil {
		return "..."
	}
	return "..." + e.elem.String()
}

// instanceType represents an instantiated generic type base[args...].
type instanceType struct {
	base syntaxType
	args []syntaxType
}

func (inst *instanceType) equal(other syntaxType) bool {
	o, ok := other.(*instanceType)
	return ok && typesEqual(inst.base, o.base) && typesSliceEqual(inst.args, o.args)
}

func (inst *instanceType) changes(newType syntaxType) iter.Seq2[string, ChangeKind] {
	return equalChanges(inst, newType)
}

func (inst *instanceType) String() string {
	return inst.base.String() + "[" + joinTypeStrings(inst.args, ", ") + "]"
}

// approxType represents an approximation constraint term ~elem.
type approxType struct {
	elem syntaxType
}

func (a *approxType) equal(other syntaxType) bool {
	o, ok := other.(*approxType)
	return ok && typesEqual(a.elem, o.elem)
}

func (a *approxType) changes(newType syntaxType) iter.Seq2[string, ChangeKind] {
	return equalChanges(a, newType)
}

func (a *approxType) String() string {
	return "~" + a.elem.String()
}

// unionType represents a type-set union t1 | t2 | ... in a type constraint.
type unionType struct {
	terms []syntaxType
}

func (u *unionType) equal(other syntaxType) bool {
	o, ok := other.(*unionType)
	if !ok {
		return false
	}
	return typeSetsEqual(u.terms, o.terms)
}

func (u *unionType) changes(newType syntaxType) iter.Seq2[string, ChangeKind] {
	return equalChanges(u, newType)
}

func (u *unionType) String() string {
	return joinTypeStrings(u.terms, " | ")
}

// typeSetsEqual reports whether its arguments, considered as sets, are equal.
func typeSetsEqual(a, b []syntaxType) bool {
	for _, x := range a {
		if !slices.ContainsFunc(b, func(y syntaxType) bool { return typesEqual(x, y) }) {
			return false
		}
	}
	for _, y := range b {
		if !slices.ContainsFunc(a, func(x syntaxType) bool { return typesEqual(x, y) }) {
			return false
		}
	}
	return true
}

// funcType is the type of a function.
type funcType struct {
	typeParams []syntaxType
	params     []syntaxType
	results    []syntaxType
	variadic   bool // shorthand for the last param being *ellipsisType
}

// newFuncType constructs a funcType from an ast.FuncType.
func newFuncType(ft *ast.FuncType, bctx buildCtx) *funcType {
	var variadic bool
	if params := ft.Params; params != nil && len(params.List) > 0 {
		last := params.List[len(params.List)-1]
		_, variadic = ast.Unparen(last.Type).(*ast.Ellipsis)
	}
	inner := bctx
	if ft.TypeParams != nil && len(ft.TypeParams.List) > 0 {
		inner = bctx.withTypeParams(typeParamMap(ft.TypeParams))
	}
	return &funcType{
		typeParams: fieldListTypes(ft.TypeParams, inner),
		params:     fieldListTypes(ft.Params, inner),
		results:    fieldListTypes(ft.Results, inner),
		variadic:   variadic,
	}
}

// fieldListTypes returns the syntaxTypes of a field list, expanding grouped names
// (e.g. "x, y, z T" becomes [T, T, T]).
func fieldListTypes(fl *ast.FieldList, bctx buildCtx) []syntaxType {
	if fl == nil {
		return nil
	}
	var res []syntaxType
	for _, f := range fl.List {
		n := max(1, len(f.Names))
		t := newType(f.Type, bctx)
		for range n {
			res = append(res, t)
		}
	}
	return res
}

// equal reports whether f and other have equal typeParams, params, and results.
func (f *funcType) equal(other syntaxType) bool {
	o, ok := other.(*funcType)
	if !ok {
		return false
	}
	// We don't need to check variadic here. That is just a convenience for changes.
	// All the param information is in params (the last param is *ellipsisType).
	return typesSliceEqual(f.typeParams, o.typeParams) &&
		typesSliceEqual(f.params, o.params) &&
		typesSliceEqual(f.results, o.results)
}

// changes returns all breaking and call-compatible changes between old and new.
func (old *funcType) changes(newType syntaxType) iter.Seq2[string, ChangeKind] {
	return func(yield func(string, ChangeKind) bool) {
		newf, ok := newType.(*funcType)
		if !ok {
			yield("", ChangeBreaking)
			return
		}
		if old.equal(newf) {
			return
		}
		// There are many kinds of call-compatible changes, but just look for
		// adding a variadic argument. That's the most common.
		if !old.variadic && newf.variadic &&
			typesSliceEqual(old.typeParams, newf.typeParams) &&
			typesSliceEqual(old.results, newf.results) &&
			len(newf.params) == len(old.params)+1 &&
			typesSliceEqual(old.params, newf.params[:len(old.params)]) {
			yield("", ChangeCallCompatible)
			return
		}
		// Any other difference in a function signature is a breaking change.
		yield("", ChangeBreaking)
	}
}

func (f *funcType) sigString() string {
	if f == nil {
		return ""
	}
	var buf strings.Builder
	if len(f.typeParams) > 0 {
		buf.WriteString("[" + joinTypeStrings(f.typeParams, ", ") + "]")
	}
	buf.WriteString("(" + joinTypeStrings(f.params, ", ") + ")")
	if len(f.results) == 1 {
		buf.WriteString(" ")
		buf.WriteString(f.results[0].String())
	} else if len(f.results) > 1 {
		buf.WriteString(" (" + joinTypeStrings(f.results, ", ") + ")")
	}
	return buf.String()
}

func (f *funcType) String() string {
	return "func" + f.sigString()
}

// A symbol is a type, function, const, var, method or field in a Go program.
type symbol struct {
	name  string
	doc   string      // the symbol's doc comment
	kind  token.Token // CONST, VAR, FUNC, TYPE, or ILLEGAL for fields and methods
	stype syntaxType
}

// symbolSet is a set of symbols.
type symbolSet struct {
	symbols map[string]*symbol
}

func newSymbolSet() *symbolSet {
	return &symbolSet{symbols: make(map[string]*symbol)}
}

func (s *symbolSet) add(name, doc string, kind token.Token, stype syntaxType) {
	s.symbols[name] = &symbol{name: name, doc: doc, kind: kind, stype: stype}
}

func (s *symbolSet) stype(name string) syntaxType {
	if s == nil || s.symbols[name] == nil {
		return nil
	}
	return s.symbols[name].stype
}

// symbolDoc returns the documentation from a declaration and its spec.
// It concatenates the docstrings of both declDoc and specDoc and separates them
// by a newline. All other newlines are replaced with spaces.
func symbolDoc(declDoc, specDoc *ast.CommentGroup) string {
	declText := cleanDoc(declDoc)
	specText := cleanDoc(specDoc)
	if declText == "" {
		return specText
	}
	if specText == "" || specText == declText {
		return declText
	}
	return declText + "\n" + specText
}

// cleanDoc cleans a CommentGroup's documentation string by trimming whitespace
// and replacing newlines with spaces.
func cleanDoc(cg *ast.CommentGroup) string {
	return strings.TrimSpace(strings.ReplaceAll(cg.Text(), "\n", " "))
}

// changes returns an iterator of breaking changes from old to new.
// It assumes that all the symbols in both sets are exported.
func (old *symbolSet) changes(newSet *symbolSet) iter.Seq2[string, ChangeKind] {
	return func(yield func(string, ChangeKind) bool) {
		for name, oldSym := range old.symbols {
			newSym, ok := newSet.symbols[name]
			if !ok {
				// It's a breaking change to remove a symbol.
				if !yield(name, ChangeBreaking) {
					return
				}
			} else if oldSym.kind != newSym.kind && !(oldSym.kind == token.FUNC && newSym.kind == token.VAR) {
				// With one exception, a change between kinds (var to const, func to type, etc.)
				// is a breaking change.
				// It's okay to change a function to a variable of the same type.
				// (If there is a type mismatch, we'll catch it below.)
				// The reverse (variable to function) is breaking because there
				// might be assignments to the variable.
				if !yield(name, ChangeBreaking) {
					return
				}
			} else {
				for name2, c := range typeChanges(oldSym.stype, newSym.stype) {
					n := name
					if name2 != "" {
						n += "." + name2
					}
					if !yield(n, c) {
						return
					}
				}
			}
		}
	}
}

// interfaceType is the type of an interface.
type interfaceType struct {
	methods          *symbolSet           // direct exported methods only (for changes, Doc, Definition)
	unexportedMethod string               // any unexported direct method name, or "" if none
	allMethods       map[string]*funcType // all explicit methods (exported and unexported), flattened from inline embeds
	embeds           []syntaxType         // embedded non-inline-interface types and constraint elements
}

// newInterfaceType constructs an interfaceType from an ast.InterfaceType.
func newInterfaceType(it *ast.InterfaceType, bctx buildCtx) *interfaceType {
	res := &interfaceType{methods: newSymbolSet()}
	if it != nil && it.Methods != nil {
		res.collectElems(it, bctx, true)
	}
	return res
}

// collectElems adds the methods and embedded elements of it to res.
// If direct is true, it is the interface literal itself rather than an
// inline embedded interface, so its methods also populate res.methods
// and res.unexportedMethod.
func (res *interfaceType) collectElems(it *ast.InterfaceType, bctx buildCtx, direct bool) {
	for _, m := range it.Methods.List {
		if len(m.Names) > 0 {
			mt := newType(m.Type, bctx)
			if ft, ok := mt.(*funcType); ok {
				if res.allMethods == nil {
					res.allMethods = map[string]*funcType{}
				}
				for _, name := range m.Names {
					res.allMethods[name.Name] = ft
				}
			}
			if direct {
				// There is only one name on an interface method declaration.
				name := m.Names[0]
				if name.IsExported() {
					res.methods.add(name.Name, cleanDoc(m.Doc), token.ILLEGAL, mt)
				} else {
					res.unexportedMethod = name.Name
				}
			}
			continue
		}
		// Embedded type or constraint element. Flatten inline interface literals.
		// TODO: handle embedded interfaces in changes().
		if embedded, ok := ast.Unparen(m.Type).(*ast.InterfaceType); ok {
			if embedded.Methods != nil {
				res.collectElems(embedded, bctx, false)
			}
		} else {
			res.embeds = append(res.embeds, newType(m.Type, bctx))
		}
	}
}

// isEmpty reports whether it is equivalent to interface{}.
//
// Because collectElems flattens inline interface literals, embeds never holds
// an *interfaceType directly, so the embeds loop below is never satisfied yet.
// It becomes meaningful once aliases such as any are unfolded to interface{}
// during comparison instead of being substituted in the AST.
func (it *interfaceType) isEmpty() bool {
	if it == nil {
		return true
	}
	if len(it.allMethods) > 0 || it.unexportedMethod != "" || (it.methods != nil && len(it.methods.symbols) > 0) {
		return false
	}
	for _, e := range it.embeds {
		if emb, ok := e.(*interfaceType); !ok || !emb.isEmpty() {
			return false
		}
	}
	return true
}

// nonEmptyEmbeds returns the embedded elements of it that are not empty
// interfaces, since embedding interface{} does not change a type.
func (it *interfaceType) nonEmptyEmbeds() []syntaxType {
	var res []syntaxType
	for _, e := range it.embeds {
		if emb, ok := e.(*interfaceType); ok && emb.isEmpty() {
			continue
		}
		res = append(res, e)
	}
	return res
}

func (it *interfaceType) equal(other syntaxType) bool {
	o, ok := other.(*interfaceType)
	if !ok {
		return false
	}
	if len(it.allMethods) != len(o.allMethods) {
		return false
	}
	for name, sig := range it.allMethods {
		osig, ok := o.allMethods[name]
		if !ok || !typesEqual(sig, osig) {
			return false
		}
	}
	return typeSetsEqual(it.nonEmptyEmbeds(), o.nonEmptyEmbeds())
}

// changes returns all breaking and call-compatible changes between old and new.
func (old *interfaceType) changes(newType syntaxType) iter.Seq2[string, ChangeKind] {
	return func(yield func(string, ChangeKind) bool) {
		newi, ok := newType.(*interfaceType)
		if !ok {
			yield("", ChangeBreaking)
			return
		}
		for nm, kind := range old.methods.changes(newi.methods) {
			if old.unexportedMethod == "" && kind == ChangeCallCompatible {
				// If the interface doesn't have an unexported method, then other packages
				// can implement its methods, not just call them. Thus even if a method signature
				// changes call-compatibly, that's still a breaking change.
				kind = ChangeBreaking
			}
			if !yield(nm, kind) {
				return
			}
		}
		if old.unexportedMethod == "" {
			// Adding any method, exported or not, to an interface without an unexported
			// method is a breaking change.
			if newi.unexportedMethod != "" {
				if !yield(newi.unexportedMethod, ChangeBreaking) {
					return
				}
			}
			for nm := range newi.methods.symbols {
				if _, ok := old.methods.symbols[nm]; !ok {
					if !yield(nm, ChangeBreaking) {
						return
					}
				}
			}
		}
	}
}

func (it *interfaceType) String() string {
	if it == nil {
		return "interface{}"
	}
	// allMethods includes every explicit method (exported and unexported),
	// so methods and unexportedMethod add nothing here.
	var elems []string
	for name, sig := range it.allMethods {
		elems = append(elems, name+sig.sigString())
	}
	for _, e := range it.embeds {
		elems = append(elems, e.String())
	}
	if len(elems) == 0 {
		return "interface{}"
	}
	slices.Sort(elems)
	elems = slices.Compact(elems)
	return "interface{" + strings.Join(elems, "; ") + "}"
}

// structField represents a single field declaration inside a structType,
// preserved in source order for type-identity equality checks (equal) and formatting.
type structField struct {
	name     string // field name, or embedded base type name if embedded
	embedded bool
	typ      syntaxType
	tag      string // raw struct tag literal (e.g. `json:"x"`), or ""
}

// structType is the type of a struct.
type structType struct {
	fields           []structField // direct fields in declaration order (incl. unexported, embedded, tags)
	topLevelFields   *symbolSet    // top-level exported fields
	selectableFields *symbolSet    // fields that can be selected, at any depth
}

// newStructType constructs a structType from an ast.StructType.
func newStructType(st *ast.StructType, bctx buildCtx) *structType {
	topFields := newSymbolSet()
	selFields := newSymbolSet()

	var rawFields []structField
	// topTypes records the syntaxType of each top-level field by name so the
	// selectable-field pass below can reuse it instead of rebuilding it.
	topTypes := map[string]syntaxType{}
	if st != nil && st.Fields != nil {
		for _, f := range st.Fields.List {
			ft := newType(f.Type, bctx)
			tag := ""
			if f.Tag != nil {
				tag = f.Tag.Value
			}
			if len(f.Names) == 0 {
				embName := ""
				if _, isTP := ft.(*typeParamType); !isTP {
					embName, _ = baseTypeName(f.Type)
				}
				topTypes[embName] = ft
				rawFields = append(rawFields, structField{
					name:     embName,
					embedded: true,
					typ:      ft,
					tag:      tag,
				})
			} else {
				for _, name := range f.Names {
					topTypes[name.Name] = ft
					rawFields = append(rawFields, structField{
						name: name.Name,
						typ:  ft,
						tag:  tag,
					})
				}
			}
		}
	}

	// Get the selectable exported fields.
	// This algorithm is the clearest one I can think of, but not the most efficient.
	// That's OK: structs rarely have lots of embedding.
	if st != nil && st.Fields != nil {
		fields := appendExportedFields(st, bctx.defs, 0, nil, map[*ast.StructType]bool{st: true})
		// Sort by depth and name.
		slices.SortFunc(fields, func(f1, f2 *field) int {
			if f1.depth != f2.depth {
				return cmp.Compare(f1.depth, f2.depth)
			}
			return cmp.Compare(f1.name, f2.name)
		})
		// Keep each field if it is unique at its highest level.
		// We can't use slices.CompactFunc, because a duplicate at level N invalidates
		// the field for level N+1 and higher, even if those occurrences are unique.
		dups := map[string]bool{}
		for i, f := range fields {
			if _, ok := selFields.symbols[f.name]; ok {
				continue
			}
			if dups[f.name] {
				continue
			}
			if i+1 < len(fields) && fields[i+1].depth == f.depth && fields[i+1].name == f.name {
				dups[f.name] = true
				continue
			}
			// We haven't seen this name before and it's not a duplicate, so it's a selectable field.
			// Top-level fields reuse the types built above (which may reference the
			// enclosing struct's type parameters); promoted fields from embedded
			// structs are built without those type parameters.
			var stype syntaxType
			if f.depth == 0 {
				stype = topTypes[f.name]
			} else {
				stype = newType(f.typeExpr, buildCtx{defs: bctx.defs})
			}
			selFields.add(f.name, f.doc, token.ILLEGAL, stype)
			if f.depth == 0 {
				topFields.add(f.name, f.doc, token.ILLEGAL, stype)
			}
		}
	}
	return &structType{
		fields:           rawFields,
		topLevelFields:   topFields,
		selectableFields: selFields,
	}
}

type field struct {
	name     string
	doc      string
	typeExpr ast.Expr
	depth    int
}

// appendExportedFields appends all the exported fields of st to fields.
// It descends into embedded structs.
func appendExportedFields(st *ast.StructType, defs *defs, depth int, fields []*field, seen map[*ast.StructType]bool) []*field {
	for _, f := range st.Fields.List {
		doc := cleanDoc(f.Doc)
		if len(f.Names) == 0 { // embedded field
			name, hasSel := baseTypeName(f.Type)
			if ast.IsExported(name) {
				fields = append(fields, &field{name, doc, f.Type, depth})
			}
			// Exported or not, an embedded struct's exported fields may be visible.
			if ts := defs.typeFor(name); ts == nil {
				// We don't know this type: another package or a file we weren't given.
				// This can result in wrong answers: selectable fields that we miss,
				// or ones we include but that would have been cancelled out by same-named
				// fields at the same depth. We'll live with all that.
			} else if embeddedSt, ok := ts.Type.(*ast.StructType); ok && !hasSel {
				// A struct type from this package. We know it's from this package because
				// there was no selector modifying the base name: we didn't see something like
				//    struct { pkg.T ... }
				if !seen[embeddedSt] {
					seen[embeddedSt] = true
					fields = appendExportedFields(embeddedSt, defs, depth+1, fields, seen)
					delete(seen, embeddedSt)
				}
			}
		} else {
			for _, name := range f.Names {
				if name.IsExported() {
					fields = append(fields, &field{name.Name, doc, f.Type, depth})
				}
			}
		}
	}
	return fields
}

func unquoteTag(raw string) string {
	if raw == "" {
		return ""
	}
	if s, err := strconv.Unquote(raw); err == nil {
		return s
	}
	return raw
}

// equal reports exact Go struct type identity (for unnamed inline struct types in
// nested positions such as func parameters, slices, maps, and channels). Field
// order, names (including unexported and embedded field names), embedded flags,
// tags, and types must all match.
func (s *structType) equal(other syntaxType) bool {
	o, ok := other.(*structType)
	if !ok {
		return false
	}
	if len(s.fields) != len(o.fields) {
		return false
	}
	for i := range s.fields {
		f1, f2 := s.fields[i], o.fields[i]
		if f1.embedded != f2.embedded || f1.name != f2.name || unquoteTag(f1.tag) != unquoteTag(f2.tag) {
			return false
		}
		if !typesEqual(f1.typ, f2.typ) {
			return false
		}
	}
	return true
}

// changes returns all breaking and call-compatible changes between old and new.
func (old *structType) changes(newType syntaxType) iter.Seq2[string, ChangeKind] {
	return func(yield func(string, ChangeKind) bool) {
		// A struct has a breaking change if one of three things occurs:
		//   - One of its top-level fields has a breaking change. That includes anonymous
		//     (embedded) fields.
		//   - One of its selectable fields has a breaking change. A field F is selectable if you can
		//     write S.F. That includes the top-level fields, but also the fields of an embedded struct
		//     that aren't hidden by a field at a higher depth.
		//   - The old struct was comparable, but the new one isn't. This can happen if a slice, map, func
		//     chan, or non-comparable struct field was added.
		//     TODO: consider handling this case (although it's rare).
		//
		// If we are comparing the selectable fields, and they are a superset of
		// the top-level fields, then why bother with the top-level fields? Because
		// the latter is what you use in struct literals. Consider:
		//
		//     // old version
		//     type S struct { A, B int }
		//
		//     // new version
		//     type e struct { A int }
		//     type S struct { e; B int }
		//
		// The top-level fields have changed but the selectable fields haven't. You
		// can write `var s S; s.A; s.B` in both the old and new versions.
		// But this is a breaking change: you used to be able to write
		//     S{A: 1, B: 2}
		// but that no longer compiles.
		news, ok := newType.(*structType)
		if !ok {
			yield("", ChangeBreaking)
			return
		}
		// A struct type changes if one of its fields changes.
		// The order of the fields doesn't matter. We're not comparing two struct types
		// for identity, we're comparing a struct type across two versions of a package.
		// The two different types can't exist in the same program at the same time,
		// so there is no way to compare them.
		// Any breaking change in the fields is a breaking change for the entire struct.
		// A call-compatible change could happen if a field has function type, and that function
		// type was changed call-compatibly. But that is really a breaking change, because users
		// are likely to assign to the field as well as call it.
		seen := map[string]bool{} // to avoid repeating a field

		yld := func(name string, kind ChangeKind) bool {
			if seen[name] {
				return true
			}
			seen[name] = true
			if kind == ChangeCallCompatible {
				kind = ChangeBreaking
			}
			return yield(name, kind)
		}

		for name, kind := range old.topLevelFields.changes(news.topLevelFields) {
			if !yld(name, kind) {
				return
			}
		}
		for name, kind := range old.selectableFields.changes(news.selectableFields) {
			if !yld(name, kind) {
				return
			}
		}
	}
}

func (s *structType) String() string {
	if s == nil || len(s.fields) == 0 {
		return "struct{}"
	}
	parts := make([]string, len(s.fields))
	for i, f := range s.fields {
		var b strings.Builder
		if !f.embedded {
			b.WriteString(f.name)
			b.WriteByte(' ')
		}
		b.WriteString(f.typ.String())
		if f.tag != "" {
			b.WriteByte(' ')
			b.WriteString(f.tag)
		}
		parts[i] = b.String()
	}
	return "struct{" + strings.Join(parts, "; ") + "}"
}

// namedType is a top-level defined type declaration (`type T[P...] U`).
type namedType struct {
	typeParams       []syntaxType    // constraints of type parameters
	underlying       syntaxType      // the underlying type
	methods          *symbolSet      // exported methods (both value and pointer receivers)
	valueMethodNames map[string]bool // names of methods with value receiver
}

// newNamedType constructs a namedType from an ast.TypeSpec.
func newNamedType(ts *ast.TypeSpec, defs *defs) *namedType {
	name := ts.Name.Name
	methods := newSymbolSet()
	valueMethodNames := map[string]bool{}
	for _, m := range defs.methodsFor(name) {
		methods.add(m.Name.Name, cleanDoc(m.Doc), token.ILLEGAL, newMethodType(m, defs))
		if isPointerReceiver(m.Recv) {
			delete(valueMethodNames, m.Name.Name)
		} else {
			valueMethodNames[m.Name.Name] = true
		}
	}
	bctx := buildCtx{
		defs:       defs,
		typeParams: typeParamMap(ts.TypeParams),
	}
	return &namedType{
		typeParams:       fieldListTypes(ts.TypeParams, bctx),
		underlying:       newType(ts.Type, bctx),
		methods:          methods,
		valueMethodNames: valueMethodNames,
	}
}

// newMethodType constructs a funcType for a method declaration, mapping receiver
// type parameters to #N.
func newMethodType(m *ast.FuncDecl, defs *defs) *funcType {
	bctx := buildCtx{
		defs:       defs,
		typeParams: receiverTypeParamMap(m.Recv),
	}
	return newFuncType(m.Type, bctx)
}

// typeParamMap returns a map from type parameter names to their 0-based index (#N).
func typeParamMap(fl *ast.FieldList) map[string]int {
	if fl == nil {
		return nil
	}
	m := make(map[string]int)
	i := 0
	for _, f := range fl.List {
		for _, name := range f.Names {
			if name.Name != "_" {
				m[name.Name] = i
			}
			i++
		}
	}
	return m
}

// receiverTypeParamMap returns a map from receiver type parameter names to their 0-based index (#N).
func receiverTypeParamMap(recv *ast.FieldList) map[string]int {
	if len(recv.List) == 0 {
		return nil
	}
	typeExpr := recv.List[0].Type
loop:
	for {
		switch t := typeExpr.(type) {
		case *ast.ParenExpr:
			typeExpr = t.X
		case *ast.StarExpr:
			typeExpr = t.X
		default:
			break loop
		}
	}
	var idents []*ast.Ident
	switch t := typeExpr.(type) {
	case *ast.IndexExpr:
		if id, ok := ast.Unparen(t.Index).(*ast.Ident); ok {
			idents = append(idents, id)
		}
	case *ast.IndexListExpr:
		for _, idx := range t.Indices {
			if id, ok := ast.Unparen(idx).(*ast.Ident); ok {
				idents = append(idents, id)
			}
		}
	}
	if len(idents) == 0 {
		return nil
	}
	m := make(map[string]int, len(idents))
	for i, id := range idents {
		if id.Name != "_" {
			m[id.Name] = i
		}
	}
	return m
}

func isPointerReceiver(recv *ast.FieldList) bool {
	_, ok := ast.Unparen(recv.List[0].Type).(*ast.StarExpr)
	return ok
}

// equal exists only to satisfy syntaxType. A namedType is a top-level
// declaration and never appears nested inside another type, so it is never
// compared with equal; identity is sufficient.
func (n *namedType) equal(other syntaxType) bool {
	o, ok := other.(*namedType)
	return ok && n == o
}

// changes returns all breaking and call-compatible changes between old and new.
// A named type can change if its underlying type changes, or if its methods change.
func (old *namedType) changes(newType syntaxType) iter.Seq2[string, ChangeKind] {
	return func(yield func(string, ChangeKind) bool) {
		newn, ok := newType.(*namedType)
		if !ok {
			yield("", ChangeBreaking)
			return
		}

		if !typesSliceEqual(old.typeParams, newn.typeParams) {
			if !yield("", ChangeBreaking) {
				return
			}
		}

		for k, v := range changeUnderlying(old.underlying, newn.underlying) {
			if !yield(k, v) {
				return
			}
		}
		// Checking the combined method set (value and pointer methods) handles signature
		// changes and removed methods, but ignores whether the receiver is a value or a
		// pointer. Changing a value receiver to a pointer receiver is always a breaking
		// change, because values of the type no longer implement interfaces or allow calls
		// on non-addressable values.
		//
		// Two subtleties arise when combining signature checks with value-receiver checks:
		//  1. A value method may both change to a pointer receiver and have a call-compatible
		//     signature change (e.g., func (T) M(int) -> func (*T) M(int, ...int)).
		//     old.methods.changes reports ChangeCallCompatible, which must be upgraded to
		//     ChangeBreaking because the receiver changed from value to pointer.
		//  2. A value method that is removed (or whose receiver changed
		//     to a pointer along with a signature change) is already yielded
		//     by old.methods.changes, and is also absent from newn.valueMethodNames. Tracking
		//     seenMethods avoids yielding the same method twice (and leaves the second loop to
		//     handle value-to-pointer receiver changes where the signature is unchanged).
		seenMethods := map[string]bool{}
		for k, v := range old.methods.changes(newn.methods) {
			seenMethods[k] = true
			if old.valueMethodNames[k] && !newn.valueMethodNames[k] {
				v = ChangeBreaking
			}
			if !yield(k, v) {
				return
			}
		}
		for name := range old.valueMethodNames {
			if !newn.valueMethodNames[name] && !seenMethods[name] {
				if !yield(name, ChangeBreaking) {
					return
				}
			}
		}
	}
}

func (n *namedType) String() string {
	if n == nil {
		return ""
	}
	var buf strings.Builder
	if len(n.typeParams) > 0 {
		buf.WriteString("[" + joinTypeStrings(n.typeParams, ", ") + "] ")
	}
	if n.underlying != nil {
		buf.WriteString(n.underlying.String())
	}
	return buf.String()
}

// changeUnderlying returns the breaking and call-compatible changes between the
// underlying types of two named types.
//
// If the underlying type is a function, a call-compatible change becomes a breaking change.
// For example, if someone declares
//
//	type T func(int)
//
// then they presumably intend that variables are declared to be of this type, and one typically
// assigns to variables as well as calls them.
func changeUnderlying(oldType, newType syntaxType) iter.Seq2[string, ChangeKind] {
	return func(yield func(string, ChangeKind) bool) {
		_, isFuncType := oldType.(*funcType)
		for k, kind := range typeChanges(oldType, newType) {
			if kind == ChangeCallCompatible && isFuncType {
				kind = ChangeBreaking
			}
			if !yield(k, kind) {
				return
			}
		}
	}
}

// aliasType is the type of a type alias declaration (`type A[P...] = target`).
type aliasType struct {
	typeParams []syntaxType // constraints for generic type alias parameters (Go 1.24+)
	target     syntaxType
}

func newAliasType(ts *ast.TypeSpec, defs *defs) *aliasType {
	bctx := buildCtx{
		defs:       defs,
		typeParams: typeParamMap(ts.TypeParams),
	}
	return &aliasType{
		typeParams: fieldListTypes(ts.TypeParams, bctx),
		target:     newType(ts.Type, bctx),
	}
}

// equal exists only to satisfy syntaxType. An aliasType is a top-level
// declaration and never appears nested inside another type, so it is never
// compared with equal.
func (a *aliasType) equal(other syntaxType) bool {
	o, ok := other.(*aliasType)
	return ok && typesSliceEqual(a.typeParams, o.typeParams) && typesEqual(a.target, o.target)
}

// changes returns all breaking and call-compatible changes between old and new.
func (old *aliasType) changes(newType syntaxType) iter.Seq2[string, ChangeKind] {
	return func(yield func(string, ChangeKind) bool) {
		newa, ok := newType.(*aliasType)
		if !ok {
			yield("", ChangeBreaking)
			return
		}
		if !typesSliceEqual(old.typeParams, newa.typeParams) {
			yield("", ChangeBreaking)
			return
		}
		for k, kind := range typeChanges(old.target, newa.target) {
			if !yield(k, kind) {
				return
			}
		}
	}
}

func (a *aliasType) String() string {
	if a == nil || a.target == nil {
		return ""
	}
	if len(a.typeParams) > 0 {
		return "[" + joinTypeStrings(a.typeParams, ", ") + "] = " + a.target.String()
	}
	return "= " + a.target.String()
}
