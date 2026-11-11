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
	ChangeExempt // exempt from compatibility guarantees
)

func (c ChangeKind) String() string {
	switch c {
	case ChangeOther:
		return "other"
	case ChangeCallCompatible:
		return "call-compatible"
	case ChangeBreaking:
		return "breaking"
	case ChangeExempt:
		return "exempt"
	default:
		return fmt.Sprintf("ChangeKind(%d)", c)
	}
}

// buildCtx holds the per-file context needed when turning an ast.Expr into a syntaxType.
type buildCtx struct {
	defs       *defs
	imports    map[string]string // file-local import identifier -> import path
	typeParams map[string]int    // in-scope type parameter name -> index (#N)
}

func (c buildCtx) withTypeParams(tpm map[string]int) buildCtx {
	c.typeParams = tpm
	return c
}

// changeEnv holds the old and new APIs for comparing two versions of a package.
// A nil changeEnv performs direct structural comparison without alias lookup.
type changeEnv struct {
	old *API
	new *API
}

func (e *changeEnv) oldAPI() *API {
	if e == nil {
		return nil
	}
	return e.old
}

func (e *changeEnv) newAPI() *API {
	if e == nil {
		return nil
	}
	return e.new
}

// syntaxType is a Go type extracted from syntax.
type syntaxType interface {
	// changes returns an iterator over all breaking and call-compatible changes
	// between the receiver, which is the older version, and the argument. Each change's
	// first value is a struct field or interface method. For other types, there
	// is only one result, with first value "".
	changes(newType syntaxType, env *changeEnv) iter.Seq2[string, ChangeKind]
	// equal reports whether the receiver and other are directly identical
	// (after alias expansion has been applied by typesEqual). Nested child types
	// are compared with typesEqual so aliases inside composite types match.
	equal(other syntaxType, env *changeEnv) bool
	String() string
}

// emptyInterfaceType is the canonical target of the predeclared "any" alias.
var emptyInterfaceType = &interfaceType{methods: newSymbolSet()}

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
			pkg := id.Name
			if p, ok := bctx.imports[id.Name]; ok {
				pkg = p
			}
			return &typeName{kind: nameExternal, pkg: pkg, name: e.Sel.Name}
		}
		return &unknownType{text: exprString(e, bctx.imports)}
	case *ast.StarExpr:
		return &pointerType{elem: newType(e.X, bctx)}
	case *ast.ArrayType:
		if e.Len == nil {
			return &sliceType{elem: newType(e.Elt, bctx)}
		}
		return &arrayType{length: exprString(ast.Unparen(e.Len), bctx.imports), elem: newType(e.Elt, bctx)}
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
		return &unknownType{text: exprString(e, bctx.imports)}
	case *ast.BinaryExpr:
		if e.Op == token.OR {
			var terms []syntaxType
			appendUnionTerms(e, bctx, &terms)
			return &unionType{terms: terms}
		}
		return &unknownType{text: exprString(e, bctx.imports)}
	case *ast.FuncType:
		return newFuncType(e, bctx)
	case *ast.InterfaceType:
		return newInterfaceType(e, bctx)
	case *ast.StructType:
		return newStructType(e, bctx)
	default:
		return &unknownType{text: exprString(e, bctx.imports)}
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

// equalChanges reports a single breaking change at "" if oldT and newT are not equal under env.
func equalChanges(oldT, newT syntaxType, env *changeEnv) iter.Seq2[string, ChangeKind] {
	return func(yield func(string, ChangeKind) bool) {
		if !typesEqual(oldT, newT, env) {
			yield("", ChangeBreaking)
		}
	}
}

// typesEqual reports whether oldT (in env.old) and newT (in env.new) denote the
// same type, expanding type aliases independently within each version and bridging
// exported named/alias transitions across versions.
//
// An unknownType on either side (after alias expansion) is treated as equal to anything,
// since we cannot tell whether it changed and prefer to miss a breaking change
// rather than report a false one.
//
// Predeclared universe types, local package types, and imported package types live
// in distinct namespaces (via nameKind). Old and new alias relations are kept
// separate rather than merged into a single equivalence relation:
//   - Unexported aliases are only expanded inside their own version and never
//     bridge across versions.
//   - Two non-generic or generic aliases `type A = X` (old) and `type A = Y` (new)
//     are compared by their targets X and Y; a broken alias never bridges
//     unrelated declarations across versions.
func typesEqual(oldT, newT syntaxType, env *changeEnv) bool {
	if oldT == nil || newT == nil {
		return oldT == newT
	}
	// When bridging a generic alias instantiation, boundArg keeps each type
	// argument paired with the version it originated in so local/unexported
	// aliases are never reinterpreted in the wrong version.
	if b, ok := oldT.(*boundArg); ok {
		return typesEqual(b.arg, newT, b.env)
	}
	if b, ok := newT.(*boundArg); ok {
		return typesEqual(oldT, b.arg, b.env)
	}
	oldAPI := env.oldAPI()
	newAPI := env.newAPI()
	uOld := resolveAliases(oldT, oldAPI)
	uNew := resolveAliases(newT, newAPI)
	if isUnknown(uOld) || isUnknown(uNew) {
		return true
	}

	if oldAPI != nil && newAPI != nil && oldAPI != newAPI {
		// Cross-version bridge (only when an exported defined type in one version
		// is an exported type alias in the other version). The expanded alias is
		// matched strictly inside the alias's own version so unrelated pairs cannot
		// zig-zag across versions.
		if bridged, ok := bridgeAlias(uOld, oldAPI, newAPI, env); ok {
			if typesEqual(bridged, uNew, &changeEnv{old: newAPI, new: newAPI}) {
				return true
			}
		}
		if bridged, ok := bridgeAlias(uNew, newAPI, oldAPI, env); ok {
			if typesEqual(uOld, bridged, &changeEnv{old: oldAPI, new: oldAPI}) {
				return true
			}
		}
	}
	return uOld.equal(uNew, env)
}

// isUnknown reports whether t is an unknownType.
func isUnknown(t syntaxType) bool {
	_, ok := t.(*unknownType)
	return ok
}

// typeChanges returns the changes from oldT to newT, which should already be
// expanded. If either is an unknownType there are no changes; see typesEqual.
func typeChanges(oldT, newT syntaxType, env *changeEnv) iter.Seq2[string, ChangeKind] {
	if isUnknown(oldT) || isUnknown(newT) {
		return func(func(string, ChangeKind) bool) {}
	}
	return oldT.changes(newT, env)
}

// typesSliceEqual reports whether a and b have the same length and pairwise equal elements.
func typesSliceEqual(a, b []syntaxType, env *changeEnv) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !typesEqual(a[i], b[i], env) {
			return false
		}
	}
	return true
}

// resolveAliases expands type aliases at the top level of t within side:
// package-local non-generic and generic aliases, and the built-in universe
// aliases byte, rune, and any when they are not shadowed. It follows alias
// chains to the end but does not descend into composite types; nested
// positions are expanded as typesEqual recurses into them.
//
// The iteration limit only guards against malformed input; checkAliasCycles
// rejects cyclic aliases when the API is constructed.
func resolveAliases(t syntaxType, side *API) syntaxType {
	limit := 8
	if side != nil {
		limit += len(side.aliases)
	}
	for range limit {
		switch x := t.(type) {
		case *typeName:
			switch x.kind {
			case nameUniverse:
				switch x.name {
				case "byte":
					t = &typeName{kind: nameUniverse, name: "uint8"}
					continue
				case "rune":
					t = &typeName{kind: nameUniverse, name: "int32"}
					continue
				case "any":
					t = emptyInterfaceType
					continue
				}
			case nameLocal:
				if side != nil {
					if a, ok := side.aliases[x.name]; ok && len(a.typeParams) == 0 {
						t = a.target
						continue
					}
				}
			}
		case *instanceType:
			if tn, ok := x.base.(*typeName); ok && tn.kind == nameLocal && side != nil {
				if a, ok := side.aliases[tn.name]; ok && len(a.typeParams) > 0 && len(a.typeParams) == len(x.args) {
					t = instantiateType(a.target, x.args)
					continue
				}
			}
		}
		return t
	}
	return t
}

// boundArg is an ephemeral syntaxType used only by bridgeAlias and typesEqual.
//
// When bridgeAlias instantiates a generic alias from one version with type
// arguments taken from the other version, the result is then compared entirely
// within the alias's version (see typesEqual). But the type arguments still
// belong to the version they were written in: a local or unexported name such
// as u in Box[u] must be expanded using that version's alias table, not the
// alias's. boundArg wraps each argument with the environment it came from so
// typesEqual can unwrap it and resolve it in the right version. For example:
//
//	old: type Box[T any] struct{ V T }; type u = int;    func F(Box[u])
//	new: type Box[T any] = other.Box[T]; type u = string; func F(other.Box[string])
//
// Bridging old Box[u] through new's alias yields other.Box[u]. Without
// boundArg, u would be expanded in new to string and F would wrongly appear
// unchanged; with it, u is expanded in old to int and the change is reported.
type boundArg struct {
	arg  syntaxType
	side *API // API in which arg originated
	env  *changeEnv
}

func (b *boundArg) equal(syntaxType, *changeEnv) bool { return false }
func (b *boundArg) changes(syntaxType, *changeEnv) iter.Seq2[string, ChangeKind] {
	return func(func(string, ChangeKind) bool) {}
}
func (b *boundArg) String() string { return b.arg.String() }

func mapTypes(ts []syntaxType, fn func(syntaxType) syntaxType) []syntaxType {
	if len(ts) == 0 {
		return nil
	}
	res := make([]syntaxType, len(ts))
	for i, t := range ts {
		res[i] = fn(t)
	}
	return res
}

// bridgeAlias handles the case where a type is a named type in one version of
// the package and an alias in the other, which happens when a type is moved to
// another package or renamed:
//
//	old: type Foo struct{...}
//	new: type Foo = other.Foo
//
// Comparing old Foo with new other.Foo, expanding aliases within each version
// alone leaves Foo on one side and other.Foo on the other, which do not match.
// bridgeAlias crosses versions: given u, a type from defAPI that has already
// had its aliases expanded, it reports whether u names an exported named type
// in defAPI (or an instantiation of one, like Box[int]) that aliasAPI declares
// as an exported alias. If so, it returns the alias's target, so the caller can
// compare that against the other side within aliasAPI. In the example, old Foo
// bridges to new's other.Foo, which matches.
//
// Only exported names bridge: unexported names are not part of the API, so a
// change in what they alias is not visible to users, and letting them bridge
// would hide real changes (see typesEqual).
func bridgeAlias(u syntaxType, defAPI, aliasAPI *API, crossEnv *changeEnv) (syntaxType, bool) {
	switch x := u.(type) {
	case *typeName:
		if x.kind != nameLocal || !defAPI.isExportedNamed(x.name) {
			return nil, false
		}
		a, ok := aliasAPI.aliases[x.name]
		if !ok || !a.exported || len(a.typeParams) != 0 {
			return nil, false
		}
		return a.target, true
	case *instanceType:
		tn, ok := x.base.(*typeName)
		if !ok || tn.kind != nameLocal || !defAPI.isExportedNamed(tn.name) {
			return nil, false
		}
		a, ok := aliasAPI.aliases[tn.name]
		if !ok || !a.exported || len(a.typeParams) == 0 || len(a.typeParams) != len(x.args) {
			return nil, false
		}
		// The type arguments come from defAPI but will be compared within
		// aliasAPI, so wrap each one with its originating environment; see boundArg.
		wrapped := make([]syntaxType, len(x.args))
		for i, arg := range x.args {
			wrapped[i] = &boundArg{arg: arg, side: defAPI, env: crossEnv}
		}
		return instantiateType(a.target, wrapped), true
	}
	return nil, false
}

// instantiateType substitutes every typeParamType #i inside t with args[i].
func instantiateType(t syntaxType, args []syntaxType) syntaxType {
	if t == nil {
		return nil
	}
	switch x := t.(type) {
	case *typeParamType:
		if x.index >= 0 && x.index < len(args) {
			return args[x.index]
		}
		return x
	case *pointerType:
		return &pointerType{elem: instantiateType(x.elem, args)}
	case *sliceType:
		return &sliceType{elem: instantiateType(x.elem, args)}
	case *arrayType:
		return &arrayType{length: x.length, elem: instantiateType(x.elem, args)}
	case *mapType:
		return &mapType{key: instantiateType(x.key, args), elem: instantiateType(x.elem, args)}
	case *chanType:
		return &chanType{dir: x.dir, elem: instantiateType(x.elem, args)}
	case *ellipsisType:
		return &ellipsisType{elem: instantiateType(x.elem, args)}
	case *instanceType:
		return &instanceType{
			base: instantiateType(x.base, args),
			args: mapTypes(x.args, func(s syntaxType) syntaxType { return instantiateType(s, args) }),
		}
	case *approxType:
		return &approxType{elem: instantiateType(x.elem, args)}
	case *unionType:
		return &unionType{
			terms: mapTypes(x.terms, func(s syntaxType) syntaxType { return instantiateType(s, args) }),
		}
	case *funcType:
		if len(x.typeParams) > 0 {
			// A nested generic funcType introduces its own parameter numbering.
			return x
		}
		return &funcType{
			params:   mapTypes(x.params, func(s syntaxType) syntaxType { return instantiateType(s, args) }),
			results:  mapTypes(x.results, func(s syntaxType) syntaxType { return instantiateType(s, args) }),
			variadic: x.variadic,
		}
	case *structType:
		fields := make([]structField, len(x.fields))
		for i, f := range x.fields {
			fields[i] = structField{
				name:     f.name,
				embedded: f.embedded,
				typ:      instantiateType(f.typ, args),
				tag:      f.tag,
			}
		}
		return &structType{
			fields:           fields,
			topLevelFields:   instantiateSymbolSet(x.topLevelFields, args),
			selectableFields: instantiateSymbolSet(x.selectableFields, args),
		}
	case *interfaceType:
		var allMethods map[string]*funcType
		if len(x.allMethods) > 0 {
			allMethods = make(map[string]*funcType, len(x.allMethods))
			for name, sig := range x.allMethods {
				allMethods[name] = instantiateType(sig, args).(*funcType)
			}
		}
		return &interfaceType{
			methods:          instantiateSymbolSet(x.methods, args),
			unexportedMethod: x.unexportedMethod,
			allMethods:       allMethods,
			embeds:           mapTypes(x.embeds, func(s syntaxType) syntaxType { return instantiateType(s, args) }),
		}
	default:
		return t
	}
}

func instantiateSymbolSet(s *symbolSet, args []syntaxType) *symbolSet {
	if s == nil {
		return nil
	}
	res := &symbolSet{symbols: make(map[string]*symbol, len(s.symbols))}
	for name, sym := range s.symbols {
		res.symbols[name] = &symbol{
			name:  sym.name,
			doc:   sym.doc,
			kind:  sym.kind,
			stype: instantiateType(sym.stype, args),
		}
	}
	return res
}

// nameKind distinguishes the scope of a typeName.
type nameKind uint8

const (
	nameLocal    nameKind = iota // unqualified type declared in (or assumed local to) this package
	nameExternal                 // qualified type from an imported package (pkg = import path or unresolved ident)
	nameUniverse                 // predeclared type in the Go universe block (int, string, byte, rune, any, ...)
)

// typeName is a type written by name in a type expression (e.g. int, Foo, pkg.T).
// Unlike namedType (a top-level `type T U` declaration with methods), typeName
// represents an occurrence of a type name inside another declaration or type.
type typeName struct {
	kind nameKind
	pkg  string // import path (or local package identifier if unresolved) when kind == nameExternal
	name string
}

func (r *typeName) equal(other syntaxType, _ *changeEnv) bool {
	o, ok := other.(*typeName)
	if !ok {
		return false
	}
	return r.kind == o.kind && r.pkg == o.pkg && r.name == o.name
}

func (r *typeName) changes(newType syntaxType, env *changeEnv) iter.Seq2[string, ChangeKind] {
	return equalChanges(r, newType, env)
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

func (t *typeParamType) equal(other syntaxType, _ *changeEnv) bool {
	o, ok := other.(*typeParamType)
	return ok && t.index == o.index
}

func (t *typeParamType) changes(newType syntaxType, env *changeEnv) iter.Seq2[string, ChangeKind] {
	return equalChanges(t, newType, env)
}

func (t *typeParamType) String() string {
	return fmt.Sprintf("#%d", t.index)
}

// untypedType is the type of an untyped constant literal (e.g. "untyped int").
type untypedType struct {
	kind string
}

func (u *untypedType) equal(other syntaxType, _ *changeEnv) bool {
	o, ok := other.(*untypedType)
	return ok && u.kind == o.kind
}

func (u *untypedType) changes(newType syntaxType, env *changeEnv) iter.Seq2[string, ChangeKind] {
	return equalChanges(u, newType, env)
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

func (u *unknownType) equal(other syntaxType, _ *changeEnv) bool {
	return true
}

func (u *unknownType) changes(newType syntaxType, env *changeEnv) iter.Seq2[string, ChangeKind] {
	return equalChanges(u, newType, env)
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

func (p *pointerType) equal(other syntaxType, env *changeEnv) bool {
	o, ok := other.(*pointerType)
	return ok && typesEqual(p.elem, o.elem, env)
}

func (p *pointerType) changes(newType syntaxType, env *changeEnv) iter.Seq2[string, ChangeKind] {
	return equalChanges(p, newType, env)
}

func (p *pointerType) String() string {
	return "*" + p.elem.String()
}

// sliceType represents []elem.
type sliceType struct {
	elem syntaxType
}

func (s *sliceType) equal(other syntaxType, env *changeEnv) bool {
	o, ok := other.(*sliceType)
	return ok && typesEqual(s.elem, o.elem, env)
}

func (s *sliceType) changes(newType syntaxType, env *changeEnv) iter.Seq2[string, ChangeKind] {
	return equalChanges(s, newType, env)
}

func (s *sliceType) String() string {
	return "[]" + s.elem.String()
}

// arrayType represents [length]elem (including [...]elem in composite literals).
type arrayType struct {
	length string
	elem   syntaxType
}

func (a *arrayType) equal(other syntaxType, env *changeEnv) bool {
	o, ok := other.(*arrayType)
	return ok && a.length == o.length && typesEqual(a.elem, o.elem, env)
}

func (a *arrayType) changes(newType syntaxType, env *changeEnv) iter.Seq2[string, ChangeKind] {
	return equalChanges(a, newType, env)
}

func (a *arrayType) String() string {
	return "[" + a.length + "]" + a.elem.String()
}

// mapType represents map[key]elem.
type mapType struct {
	key  syntaxType
	elem syntaxType
}

func (m *mapType) equal(other syntaxType, env *changeEnv) bool {
	o, ok := other.(*mapType)
	return ok && typesEqual(m.key, o.key, env) && typesEqual(m.elem, o.elem, env)
}

func (m *mapType) changes(newType syntaxType, env *changeEnv) iter.Seq2[string, ChangeKind] {
	return equalChanges(m, newType, env)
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

func (c *chanType) equal(other syntaxType, env *changeEnv) bool {
	o, ok := other.(*chanType)
	return ok && c.dir == o.dir && typesEqual(c.elem, o.elem, env)
}

func (c *chanType) changes(newType syntaxType, env *changeEnv) iter.Seq2[string, ChangeKind] {
	return equalChanges(c, newType, env)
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

func (e *ellipsisType) equal(other syntaxType, env *changeEnv) bool {
	o, ok := other.(*ellipsisType)
	return ok && typesEqual(e.elem, o.elem, env)
}

func (e *ellipsisType) changes(newType syntaxType, env *changeEnv) iter.Seq2[string, ChangeKind] {
	return equalChanges(e, newType, env)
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

func (inst *instanceType) equal(other syntaxType, env *changeEnv) bool {
	o, ok := other.(*instanceType)
	return ok && typesEqual(inst.base, o.base, env) && typesSliceEqual(inst.args, o.args, env)
}

func (inst *instanceType) changes(newType syntaxType, env *changeEnv) iter.Seq2[string, ChangeKind] {
	return equalChanges(inst, newType, env)
}

func (inst *instanceType) String() string {
	return inst.base.String() + "[" + joinTypeStrings(inst.args, ", ") + "]"
}

// approxType represents an approximation constraint term ~elem.
type approxType struct {
	elem syntaxType
}

func (a *approxType) equal(other syntaxType, env *changeEnv) bool {
	o, ok := other.(*approxType)
	return ok && typesEqual(a.elem, o.elem, env)
}

func (a *approxType) changes(newType syntaxType, env *changeEnv) iter.Seq2[string, ChangeKind] {
	return equalChanges(a, newType, env)
}

func (a *approxType) String() string {
	return "~" + a.elem.String()
}

// unionType represents a type-set union t1 | t2 | ... in a type constraint.
type unionType struct {
	terms []syntaxType
}

func (u *unionType) equal(other syntaxType, env *changeEnv) bool {
	o, ok := other.(*unionType)
	if !ok {
		return false
	}
	return typeSetsEqual(u.terms, o.terms, env)
}

func (u *unionType) changes(newType syntaxType, env *changeEnv) iter.Seq2[string, ChangeKind] {
	return equalChanges(u, newType, env)
}

func (u *unionType) String() string {
	return joinTypeStrings(u.terms, " | ")
}

// typeSetsEqual reports whether its arguments, considered as sets, are equal
// under env.
func typeSetsEqual(a, b []syntaxType, env *changeEnv) bool {
	for _, x := range a {
		if !slices.ContainsFunc(b, func(y syntaxType) bool { return typesEqual(x, y, env) }) {
			return false
		}
	}
	for _, y := range b {
		if !slices.ContainsFunc(a, func(x syntaxType) bool { return typesEqual(x, y, env) }) {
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
func (f *funcType) equal(other syntaxType, env *changeEnv) bool {
	o, ok := other.(*funcType)
	if !ok {
		return false
	}
	// We don't need to check variadic here. That is just a convenience for changes.
	// All the param information is in params (the last param is *ellipsisType).
	return typesSliceEqual(f.typeParams, o.typeParams, env) &&
		typesSliceEqual(f.params, o.params, env) &&
		typesSliceEqual(f.results, o.results, env)
}

// changes returns all breaking and call-compatible changes between old and new.
func (old *funcType) changes(newType syntaxType, env *changeEnv) iter.Seq2[string, ChangeKind] {
	return func(yield func(string, ChangeKind) bool) {
		newU := resolveAliases(newType, env.newAPI())
		newf, ok := newU.(*funcType)
		if !ok {
			if !typesEqual(old, newType, env) {
				yield("", ChangeBreaking)
			}
			return
		}
		if old.equal(newf, env) {
			return
		}
		// There are many kinds of call-compatible changes, but just look for
		// adding a variadic argument. That's the most common.
		if !old.variadic && newf.variadic &&
			typesSliceEqual(old.typeParams, newf.typeParams, env) &&
			typesSliceEqual(old.results, newf.results, env) &&
			len(newf.params) == len(old.params)+1 &&
			typesSliceEqual(old.params, newf.params[:len(old.params)], env) {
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
func (old *symbolSet) changes(newSet *symbolSet, env *changeEnv) iter.Seq2[string, ChangeKind] {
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
				oldST := oldSym.stype
				newST := newSym.stype
				if oldSym.kind != token.TYPE {
					// For values, functions, fields, and methods, expand aliases so that
					// e.g. a variable of an aliased struct or func type uses its
					// underlying type's changes logic.
					oldST = resolveAliases(oldST, env.oldAPI())
					newST = resolveAliases(newST, env.newAPI())
				}
				for name2, c := range typeChanges(oldST, newST, env) {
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
		// Embedded type or constraint element. Inline interface literals are
		// flattened here; other embedded interfaces are flattened when compared
		// (see flatten).
		if embedded, ok := ast.Unparen(m.Type).(*ast.InterfaceType); ok {
			if embedded.Methods != nil {
				res.collectElems(embedded, bctx, false)
			}
		} else {
			res.embeds = append(res.embeds, newType(m.Type, bctx))
		}
	}
}

// flatInterface is an interface's method set and remaining elements after
// inlining the embedded interfaces that can be expanded within one version of
// the package. See [interfaceType.flatten].
type flatInterface struct {
	methods    map[string]syntaxType // all methods, exported and unexported, by name
	unexported bool                  // whether methods includes an unexported method
	embeds     []syntaxType          // elements that could not be inlined
	budget     int                   // remaining interfaces to inline; guards against cycles
}

// flatten returns the flattened form of it in side. Embedded elements that
// denote an interface defined in this package (directly, through an alias, or
// as an instantiation of a generic one) are expanded and inlined recursively,
// so interfaces that spell out the same method set differently compare equal,
// as in
//
//	type I interface{ M() }
//	interface{ I; N() } == interface{ M(); N() }
//
// Elements that cannot be expanded here, such as interfaces from other
// packages, type parameters, and union and approximation elements, are kept
// in embeds. Embedded empty interfaces contribute nothing.
//
// Methods inlined from a boundArg are resolved in the version the argument
// came from, and remain wrapped in a boundArg so that typesEqual compares them
// there.
func (it *interfaceType) flatten(side *API) *flatInterface {
	f := &flatInterface{methods: map[string]syntaxType{}, budget: 1000}
	f.add(it, side, nil, map[*interfaceType]bool{})
	return f
}

// add inlines it, in side, into f. If wrap is non-nil, it is the boundArg
// from which it was reached, and inlined methods are wrapped like it.
// seen and f.budget guard against cyclic embedding, which is invalid Go.
// (Instantiating a generic interface creates a new interfaceType each time,
// so seen alone would not catch a cycle through one.)
func (f *flatInterface) add(it *interfaceType, side *API, wrap *boundArg, seen map[*interfaceType]bool) {
	if it == nil || seen[it] || f.budget == 0 {
		return
	}
	seen[it] = true
	f.budget--
	for name, sig := range it.allMethods {
		if _, ok := f.methods[name]; ok {
			continue
		}
		var m syntaxType = sig
		if wrap != nil {
			m = &boundArg{arg: sig, side: wrap.side, env: wrap.env}
		}
		f.methods[name] = m
		if !ast.IsExported(name) {
			f.unexported = true
		}
	}
	for _, e := range it.embeds {
		f.addEmbed(e, side, wrap, seen)
	}
}

// addEmbed inlines the embedded element e of an interface in side into f if it
// denotes an interface in this package, and otherwise appends it to f.embeds.
func (f *flatInterface) addEmbed(e syntaxType, side *API, wrap *boundArg, seen map[*interfaceType]bool) {
	if b, ok := e.(*boundArg); ok {
		f.addEmbed(b.arg, b.side, b, seen)
		return
	}
	if ei := localInterface(e, side); ei != nil {
		f.add(ei, side, wrap, seen)
		return
	}
	if wrap != nil {
		e = &boundArg{arg: e, side: wrap.side, env: wrap.env}
	}
	f.embeds = append(f.embeds, e)
}

// localInterface returns the interface type that t denotes in side, after
// expanding aliases and the underlying types of defined types declared in this
// package, or nil if t does not denote such an interface.
func localInterface(t syntaxType, side *API) *interfaceType {
	// The limit guards against a defined type whose underlying type refers back
	// to itself, which is invalid Go.
	limit := 8
	if side != nil {
		limit += len(side.aliases) + len(side.unexportedNamed)
		if side.symbols != nil {
			limit += len(side.symbols.symbols)
		}
	}
	for range limit {
		switch u := resolveAliases(t, side).(type) {
		case *interfaceType:
			return u
		case *typeName:
			nt := localNamedType(u, side)
			if nt == nil || len(nt.typeParams) > 0 {
				return nil
			}
			t = nt.underlying
		case *instanceType:
			tn, ok := u.base.(*typeName)
			if !ok {
				return nil
			}
			nt := localNamedType(tn, side)
			if nt == nil || len(nt.typeParams) != len(u.args) {
				return nil
			}
			t = instantiateType(nt.underlying, u.args)
		default:
			return nil
		}
	}
	return nil
}

// localNamedType returns the defined type that tn names in side, or nil if tn
// is not the name of a defined type in this package.
func localNamedType(tn *typeName, side *API) *namedType {
	if tn.kind != nameLocal {
		return nil
	}
	return side.namedTypeFor(tn.name)
}

func (it *interfaceType) equal(other syntaxType, env *changeEnv) bool {
	o, ok := other.(*interfaceType)
	if !ok {
		return false
	}
	fi := it.flatten(env.oldAPI())
	fo := o.flatten(env.newAPI())
	if len(fi.methods) != len(fo.methods) {
		return false
	}
	for name, sig := range fi.methods {
		osig, ok := fo.methods[name]
		if !ok || !typesEqual(sig, osig, env) {
			return false
		}
	}
	return typeSetsEqual(fi.embeds, fo.embeds, env)
}

// changes returns all breaking and call-compatible changes between old and new.
// Both are flattened first (see [interfaceType.flatten]), so moving a method
// into or out of an embedded interface defined in this package is not a change.
//
// TODO: report changes to the embedded elements that cannot be inlined.
func (old *interfaceType) changes(newType syntaxType, env *changeEnv) iter.Seq2[string, ChangeKind] {
	return func(yield func(string, ChangeKind) bool) {
		newU := resolveAliases(newType, env.newAPI())
		newi, ok := newU.(*interfaceType)
		if !ok {
			if !typesEqual(old, newType, env) {
				yield("", ChangeBreaking)
			}
			return
		}
		oldF := old.flatten(env.oldAPI())
		newF := newi.flatten(env.newAPI())
		for name, oldSig := range oldF.methods {
			if !ast.IsExported(name) {
				continue
			}
			newSig, ok := newF.methods[name]
			if !ok {
				// It's a breaking change to remove a method.
				if !yield(name, ChangeBreaking) {
					return
				}
				continue
			}
			for _, kind := range typeChanges(oldSig, newSig, env) {
				if !oldF.unexported && kind == ChangeCallCompatible {
					// If the interface doesn't have an unexported method, then other packages
					// can implement its methods, not just call them. Thus even if a method signature
					// changes call-compatibly, that's still a breaking change.
					kind = ChangeBreaking
				}
				if !yield(name, kind) {
					return
				}
			}
		}
		if !oldF.unexported {
			// Adding any method, exported or not, to an interface without an unexported
			// method is a breaking change.
			for name := range newF.methods {
				if _, ok := oldF.methods[name]; !ok {
					if !yield(name, ChangeBreaking) {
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
		fields := appendExportedFields(st, bctx.defs, bctx.imports, 0, nil, map[*ast.StructType]bool{st: true})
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
			// structs are built with their own file's imports and without those
			// type parameters.
			var stype syntaxType
			if f.depth == 0 {
				stype = topTypes[f.name]
			} else {
				stype = newType(f.typeExpr, buildCtx{defs: bctx.defs, imports: f.imports})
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
	imports  map[string]string
	depth    int
}

// appendExportedFields appends all the exported fields of st to fields.
// It descends into embedded structs, preserving each embedded alias's written
// field name while following local alias chains to locate promoted fields.
func appendExportedFields(st *ast.StructType, defs *defs, imports map[string]string, depth int, fields []*field, seen map[*ast.StructType]bool) []*field {
	for _, f := range st.Fields.List {
		doc := cleanDoc(f.Doc)
		if len(f.Names) == 0 { // embedded field
			name, hasSel := baseTypeName(f.Type)
			if ast.IsExported(name) {
				fields = append(fields, &field{name, doc, f.Type, imports, depth})
			}
			// Exported or not, an embedded local struct's exported fields may be visible.
			if !hasSel {
				if embeddedSt, embImports := defs.embeddedStruct(name); embeddedSt != nil {
					if !seen[embeddedSt] {
						seen[embeddedSt] = true
						fields = appendExportedFields(embeddedSt, defs, embImports, depth+1, fields, seen)
						delete(seen, embeddedSt)
					}
				}
			}
		} else {
			for _, name := range f.Names {
				if name.IsExported() {
					fields = append(fields, &field{name.Name, doc, f.Type, imports, depth})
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
func (s *structType) equal(other syntaxType, env *changeEnv) bool {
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
		if !typesEqual(f1.typ, f2.typ, env) {
			return false
		}
	}
	return true
}

// changes returns all breaking and call-compatible changes between old and new.
func (old *structType) changes(newType syntaxType, env *changeEnv) iter.Seq2[string, ChangeKind] {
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
		newU := resolveAliases(newType, env.newAPI())
		news, ok := newU.(*structType)
		if !ok {
			if !typesEqual(old, newType, env) {
				yield("", ChangeBreaking)
			}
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

		for name, kind := range old.topLevelFields.changes(news.topLevelFields, env) {
			if !yld(name, kind) {
				return
			}
		}
		for name, kind := range old.selectableFields.changes(news.selectableFields, env) {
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

// newNamedType constructs a namedType from an ast.TypeSpec and its file imports.
func newNamedType(ts *ast.TypeSpec, imports map[string]string, defs *defs) *namedType {
	name := ts.Name.Name
	methods := newSymbolSet()
	valueMethodNames := map[string]bool{}
	for _, md := range defs.methodsFor(name) {
		methods.add(md.decl.Name.Name, cleanDoc(md.decl.Doc), token.ILLEGAL, newMethodType(md, defs))
		if isPointerReceiver(md.decl.Recv) {
			delete(valueMethodNames, md.decl.Name.Name)
		} else {
			valueMethodNames[md.decl.Name.Name] = true
		}
	}
	bctx := buildCtx{
		defs:       defs,
		imports:    imports,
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
func newMethodType(md methodDef, defs *defs) *funcType {
	bctx := buildCtx{
		defs:       defs,
		imports:    md.imports,
		typeParams: receiverTypeParamMap(md.decl.Recv),
	}
	return newFuncType(md.decl.Type, bctx)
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
func (n *namedType) equal(other syntaxType, env *changeEnv) bool {
	o, ok := other.(*namedType)
	return ok && n == o
}

// isExternalAliasTarget reports whether expanded target u refers to a type in an
// imported external package (either pkg.T or pkg.G[...]). For generic type
// aliases (numTypeParams > 0), u must be an instantiation pkg.G[...].
func isExternalAliasTarget(u syntaxType, numTypeParams int) bool {
	switch x := u.(type) {
	case *typeName:
		return numTypeParams == 0 && x.kind == nameExternal
	case *instanceType:
		tn, ok := x.base.(*typeName)
		return ok && tn.kind == nameExternal
	}
	return false
}

// localDefinedTarget reports whether expanded target u directly names a local
// type in the same package (T when numTypeParams == 0, or T[#0, #1, ...] when
// numTypeParams > 0).
func localDefinedTarget(u syntaxType, numTypeParams int) (string, bool) {
	if numTypeParams == 0 {
		tn, ok := u.(*typeName)
		if !ok || tn.kind != nameLocal {
			return "", false
		}
		return tn.name, true
	}
	inst, ok := u.(*instanceType)
	if !ok || len(inst.args) != numTypeParams {
		return "", false
	}
	tn, ok := inst.base.(*typeName)
	if !ok || tn.kind != nameLocal {
		return "", false
	}
	for i, arg := range inst.args {
		tp, ok := arg.(*typeParamType)
		if !ok || tp.index != i {
			return "", false
		}
	}
	return tn.name, true
}

// changes returns all breaking and call-compatible changes between old and new.
// A named type can change if its underlying type changes, or if its methods change.
func (old *namedType) changes(newType syntaxType, env *changeEnv) iter.Seq2[string, ChangeKind] {
	return func(yield func(string, ChangeKind) bool) {
		if newa, ok := newType.(*aliasType); ok {
			// A defined type turned into an alias (e.g. moving a type out to another
			// package via `type T = other.T`, or renaming inside this package via
			// `type New struct{...}; type T = New`).
			if !typesSliceEqual(old.typeParams, newa.typeParams, env) {
				yield("", ChangeBreaking)
				return
			}
			u := resolveAliases(newa.target, env.newAPI())
			if isExternalAliasTarget(u, len(newa.typeParams)) {
				return
			}
			if name, ok := localDefinedTarget(u, len(newa.typeParams)); ok {
				if target := env.newAPI().namedTypeFor(name); target != nil {
					for k, v := range old.changes(target, env) {
						if !yield(k, v) {
							return
						}
					}
					return
				}
			}
			yield("", ChangeBreaking)
			return
		}
		newn, ok := newType.(*namedType)
		if !ok {
			yield("", ChangeBreaking)
			return
		}

		if !typesSliceEqual(old.typeParams, newn.typeParams, env) {
			if !yield("", ChangeBreaking) {
				return
			}
		}

		for k, v := range changeUnderlying(old.underlying, newn.underlying, env) {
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
		for k, v := range old.methods.changes(newn.methods, env) {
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
func changeUnderlying(oldType, newType syntaxType, env *changeEnv) iter.Seq2[string, ChangeKind] {
	return func(yield func(string, ChangeKind) bool) {
		oldU := resolveAliases(oldType, env.oldAPI())
		newU := resolveAliases(newType, env.newAPI())
		_, isFuncType := oldU.(*funcType)
		for k, kind := range typeChanges(oldU, newU, env) {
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

func newAliasType(ts *ast.TypeSpec, imports map[string]string, defs *defs) *aliasType {
	bctx := buildCtx{
		defs:       defs,
		imports:    imports,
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
func (a *aliasType) equal(other syntaxType, env *changeEnv) bool {
	o, ok := other.(*aliasType)
	return ok && typesSliceEqual(a.typeParams, o.typeParams, env) && typesEqual(a.target, o.target, env)
}

// changes returns all breaking and call-compatible changes between old and new.
func (old *aliasType) changes(newType syntaxType, env *changeEnv) iter.Seq2[string, ChangeKind] {
	return func(yield func(string, ChangeKind) bool) {
		if newn, ok := newType.(*namedType); ok {
			// An alias turned into a defined type (e.g. moving a type in from another
			// package, or dropping a same-package indirection alias).
			if !typesSliceEqual(old.typeParams, newn.typeParams, env) {
				yield("", ChangeBreaking)
				return
			}
			u := resolveAliases(old.target, env.oldAPI())
			if isExternalAliasTarget(u, len(old.typeParams)) {
				return
			}
			if name, ok := localDefinedTarget(u, len(old.typeParams)); ok {
				if target := env.oldAPI().namedTypeFor(name); target != nil {
					for k, v := range target.changes(newn, env) {
						if !yield(k, v) {
							return
						}
					}
					return
				}
			}
			yield("", ChangeBreaking)
			return
		}
		newa, ok := newType.(*aliasType)
		if !ok {
			yield("", ChangeBreaking)
			return
		}
		if !typesSliceEqual(old.typeParams, newa.typeParams, env) {
			yield("", ChangeBreaking)
			return
		}
		oldTarget := resolveAliases(old.target, env.oldAPI())
		newTarget := resolveAliases(newa.target, env.newAPI())
		for k, kind := range typeChanges(oldTarget, newTarget, env) {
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
