// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package breakings

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"slices"
	"testing"
)

// parseType parses src as a Go type or declaration and returns its syntaxType.
func parseType(t *testing.T, src string) syntaxType {
	t.Helper()
	expr, err := parser.ParseExpr(src)
	if err == nil {
		return newType(expr, buildCtx{})
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", "package p\n"+src, 0)
	if err != nil {
		t.Fatalf("parsing %s: %v", src, err)
	}
	switch d := f.Decls[0].(type) {
	case *ast.FuncDecl:
		return newType(d.Type, buildCtx{})
	case *ast.GenDecl:
		spec := d.Specs[0].(*ast.TypeSpec)
		return newType(spec.Type, buildCtx{})
	default:
		t.Fatalf("unknown decl %T", d)
		panic("unreachable")
	}
}

// maxChange returns the maximal change between two syntaxTypes.
func maxChange(old, new syntaxType) ChangeKind {
	res := ChangeOther
	for _, kind := range old.changes(new, nil) {
		if kind == ChangeBreaking {
			return ChangeBreaking
		}
		if kind == ChangeCallCompatible {
			res = ChangeCallCompatible
		}
	}
	return res
}

func typeStrings(ts []syntaxType) []string {
	if len(ts) == 0 {
		return nil
	}
	res := make([]string, len(ts))
	for i, t := range ts {
		res[i] = t.String()
	}
	return res
}

func TestTypeNameChanges(t *testing.T) {
	testCases := []struct {
		name string
		old  syntaxType
		new  syntaxType
		want ChangeKind
	}{
		{
			name: "same",
			old:  parseType(t, "int"),
			new:  parseType(t, "int"),
			want: ChangeOther,
		},
		{
			name: "different",
			old:  parseType(t, "int"),
			new:  parseType(t, "string"),
			want: ChangeBreaking,
		},
		{
			name: "both empty",
			old:  newType(nil, buildCtx{}),
			new:  newType(nil, buildCtx{}),
			want: ChangeOther,
		},
	}

	t.Run("change", func(t *testing.T) {
		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				got := maxChange(tc.old, tc.new)
				if got != tc.want {
					t.Errorf("%s: change = %v, want %v", tc.name, got, tc.want)
				}
			})
		}

		// non-*typeName should return changeBreaking
		ft := &funcType{}
		s := parseType(t, "int")
		if got := maxChange(s, ft); got != ChangeBreaking {
			t.Errorf("expected change(s, funcType) to be changeBreaking, got %v", got)
		}
	})
}

func TestFuncType(t *testing.T) {
	parseFuncType := func(src string) *ast.FuncType {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "p.go", "package p\n"+src, 0)
		if err != nil {
			t.Fatalf("parser.ParseFile(%q): %v", src, err)
		}
		return f.Decls[0].(*ast.FuncDecl).Type
	}

	testCases := []struct {
		name           string
		decl           string
		wantTypeParams []string
		wantParams     []string
		wantResults    []string
		wantVariadic   bool
	}{
		{
			name:           "empty",
			decl:           "func f()",
			wantTypeParams: nil,
			wantParams:     nil,
			wantResults:    nil,
			wantVariadic:   false,
		},
		{
			name:           "basic",
			decl:           "func f(a, b int) (bool, error)",
			wantTypeParams: nil,
			wantParams:     []string{"int", "int"},
			wantResults:    []string{"bool", "error"},
			wantVariadic:   false,
		},
		{
			name:           "variadic",
			decl:           "func f(a int, b ...string)",
			wantTypeParams: nil,
			wantParams:     []string{"int", "...string"},
			wantResults:    nil,
			wantVariadic:   true,
		},
		{
			name:           "generic",
			decl:           "func f[T any, U ~int](x T, y ...U) T",
			wantTypeParams: []string{"any", "~int"},
			wantParams:     []string{"#0", "...#1"},
			wantResults:    []string{"#0"},
			wantVariadic:   true,
		},
		{
			name:           "blank and named",
			decl:           "func f(_, _ int) (err error)",
			wantTypeParams: nil,
			wantParams:     []string{"int", "int"},
			wantResults:    []string{"error"},
			wantVariadic:   false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ft := newFuncType(parseFuncType(tc.decl), buildCtx{})
			if got := typeStrings(ft.typeParams); !slices.Equal(got, tc.wantTypeParams) {
				t.Errorf("newFuncType(%q).typeParams = %v, want %v", tc.decl, got, tc.wantTypeParams)
			}
			if got := typeStrings(ft.params); !slices.Equal(got, tc.wantParams) {
				t.Errorf("newFuncType(%q).params = %v, want %v", tc.decl, got, tc.wantParams)
			}
			if got := typeStrings(ft.results); !slices.Equal(got, tc.wantResults) {
				t.Errorf("newFuncType(%q).results = %v, want %v", tc.decl, got, tc.wantResults)
			}
			if ft.variadic != tc.wantVariadic {
				t.Errorf("newFuncType(%q).variadic = %v, want %v", tc.decl, ft.variadic, tc.wantVariadic)
			}
		})
	}

	t.Run("equal", func(t *testing.T) {
		ft1 := newFuncType(parseFuncType("func f(a, b int) bool"), buildCtx{})
		ft2 := newFuncType(parseFuncType("func g(x, y int) bool"), buildCtx{})
		ft3 := newFuncType(parseFuncType("func h(x int, y string) bool"), buildCtx{})

		if !ft1.equal(ft2, nil) {
			t.Errorf("expected ft1 (%+v) and ft2 (%+v) to be equal", ft1, ft2)
		}
		if ft1.equal(ft3, nil) {
			t.Errorf("expected ft1 (%+v) and ft3 (%+v) to NOT be equal", ft1, ft3)
		}

		// different typeParams should not be equal
		ftDiffTypeParams := &funcType{
			typeParams: []syntaxType{&typeName{kind: nameUniverse, name: "any"}},
			params:     ft1.params,
			results:    ft1.results,
		}
		if ft1.equal(ftDiffTypeParams, nil) {
			t.Errorf("expected ft1 (%+v) and ftDiffTypeParams (%+v) to NOT be equal", ft1, ftDiffTypeParams)
		}

		// non-*funcType should return false
		st := newType(ast.NewIdent("int"), buildCtx{})
		if ft1.equal(st, nil) {
			t.Errorf("expected ft1.equal(typeName) to be false")
		}
	})

	t.Run("change", func(t *testing.T) {
		testCases := []struct {
			name    string
			oldDecl string
			newDecl string
			want    ChangeKind
		}{
			{
				name:    "same",
				oldDecl: "func f(a int, b string) bool",
				newDecl: "func f(a int, b string) bool",
				want:    ChangeOther,
			},
			{
				name:    "same variadic",
				oldDecl: "func f(a int, b ...string) bool",
				newDecl: "func f(a int, b ...string) bool",
				want:    ChangeOther,
			},
			{
				name:    "add variadic",
				oldDecl: "func f(a int, b string) bool",
				newDecl: "func f(a int, b string, c ...bool) bool",
				want:    ChangeCallCompatible,
			},
			{
				name:    "empty to variadic",
				oldDecl: "func f()",
				newDecl: "func f(x ...int)",
				want:    ChangeCallCompatible,
			},
			{
				name:    "generic add variadic",
				oldDecl: "func f[T any](x T)",
				newDecl: "func f[T any](x T, y ...int)",
				want:    ChangeCallCompatible,
			},
			{
				name:    "change to variadic",
				oldDecl: "func f(a int, b string) bool",
				newDecl: "func f(a int, b ...string) bool",
				want:    ChangeBreaking,
			},
			{
				name:    "change from variadic",
				oldDecl: "func f(a int, b ...string) bool",
				newDecl: "func f(a int, b string) bool",
				want:    ChangeBreaking,
			},
			{
				name:    "add param",
				oldDecl: "func f(a int) bool",
				newDecl: "func f(a int, b int) bool",
				want:    ChangeBreaking,
			},
			{
				name:    "change result",
				oldDecl: "func f(a int) bool",
				newDecl: "func f(a int) string",
				want:    ChangeBreaking,
			},
		}

		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				oldFT := newFuncType(parseFuncType(tc.oldDecl), buildCtx{})
				newFT := newFuncType(parseFuncType(tc.newDecl), buildCtx{})
				got := maxChange(oldFT, newFT)
				if got != tc.want {
					t.Errorf("(%q).change(%q) = %v, want %v", tc.oldDecl, tc.newDecl, got, tc.want)
				}
			})
		}

		// non-*funcType should return changeBreaking
		st := newType(ast.NewIdent("int"), buildCtx{})
		oldFT := newFuncType(parseFuncType("func f()"), buildCtx{})
		if got := maxChange(oldFT, st); got != ChangeBreaking {
			t.Errorf("expected change(oldFT, typeName) to be changeBreaking, got %v", got)
		}
	})
}

func TestUnknownType(t *testing.T) {
	unknown := newType(nil, buildCtx{})
	others := []syntaxType{
		parseType(t, "int"),
		parseType(t, "pkg.T"),
		parseType(t, "*[]map[string]int"),
		parseType(t, "func(int) bool"),
		parseType(t, "struct{ X int }"),
		parseType(t, "interface{ M() }"),
		&untypedType{kind: "int"},
		newType(nil, buildCtx{}),
	}
	for _, o := range others {
		if !typesEqual(unknown, o, nil) || !typesEqual(o, unknown, nil) {
			t.Errorf("typesEqual(?, %s) = false, want true", o)
		}
		for k, c := range typeChanges(unknown, o, nil) {
			t.Errorf("typeChanges(?, %s) yielded %q: %v, want none", o, k, c)
		}
		for k, c := range typeChanges(o, unknown, nil) {
			t.Errorf("typeChanges(%s, ?) yielded %q: %v, want none", o, k, c)
		}
	}
	// Nested unknowns match too.
	str := &typeName{kind: nameUniverse, name: "string"}
	a := &mapType{key: str, elem: unknown}
	b := parseType(t, "map[string]int")
	if !typesEqual(a, b, nil) {
		t.Errorf("typesEqual(%s, %s) = false, want true", a, b)
	}
	c := parseType(t, "map[int]int")
	if typesEqual(a, c, nil) {
		t.Errorf("typesEqual(%s, %s) = true, want false", a, c)
	}
}

func TestNewTypeIdent(t *testing.T) {
	expr, err := parser.ParseExpr("int")
	if err != nil {
		t.Fatalf("parser.ParseExpr: %v", err)
	}
	st := newType(expr, buildCtx{})
	if got, want := st.String(), "int"; got != want {
		t.Errorf("newType: got %q, want %q", got, want)
	}
}

func TestTypesEqual(t *testing.T) {
	testCases := []struct {
		name string
		a, b string
		want bool
	}{
		// Basic and universe names.
		{"same ident", "int", "int", true},
		{"different ident", "int", "string", false},
		{"qualified same", "io.Reader", "io.Reader", true},
		{"qualified different name", "io.Reader", "io.Writer", false},
		{"qualified different package", "a.T", "b.T", false},
		{"local vs qualified", "T", "pkg.T", false},
		{"parens ignored", "(int)", "int", true},

		// Composite types.
		{"pointer", "*int", "*int", true},
		{"pointer vs value", "*int", "int", false},
		{"slice vs array", "[]int", "[2]int", false},
		{"array length", "[2]int", "[3]int", false},
		{"map", "map[string]int", "map[string]int", true},
		{"map key differs", "map[string]int", "map[int]int", false},
		{"chan direction", "chan int", "<-chan int", false},
		{"chan same", "chan<- int", "chan<- int", true},
		{"instance", "T[int]", "T[int]", true},
		{"instance args differ", "T[int]", "T[string]", false},
		{"instance arity differs", "T[int]", "T[int, string]", false},

		// Functions: names don't matter, variadic is part of the last param type.
		{"func param names ignored", "func(a, b int) bool", "func(x int, y int) bool", true},
		{"func variadic vs slice", "func(...int)", "func([]int)", false},
		{"func results differ", "func() int", "func() string", false},
		{"func results count differs", "func() int", "func() (int, error)", false},

		// Inline structs: order, names, tags, unexported, and embedded all matter.
		{"struct same", "struct{ X int; Y string }", "struct{ X int; Y string }", true},
		{"struct field order", "struct{ X int; Y string }", "struct{ Y string; X int }", false},
		{"struct field renamed", "struct{ X int }", "struct{ Y int }", false},
		{"struct field added", "struct{ X int }", "struct{ X int; Y int }", false},
		{"struct unexported field type", "struct{ x int }", "struct{ x string }", false},
		{"struct tag same", "struct{ X int `json:\"x\"` }", "struct{ X int `json:\"x\"` }", true},
		{"struct tag raw vs interpreted", "struct{ X int `json:\"x\"` }", "struct{ X int \"json:\\\"x\\\"\" }", true},
		{"struct tag differs", "struct{ X int `json:\"x\"` }", "struct{ X int `json:\"y\"` }", false},
		{"struct tag added", "struct{ X int }", "struct{ X int `json:\"x\"` }", false},
		{"struct embedded vs named", "struct{ T }", "struct{ T T }", false},
		{"struct embedded same", "struct{ T; *U }", "struct{ T; *U }", true},
		{"struct embedded pointer differs", "struct{ T }", "struct{ *T }", false},

		// Inline interfaces: method order doesn't matter; inline embeds flatten.
		{"interface method order", "interface{ A(); B() }", "interface{ B(); A() }", true},
		{"interface method signature", "interface{ A(int) }", "interface{ A(string) }", false},
		{"interface method added", "interface{ A() }", "interface{ A(); B() }", false},
		{"interface unexported method", "interface{ A(); m() }", "interface{ A() }", false},
		{"interface inline embed flattened", "interface{ interface{ A() }; B() }", "interface{ A(); B() }", true},
		{"interface inline embed duplicate", "interface{ A(); interface{ A() } }", "interface{ A() }", true},
		{"interface embedded named order", "interface{ io.Reader; io.Writer }", "interface{ io.Writer; io.Reader }", true},
		{"interface embedded named differs", "interface{ io.Reader }", "interface{ io.Writer }", false},
		{"interface embedded named vs method", "interface{ io.Reader }", "interface{ Read([]byte) (int, error) }", false},

		// Unions and approximation terms.
		{"union order", "int | string", "string | int", true},
		{"union duplicate", "int | int | string", "int | string", true},
		{"union term differs", "int | string", "int | bool", false},
		{"union approx vs exact", "~int | string", "int | string", false},
		{"approx same", "~[]byte", "~[]byte", true},
		{"approx nested paren", "(int | string) | bool", "int | (string | bool)", true},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			a := parseType(t, tc.a)
			b := parseType(t, tc.b)
			if got := typesEqual(a, b, nil); got != tc.want {
				t.Errorf("typesEqual(%s, %s) = %t, want %t", tc.a, tc.b, got, tc.want)
			}
			if got := typesEqual(b, a, nil); got != tc.want {
				t.Errorf("typesEqual(%s, %s) = %t, want %t (symmetry)", tc.b, tc.a, got, tc.want)
			}
		})
	}

	t.Run("generic func type params", func(t *testing.T) {
		same := []string{
			"func f[T any](x T) T",
			"func g[U any](y U) U",
		}
		a := parseType(t, same[0])
		b := parseType(t, same[1])
		if !typesEqual(a, b, nil) {
			t.Errorf("typesEqual(%q, %q) = false, want true", same[0], same[1])
		}
		c := parseType(t, "func h[T any, U any](x T, y U) U")
		if typesEqual(a, c, nil) {
			t.Errorf("typesEqual(%q, %q) = true, want false", same[0], "func h[T any, U any](x T, y U) U")
		}
		d := parseType(t, "func k[T comparable](x T) T")
		if typesEqual(a, d, nil) {
			t.Errorf("typesEqual(%q, %q) = true, want false (constraint)", same[0], "func k[T comparable](x T) T")
		}
	})
}

func TestSymbolSetChange(t *testing.T) {
	oldSet := newSymbolSet()
	oldSet.add("Removed", "", token.VAR, newType(ast.NewIdent("int"), buildCtx{}))
	oldSet.add("Unchanged", "", token.VAR, newType(ast.NewIdent("string"), buildCtx{}))
	oldSet.add("ChangedBreaking", "", token.VAR, newType(ast.NewIdent("int"), buildCtx{}))
	oldSet.add("ChangedCompatible", "", token.FUNC, parseType(t, "func ChangedCompatible(x int)"))

	newSet := newSymbolSet()
	newSet.add("Unchanged", "", token.VAR, newType(ast.NewIdent("string"), buildCtx{}))
	newSet.add("ChangedBreaking", "", token.VAR, newType(ast.NewIdent("bool"), buildCtx{}))
	newSet.add("ChangedCompatible", "", token.FUNC, parseType(t, "func ChangedCompatible(x int, y ...string)"))
	newSet.add("Added", "", token.VAR, newType(ast.NewIdent("float64"), buildCtx{}))

	want := map[string]ChangeKind{
		"Removed":           ChangeBreaking,
		"ChangedBreaking":   ChangeBreaking,
		"ChangedCompatible": ChangeCallCompatible,
	}

	got := maps.Collect(oldSet.changes(newSet, nil))
	if !maps.Equal(got, want) {
		t.Errorf("oldSet.changes(newSet) = %v, want %v", got, want)
	}
}

func TestInterfaceType(t *testing.T) {
	testCases := []struct {
		name string
		old  syntaxType
		new  syntaxType
		want map[string]ChangeKind
	}{
		{
			name: "empty to empty",
			old:  parseType(t, "interface{}"),
			new:  parseType(t, "interface{}"),
			want: nil,
		},
		{
			name: "same method",
			old:  parseType(t, "interface{ M() }"),
			new:  parseType(t, "interface{ M() }"),
			want: nil,
		},
		{
			name: "add exported method to interface without unexported method",
			old:  parseType(t, "interface{ M() }"),
			new:  parseType(t, "interface{ M(); Added() }"),
			want: map[string]ChangeKind{"Added": ChangeBreaking},
		},
		{
			name: "add exported method to interface with unexported method",
			old:  parseType(t, "interface{ M(); m() }"),
			new:  parseType(t, "interface{ M(); Added(); m() }"),
			want: nil,
		},
		{
			name: "add unexported method to interface without unexported method",
			old:  parseType(t, "interface{ A() }"),
			new:  parseType(t, "interface{ A(); m() }"),
			want: map[string]ChangeKind{"m": ChangeBreaking},
		},
		{
			name: "add unexported method to interface with unexported method",
			old:  parseType(t, "interface{ A(); m() }"),
			new:  parseType(t, "interface{ A(); m(); m2() }"),
			want: nil,
		},
		{
			name: "call-compatible change to interface without unexported method",
			old:  parseType(t, "interface{ ChangedCompatible(x int) }"),
			new:  parseType(t, "interface{ ChangedCompatible(x int, y ...string) }"),
			want: map[string]ChangeKind{"ChangedCompatible": ChangeBreaking},
		},
		{
			name: "call-compatible change to interface with unexported method",
			old:  parseType(t, "interface{ ChangedCompatible(x int); m() }"),
			new:  parseType(t, "interface{ ChangedCompatible(x int, y ...string); m() }"),
			want: map[string]ChangeKind{"ChangedCompatible": ChangeCallCompatible},
		},
		{
			name: "remove method",
			old:  parseType(t, "interface{ M(); Removed() }"),
			new:  parseType(t, "interface{ M() }"),
			want: map[string]ChangeKind{"Removed": ChangeBreaking},
		},
		{
			name: "change method signature breaking",
			old:  parseType(t, "interface{ M(x int) }"),
			new:  parseType(t, "interface{ M(x string) }"),
			want: map[string]ChangeKind{"M": ChangeBreaking},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := maps.Collect(tc.old.changes(tc.new, nil))
			if !maps.Equal(got, tc.want) {
				t.Errorf("%s: changes = %v, want %v", tc.name, got, tc.want)
			}
		})
	}

	t.Run("non-*interfaceType returns changeBreaking", func(t *testing.T) {
		it := parseType(t, "interface{ M() }")
		st := newType(ast.NewIdent("int"), buildCtx{})
		got := maps.Collect(it.changes(st, nil))
		want := map[string]ChangeKind{"": ChangeBreaking}
		if !maps.Equal(got, want) {
			t.Errorf("changes(it, typeName) = %v, want %v", got, want)
		}
	})
}

func TestStructType(t *testing.T) {
	testCases := []struct {
		name    string
		src     string
		wantTop []string
		wantSel []string
	}{
		{
			name:    "empty",
			src:     `type S struct{}`,
			wantTop: nil,
			wantSel: nil,
		},
		{
			name:    "top-level exported fields",
			src:     `type S struct { A int; B string }`,
			wantTop: []string{"A", "B"},
			wantSel: []string{"A", "B"},
		},
		{
			name:    "unexported fields ignored",
			src:     `type S struct { a int; B string; c bool }`,
			wantTop: []string{"B"},
			wantSel: []string{"B"},
		},
		{
			name:    "multiple names in single field",
			src:     `type S struct { A, B int; c, D string }`,
			wantTop: []string{"A", "B", "D"},
			wantSel: []string{"A", "B", "D"},
		},
		{
			name: "simple embedded struct",
			src: `
type E struct { X int; y bool }
type S struct { E; A string }`,
			wantTop: []string{"A", "E"},
			wantSel: []string{"A", "E", "X"},
		},
		{
			name: "embedded unexported struct with exported fields",
			src: `
type e struct { X int }
type S struct { e; A string }`,
			wantTop: []string{"A"},
			wantSel: []string{"A", "X"},
		},
		{
			name: "embedded non-struct type",
			src: `
type MyInt int
type S struct { MyInt; A string }`,
			wantTop: []string{"A", "MyInt"},
			wantSel: []string{"A", "MyInt"},
		},
		{
			name:    "embedded external package type",
			src:     `type S struct { pkg.T; A string }`,
			wantTop: []string{"A", "T"},
			wantSel: []string{"A", "T"},
		},
		{
			name: "shadowing depth 0 over depth 1",
			src: `
type E struct { A int; B int }
type S struct { A string; E }`,
			wantTop: []string{"A", "E"},
			wantSel: []string{"A", "B", "E"},
		},
		{
			name: "shadowing depth 1 over depth 2",
			src: `
type Inner struct { X int; Y int }
type Mid struct { Inner; X string }
type S struct { Mid }`,
			wantTop: []string{"Mid"},
			wantSel: []string{"Inner", "Mid", "X", "Y"},
		},
		{
			name: "duplicate at depth 1",
			src: `
type E1 struct { A int; B int }
type E2 struct { B int; C int }
type S struct { E1; E2 }`,
			wantTop: []string{"E1", "E2"},
			wantSel: []string{"A", "C", "E1", "E2"},
		},
		{
			name: "duplicate at depth 1 invalidates unique at depth 2",
			src: `
type E1 struct { X int }
type E2 struct { X int }
type Inner struct { X int; Y int }
type Mid struct { Inner }
type S struct { E1; E2; Mid }`,
			wantTop: []string{"E1", "E2", "Mid"},
			wantSel: []string{"E1", "E2", "Inner", "Mid", "Y"},
		},
		{
			name: "duplicate at depth 1 does not invalidate depth 0",
			src: `
type E1 struct { A int }
type E2 struct { A int }
type S struct { A string; E1; E2 }`,
			wantTop: []string{"A", "E1", "E2"},
			wantSel: []string{"A", "E1", "E2"},
		},
		{
			name: "duplicate at depth 2",
			src: `
type Inner1 struct { X int }
type Inner2 struct { X int }
type Mid1 struct { Inner1 }
type Mid2 struct { Inner2 }
type S struct { Mid1; Mid2 }`,
			wantTop: []string{"Mid1", "Mid2"},
			wantSel: []string{"Inner1", "Inner2", "Mid1", "Mid2"},
		},
		{
			name: "diamond embedding",
			src: `
type Base struct { A int; B int }
type D1 struct { Base; C int }
type D2 struct { Base; D int }
type S struct { D1; D2 }`,
			wantTop: []string{"D1", "D2"},
			wantSel: []string{"C", "D", "D1", "D2"},
		},
		{
			name: "cycle",
			src: `
type A struct { *B }
type B struct { *A }
type S struct { A }`,
			wantTop: []string{"A"},
			wantSel: []string{"A", "B"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "p.go", "package p\n"+tc.src, 0)
			if err != nil {
				t.Fatalf("parser.ParseFile: %v", err)
			}
			defs, err := newDefs([]*ast.File{f})
			if err != nil {
				t.Fatalf("newDefs: %v", err)
			}
			td, ok := defs.types["S"]
			if !ok {
				t.Fatalf("type S not found")
			}
			st, ok := td.spec.Type.(*ast.StructType)
			if !ok {
				t.Fatalf("type S is not a struct: %T", td.spec.Type)
			}
			got := newStructType(st, buildCtx{defs: defs, imports: td.imports})
			gotTop := symbolNames(got.topLevelFields)
			gotSel := symbolNames(got.selectableFields)
			if !slices.Equal(gotTop, tc.wantTop) {
				t.Errorf("topLevelFields = %v, want %v", gotTop, tc.wantTop)
			}
			if !slices.Equal(gotSel, tc.wantSel) {
				t.Errorf("selectableFields = %v, want %v", gotSel, tc.wantSel)
			}
		})
	}
}

func symbolNames(s *symbolSet) []string {
	if s == nil || len(s.symbols) == 0 {
		return nil
	}
	var names []string
	for name := range s.symbols {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func TestStructTypeChange(t *testing.T) {
	testCases := []struct {
		name string
		old  string
		new  string
		want map[string]ChangeKind
	}{
		{
			name: "equal",
			old:  "struct{ A int }",
			new:  "struct{ A int }",
			want: nil,
		},
		{
			name: "empty to empty",
			old:  "struct{}",
			new:  "struct{}",
			want: nil,
		},
		{
			name: "field added (empty to A)",
			old:  "struct{}",
			new:  "struct{ A int }",
			want: nil,
		},
		{
			name: "field added (A to AB)",
			old:  "struct{ A int }",
			new:  "struct{ A int; B string }",
			want: nil,
		},
		{
			name: "field removed (AB to A)",
			old:  "struct{ A int; B string }",
			new:  "struct{ A int }",
			want: map[string]ChangeKind{"B": ChangeBreaking},
		},
		{
			name: "field removed (A to empty)",
			old:  "struct{ A int }",
			new:  "struct{}",
			want: map[string]ChangeKind{"A": ChangeBreaking},
		},
		{
			name: "field type changed (A int to A string)",
			old:  "struct{ A int }",
			new:  "struct{ A string }",
			want: map[string]ChangeKind{"A": ChangeBreaking},
		},
		{
			name: "field renamed / replaced (A to B)",
			old:  "struct{ A int }",
			new:  "struct{ B string }",
			want: map[string]ChangeKind{"A": ChangeBreaking},
		},
		{
			name: "field call-compatible changed",
			old:  "struct{ F func(x int) }",
			new:  "struct{ F func(x int, y ...string) }",
			want: map[string]ChangeKind{"F": ChangeBreaking},
		},
		{
			name: "field call-compatible and breaking changed",
			old:  "struct{ F func(x int); A int }",
			new:  "struct{ F func(x int, y ...string); A string }",
			want: map[string]ChangeKind{"A": ChangeBreaking, "F": ChangeBreaking},
		},
		{
			name: "unexported fields ignored",
			old:  "struct{ a int }",
			new:  "struct{ a string }",
			want: nil,
		},
		{
			name: "embedded field unchanged",
			old:  "struct{ T }",
			new:  "struct{ T }",
			want: nil,
		},
		{
			name: "embedded field added",
			old:  "struct{}",
			new:  "struct{ T }",
			want: nil,
		},
		{
			name: "embedded field removed",
			old:  "struct{ T }",
			new:  "struct{}",
			want: map[string]ChangeKind{"T": ChangeBreaking},
		},
		{
			name: "non-*structType",
			old:  "struct{ A int }",
			new:  "int",
			want: map[string]ChangeKind{"": ChangeBreaking},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := maps.Collect(parseType(t, tc.old).changes(parseType(t, tc.new), nil))
			if !maps.Equal(got, tc.want) {
				t.Errorf("%s: changes = %v, want %v", tc.name, got, tc.want)
			}
		})
	}

	t.Run("selectable fields", func(t *testing.T) {
		testCases := []struct {
			name string
			old  string
			new  string
			want map[string]ChangeKind
		}{
			{
				name: "embedded struct field removed",
				old: `
type E struct { X int }
type S struct { E }
`,
				new: `
type E struct {}
type S struct { E }
`,
				want: map[string]ChangeKind{"X": ChangeBreaking},
			},
			{
				name: "embedded struct field type changed",
				old: `
type E struct { X int }
type S struct { E }
`,
				new: `
type E struct { X string }
type S struct { E }
`,
				want: map[string]ChangeKind{"X": ChangeBreaking},
			},
			{
				name: "unexported embedded struct field removed",
				old: `
type e struct { X int }
type S struct { e }
`,
				new: `
type e struct {}
type S struct { e }
`,
				want: map[string]ChangeKind{"X": ChangeBreaking},
			},
			{
				name: "embedded struct field becomes ambiguous",
				old: `
type E1 struct { X int }
type S struct { E1 }
`,
				new: `
type E1 struct { X int }
type E2 struct { X int }
type S struct { E1; E2 }
`,
				want: map[string]ChangeKind{"X": ChangeBreaking},
			},
		}

		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				oldST := parseStructType(t, tc.old, "S")
				newST := parseStructType(t, tc.new, "S")
				got := maps.Collect(oldST.changes(newST, nil))
				if !maps.Equal(got, tc.want) {
					t.Errorf("%s: changes = %v, want %v", tc.name, got, tc.want)
				}
			})
		}
	})
}

func parseStructType(t *testing.T, src, typeName string) *structType {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", "package p\n"+src, 0)
	if err != nil {
		t.Fatalf("parser.ParseFile: %v", err)
	}
	defs, err := newDefs([]*ast.File{f})
	if err != nil {
		t.Fatalf("newDefs: %v", err)
	}
	td, ok := defs.types[typeName]
	if !ok {
		t.Fatalf("type %s not found", typeName)
	}
	st, ok := td.spec.Type.(*ast.StructType)
	if !ok {
		t.Fatalf("type %s is not a struct: %T", typeName, td.spec.Type)
	}
	return newStructType(st, buildCtx{defs: defs, imports: td.imports})
}

func TestBaseTypeName(t *testing.T) {
	testCases := []struct {
		expr    string
		want    string
		wantSel bool
	}{
		// Identifiers
		{"T", "T", false},
		{"t", "t", false},
		{"_", "_", false},

		// Qualified identifiers
		{"pkg.T", "T", true},
		{"pkg.t", "t", true},

		// Pointer types
		{"*T", "T", false},
		{"*pkg.T", "T", true},
		{"**T", "T", false},

		// Generic types with single type argument
		{"T[int]", "T", false},
		{"pkg.T[int]", "T", true},
		{"*T[int]", "T", false},
		{"*pkg.T[int]", "T", true},
		{"T[pkg.U]", "T", false},
		{"T[[]int]", "T", false},
		{"T[*int]", "T", false},
		{"T[map[string]int]", "T", false},

		// Generic types with multiple type arguments
		{"T[int, string]", "T", false},
		{"pkg.T[int, string]", "T", true},
		{"*T[int, string]", "T", false},
		{"*pkg.T[int, string]", "T", true},
		{"T[K, V, any]", "T", false},

		// Parenthesized types
		{"(T)", "T", false},
		{"*(T)", "T", false},
		{"(*T)", "T", false},
		{"(pkg.T)", "T", true},
		{"*(pkg.T)", "T", true},
		{"(*pkg.T)", "T", true},
		{"(T[int])", "T", false},
		{"*(T[int])", "T", false},
		{"(*T[int])", "T", false},
		{"*(pkg.T[int, string])", "T", true},
		{"(*pkg.T[int, string])", "T", true},

		// Non-embedded types (should return "")
		{"[]int", "", false},
		{"[10]int", "", false},
		{"map[string]int", "", false},
		{"chan int", "", false},
		{"<-chan int", "", false},
		{"chan<- int", "", false},
		{"func()", "", false},
		{"func(int) bool", "", false},
		{"interface{}", "", false},
		{"struct{}", "", false},
		{"*[]int", "", false},
		{"*[10]int", "", false},
		{"123", "", false},
	}

	for _, tc := range testCases {
		t.Run(tc.expr, func(t *testing.T) {
			expr, err := parser.ParseExpr(tc.expr)
			if err != nil {
				t.Fatalf("parser.ParseExpr(%q): %v", tc.expr, err)
			}
			got, gotSel := baseTypeName(expr)
			if got != tc.want || gotSel != tc.wantSel {
				t.Errorf("baseTypeName(%s) = (%q, %t), want (%q, %t)", tc.expr, got, gotSel, tc.want, tc.wantSel)
			}
		})
	}

	t.Run("nil", func(t *testing.T) {
		if got, gotSel := baseTypeName(nil); got != "" || gotSel {
			t.Errorf("baseTypeName(nil) = (%q, %t), want (\"\", false)", got, gotSel)
		}
	})
}

func parseNamedType(t *testing.T, src, typeName string) *namedType {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", "package p\n"+src, 0)
	if err != nil {
		t.Fatalf("parser.ParseFile(%q): %v", src, err)
	}
	defs, err := newDefs([]*ast.File{f})
	if err != nil {
		t.Fatalf("newDefs: %v", err)
	}
	td := defs.typeFor(typeName)
	if td == nil {
		t.Fatalf("type %s not found", typeName)
	}
	return newNamedType(td.spec, td.imports, defs)
}

func TestNamedType(t *testing.T) {
	t.Run("newNamedType", func(t *testing.T) {
		src := `
type T struct { A int }
func (t T) ValueMethod() {}
func (t *T) PointerMethod() {}
func (t T) unexportedMethod() {}
`
		nt := parseNamedType(t, src, "T")
		if got := symbolNames(nt.methods); !slices.Equal(got, []string{"PointerMethod", "ValueMethod"}) {
			t.Errorf("methods = %v, want [PointerMethod, ValueMethod]", got)
		}
		if !nt.valueMethodNames["ValueMethod"] {
			t.Errorf("expected ValueMethod in valueMethodNames")
		}
		if nt.valueMethodNames["PointerMethod"] {
			t.Errorf("did not expect PointerMethod in valueMethodNames")
		}
		if nt.valueMethodNames["unexportedMethod"] {
			t.Errorf("did not expect unexportedMethod in valueMethodNames")
		}
	})

	testCases := []struct {
		name string
		old  *namedType
		new  syntaxType
		want map[string]ChangeKind
	}{
		{
			name: "identical basic underlying",
			old:  parseNamedType(t, "type T int", "T"),
			new:  parseNamedType(t, "type T int", "T"),
			want: nil,
		},
		{
			name: "different basic underlying",
			old:  parseNamedType(t, "type T int", "T"),
			new:  parseNamedType(t, "type T string", "T"),
			want: map[string]ChangeKind{"": ChangeBreaking},
		},
		{
			name: "identical struct underlying",
			old:  parseNamedType(t, "type T struct { A int }", "T"),
			new:  parseNamedType(t, "type T struct { A int }", "T"),
			want: nil,
		},
		{
			name: "struct field added",
			old:  parseNamedType(t, "type T struct { A int }", "T"),
			new:  parseNamedType(t, "type T struct { A int; B string }", "T"),
			want: nil,
		},
		{
			name: "struct field removed",
			old:  parseNamedType(t, "type T struct { A int; B string }", "T"),
			new:  parseNamedType(t, "type T struct { A int }", "T"),
			want: map[string]ChangeKind{"B": ChangeBreaking},
		},
		{
			name: "identical func underlying",
			old:  parseNamedType(t, "type T func(int)", "T"),
			new:  parseNamedType(t, "type T func(int)", "T"),
			want: nil,
		},
		{
			name: "func underlying call-compatible change is breaking",
			old:  parseNamedType(t, "type T func(int)", "T"),
			new:  parseNamedType(t, "type T func(int, ...string)", "T"),
			want: map[string]ChangeKind{"": ChangeBreaking},
		},
		{
			name: "method unchanged",
			old:  parseNamedType(t, "type T int\nfunc (*T) M() {}", "T"),
			new:  parseNamedType(t, "type T int\nfunc (*T) M() {}", "T"),
			want: nil,
		},
		{
			name: "method added",
			old:  parseNamedType(t, "type T int", "T"),
			new:  parseNamedType(t, "type T int\nfunc (*T) M() {}", "T"),
			want: nil,
		},
		{
			name: "pointer method removed",
			old:  parseNamedType(t, "type T int\nfunc (*T) M() {}", "T"),
			new:  parseNamedType(t, "type T int", "T"),
			want: map[string]ChangeKind{"M": ChangeBreaking},
		},
		{
			name: "value method removed",
			old:  parseNamedType(t, "type T int\nfunc (T) M() {}", "T"),
			new:  parseNamedType(t, "type T int", "T"),
			want: map[string]ChangeKind{"M": ChangeBreaking},
		},
		{
			name: "method signature breaking change",
			old:  parseNamedType(t, "type T int\nfunc (*T) M(int) {}", "T"),
			new:  parseNamedType(t, "type T int\nfunc (*T) M(string) {}", "T"),
			want: map[string]ChangeKind{"M": ChangeBreaking},
		},
		{
			name: "method signature call-compatible change",
			old:  parseNamedType(t, "type T int\nfunc (*T) M(int) {}", "T"),
			new:  parseNamedType(t, "type T int\nfunc (*T) M(int, ...string) {}", "T"),
			want: map[string]ChangeKind{"M": ChangeCallCompatible},
		},
		{
			name: "value method to pointer method",
			old:  parseNamedType(t, "type T int\nfunc (T) M() {}", "T"),
			new:  parseNamedType(t, "type T int\nfunc (*T) M() {}", "T"),
			want: map[string]ChangeKind{"M": ChangeBreaking},
		},
		{
			name: "value method to pointer method with call-compatible signature change",
			old:  parseNamedType(t, "type T int\nfunc (T) M(int) {}", "T"),
			new:  parseNamedType(t, "type T int\nfunc (*T) M(int, ...string) {}", "T"),
			want: map[string]ChangeKind{"M": ChangeBreaking},
		},
		{
			name: "value method to pointer method with breaking signature change",
			old:  parseNamedType(t, "type T int\nfunc (T) M(int) {}", "T"),
			new:  parseNamedType(t, "type T int\nfunc (*T) M(string) {}", "T"),
			want: map[string]ChangeKind{"M": ChangeBreaking},
		},
		{
			name: "pointer method to value method",
			old:  parseNamedType(t, "type T int\nfunc (*T) M() {}", "T"),
			new:  parseNamedType(t, "type T int\nfunc (T) M() {}", "T"),
			want: nil,
		},
		{
			name: "pointer method to value method with call-compatible signature change",
			old:  parseNamedType(t, "type T int\nfunc (*T) M(int) {}", "T"),
			new:  parseNamedType(t, "type T int\nfunc (T) M(int, ...string) {}", "T"),
			want: map[string]ChangeKind{"M": ChangeCallCompatible},
		},
		{
			name: "swap pointer and value methods",
			old:  parseNamedType(t, "type T int\nfunc (T) M() {}\nfunc (*T) N() {}", "T"),
			new:  parseNamedType(t, "type T int\nfunc (*T) M() {}\nfunc (T) N() {}", "T"),
			want: map[string]ChangeKind{"M": ChangeBreaking},
		},
		{
			name: "non-*namedType is breaking",
			old:  parseNamedType(t, "type T int", "T"),
			new:  newType(ast.NewIdent("int"), buildCtx{}),
			want: map[string]ChangeKind{"": ChangeBreaking},
		},
		{
			name: "generic named type renaming type param",
			old:  parseNamedType(t, "type T[A any] []A", "T"),
			new:  parseNamedType(t, "type T[B any] []B", "T"),
			want: nil,
		},
		{
			name: "generic named type constraint change",
			old:  parseNamedType(t, "type T[A any] []A", "T"),
			new:  parseNamedType(t, "type T[A comparable] []A", "T"),
			want: map[string]ChangeKind{"": ChangeBreaking},
		},
		{
			name: "generic named type add type param",
			old:  parseNamedType(t, "type T[A any] []A", "T"),
			new:  parseNamedType(t, "type T[A, B any] []A", "T"),
			want: map[string]ChangeKind{"": ChangeBreaking},
		},
		{
			name: "generic named type swap underlying type params",
			old:  parseNamedType(t, "type T[A, B any] map[A]B", "T"),
			new:  parseNamedType(t, "type T[A, B any] map[B]A", "T"),
			want: map[string]ChangeKind{"": ChangeBreaking},
		},
		{
			name: "generic method renaming receiver param",
			old:  parseNamedType(t, "type T[A any] []A\nfunc (T[A]) M(A) {}", "T"),
			new:  parseNamedType(t, "type T[B any] []B\nfunc (T[B]) M(B) {}", "T"),
			want: nil,
		},
		{
			name: "generic pointer method renaming receiver param",
			old:  parseNamedType(t, "type T[A any] []A\nfunc (*T[A]) M(A) {}", "T"),
			new:  parseNamedType(t, "type T[B any] []B\nfunc (*T[B]) M(B) {}", "T"),
			want: nil,
		},
		{
			name: "generic method with blank receiver param",
			old:  parseNamedType(t, "type T[A, B any] []A\nfunc (T[A, B]) M(B) {}", "T"),
			new:  parseNamedType(t, "type T[A, B any] []A\nfunc (T[_, B]) M(B) {}", "T"),
			want: nil,
		},
		{
			name: "generic method param type mismatch",
			old:  parseNamedType(t, "type T[A, B any] []A\nfunc (T[A, B]) M(A, B) {}", "T"),
			new:  parseNamedType(t, "type T[A, B any] []A\nfunc (T[A, B]) M(B, A) {}", "T"),
			want: map[string]ChangeKind{"M": ChangeBreaking},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := map[string]ChangeKind{}
			for k, v := range tc.old.changes(tc.new, nil) {
				if prev, dup := got[k]; dup {
					t.Errorf("%s: duplicate change for %q (%v, then %v)", tc.name, k, prev, v)
				}
				got[k] = v
			}
			if !maps.Equal(got, tc.want) {
				t.Errorf("%s: changes = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

func TestAliasType(t *testing.T) {
	parseAliasType := func(src string) *aliasType {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "p.go", "package p\n"+src, 0)
		if err != nil {
			t.Fatalf("parser.ParseFile(%q): %v", src, err)
		}
		gd := f.Decls[0].(*ast.GenDecl)
		ts := gd.Specs[0].(*ast.TypeSpec)
		return newAliasType(ts, nil, nil)
	}

	testCases := []struct {
		name string
		old  syntaxType
		new  syntaxType
		want ChangeKind
	}{
		{
			name: "identical alias",
			old:  parseAliasType("type A = int"),
			new:  parseAliasType("type A = int"),
			want: ChangeOther,
		},
		{
			name: "alias target changed",
			old:  parseAliasType("type A = int"),
			new:  parseAliasType("type A = string"),
			want: ChangeBreaking,
		},
		{
			name: "alias to defined type is breaking",
			old:  parseAliasType("type A = int"),
			new:  parseNamedType(t, "type A int", "A"),
			want: ChangeBreaking,
		},
		{
			name: "defined type to alias is breaking",
			old:  parseNamedType(t, "type A int", "A"),
			new:  parseAliasType("type A = int"),
			want: ChangeBreaking,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := maxChange(tc.old, tc.new)
			if got != tc.want {
				t.Errorf("%s: change = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}
