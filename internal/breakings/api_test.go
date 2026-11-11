// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package breakings

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/google/go-cmp/cmp"
	"golang.org/x/pkgsite/internal/godoc"
	"golang.org/x/tools/txtar"
)

func TestNewTypeString(t *testing.T) {
	testCases := []struct {
		expr string
		want string
	}{
		{"int", "int"},
		{"string", "string"},
		{"[]byte", "[]byte"},
		{"*MyType", "*MyType"},
		{"[5]*int", "[5]*int"},
		{"map[string]int", "map[string]int"},
		{"chan int", "chan int"},
		{"<-chan int", "<-chan int"},
		{"func()", "func()"},
		{"func(int, int) bool", "func(int, int) bool"},
		{"func(a, b int) (c bool, _ int)", "func(int, int) (bool, int)"},
		{"struct{}", "struct{}"},
		{"struct{ X int }", "struct{X int}"},
		{"struct{ X, Y int }", "struct{X int; Y int}"},
		{"struct{ X, Y int; Z string }", "struct{X int; Y int; Z string}"},
		{"struct{ X int `json:\"x\"`; Y string }", "struct{X int `json:\"x\"`; Y string}"},
		{"struct{ T; U }", "struct{T; U}"},
		{"interface{}", "interface{}"},
		{"interface{ Close() error; Read([]byte) (int, error) }", "interface{Close() error; Read([]byte) (int, error)}"},
		{"interface{ Read([]byte) (int, error); Close() error }", "interface{Close() error; Read([]byte) (int, error)}"},
		{"interface{ io.Reader; Close() error }", "interface{Close() error; io.Reader}"},
		{"interface{ B(x, y int) bool; A() }", "interface{A(); B(int, int) bool}"},
		{"interface{ Close() error; interface{ Read([]byte) (int, error) } }", "interface{Close() error; Read([]byte) (int, error)}"},
		{"interface{ Close() error; interface{ Close() error } }", "interface{Close() error}"},
		{"*struct{ X, Y int }", "*struct{X int; Y int}"},
		{"[]struct{ X, Y int }", "[]struct{X int; Y int}"},
		{"[5]*struct{ X, Y int }", "[5]*struct{X int; Y int}"},
		{"map[string]struct{ X, Y int }", "map[string]struct{X int; Y int}"},
		{"chan struct{ X, Y int }", "chan struct{X int; Y int}"},
		{"<-chan func(a, b int) bool", "<-chan func(int, int) bool"},
		{"chan<- interface{ Read([]byte) (int, error); Close() error }", "chan<- interface{Close() error; Read([]byte) (int, error)}"},
		{"chan (<-chan int)", "chan (<-chan int)"},
		{"(int)", "int"},
		{"chan<- int", "chan<- int"},
		{"T[int]", "T[int]"},
		{"T[int, string]", "T[int, string]"},
		{"~int", "~int"},
		{"int | string", "int | string"},
		{"~int | ~string | ~float64", "~int | ~string | ~float64"},
		{"~struct{ X, Y int }", "~struct{X int; Y int}"},
		{"~struct{ X, Y int } | ~[]byte", "~struct{X int; Y int} | ~[]byte"},
	}

	for _, tc := range testCases {
		t.Run(tc.expr, func(t *testing.T) {
			expr, err := parser.ParseExpr(tc.expr)
			if err != nil {
				t.Fatalf("parser.ParseExpr(%q): %v", tc.expr, err)
			}
			got := newType(expr, buildCtx{}).String()
			if got != tc.want {
				t.Errorf("newType(%q).String() = %q, want %q", tc.expr, got, tc.want)
			}
		})
	}

	t.Run("generic func", func(t *testing.T) {
		testCases := []struct {
			decl string
			want string
		}{
			{
				"func _[T any, U ~int](x int, y U, z T) bool",
				"func[any, ~int](int, #1, #0) bool",
			},
			{
				"func _[T any, U any](m map[T][]U, ch <-chan T, f func(*T) U) (T, *U, error)",
				"func[any, any](map[#0][]#1, <-chan #0, func(*#0) #1) (#0, *#1, error)",
			},
			{
				"func _[T any](s struct{ a, b T })",
				"func[any](struct{a #0; b #0})",
			},
			{
				"func _[T any](s struct{ T })",
				"func[any](struct{#0})",
			},
			{
				"func _[S ~[]E, E any](s S, e E)",
				"func[~[]#1, any](#0, #1)",
			},
		}
		for _, tc := range testCases {
			prog := "package p\n" + tc.decl
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "p.go", prog, 0)
			if err != nil {
				t.Fatalf("parser.ParseFile(%q): %v", tc.decl, err)
			}
			fnType := f.Decls[0].(*ast.FuncDecl).Type
			got := newType(fnType, buildCtx{}).String()
			if got != tc.want {
				t.Errorf("newType().String() for %q = %q, want %q", tc.decl, got, tc.want)
			}
		}
	})

	t.Run("ast nodes", func(t *testing.T) {
		ellipsis := &ast.Ellipsis{Elt: &ast.Ident{Name: "int"}}
		if got, want := newType(ellipsis, buildCtx{}).String(), "...int"; got != want {
			t.Errorf("newType(ellipsis).String() = %q, want %q", got, want)
		}

		bareEllipsis := &ast.Ellipsis{}
		if got, want := newType(bareEllipsis, buildCtx{}).String(), "..."; got != want {
			t.Errorf("newType(bareEllipsis).String() = %q, want %q", got, want)
		}

		chanRecv := &ast.ChanType{
			Dir: ast.SEND | ast.RECV,
			Value: &ast.ChanType{
				Dir:   ast.RECV,
				Value: &ast.Ident{Name: "int"},
			},
		}
		if got, want := newType(chanRecv, buildCtx{}).String(), "chan (<-chan int)"; got != want {
			t.Errorf("newType(chanRecv).String() = %q, want %q", got, want)
		}
	})

	if got, want := newType(nil, buildCtx{}).String(), "?"; got != want {
		t.Errorf("newType(nil).String() = %q, want %q", got, want)
	}
}

func TestDefs(t *testing.T) {
	ar, err := txtar.ParseFile(filepath.Join("testdata", "defs.txtar"))
	if err != nil {
		t.Fatal(err)
	}

	want, files := parseDefsTxtar(t, ar)

	d, err := newDefs(files)
	if err != nil {
		t.Fatal(err)
	}

	var gotTypes []string
	for name := range d.types {
		gotTypes = append(gotTypes, name)
	}
	slices.Sort(gotTypes)

	var gotMethods []string
	for typeName, fns := range d.methods {
		for _, fn := range fns {
			gotMethods = append(gotMethods, typeName+"."+fn.decl.Name.Name)
		}
	}
	slices.Sort(gotMethods)

	got := fmt.Sprintf("types: %s\nmethods: %s\n", strings.Join(gotTypes, " "), strings.Join(gotMethods, " "))
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}

	for _, name := range gotTypes {
		if ts := d.typeFor(name); ts == nil {
			t.Errorf("typeFor(%q) = nil, want non-nil", name)
		}
	}
	if ts := d.typeFor("NonExistent"); ts != nil {
		t.Errorf("typeFor(\"NonExistent\") = %v, want nil", ts)
	}
	var nilDefs *defs
	if ts := nilDefs.typeFor("A"); ts != nil {
		t.Errorf("nilDefs.typeFor(\"A\") = %v, want nil", ts)
	}

	if ms := d.methodsFor("A"); len(ms) != 2 {
		t.Errorf("methodsFor(\"A\") returned %d methods, want 2", len(ms))
	}
	if ms := d.methodsFor("NonExistent"); ms != nil {
		t.Errorf("methodsFor(\"NonExistent\") = %v, want nil", ms)
	}
	if ms := nilDefs.methodsFor("A"); ms != nil {
		t.Errorf("nilDefs.methodsFor(\"A\") = %v, want nil", ms)
	}
}

// parseDefsTxtar parses a txtar archive for TestDefs.
//
// The archive is expected to have the following file organization:
//   - A "want" file containing the expected types and methods:
//     types: <space-separated list of expected type names>
//     methods: <space-separated list of expected methods in Type.Method format>
//   - One or more Go source files (with names ending in ".go") representing
//     the package files to be parsed into ASTs.
func parseDefsTxtar(t *testing.T, ar *txtar.Archive) (string, []*ast.File) {
	t.Helper()
	var (
		want  string
		files []*ast.File
		fset  = token.NewFileSet()
	)
	for _, f := range ar.Files {
		switch {
		case f.Name == "want":
			want = string(f.Data)
		case strings.HasSuffix(f.Name, ".go"):
			file, err := parser.ParseFile(fset, f.Name, f.Data, 0)
			if err != nil {
				t.Fatalf("parsing %s: %v", f.Name, err)
			}
			files = append(files, file)
		}
	}
	if want == "" {
		t.Fatal("archive missing \"want\" file")
	}
	return want, files
}

func TestAPI(t *testing.T) {
	ar, err := txtar.ParseFile(filepath.Join("testdata", "api.txtar"))
	if err != nil {
		t.Fatal(err)
	}

	var (
		want  = map[string]string{} // symbol name to kind
		files []*ast.File
		fset  = token.NewFileSet()
	)

	for _, f := range ar.Files {
		switch {
		case f.Name == "want":
			f.Data = f.Data[:len(f.Data)-1] // drop final newline
			for line := range strings.SplitSeq(string(f.Data), "\n") {
				fields := strings.Fields(line)
				if len(fields) != 2 {
					t.Fatalf("bad want line %q: got %d fields, want 2", line, len(fields))
				}
				want[fields[1]] = fields[0]
			}
		case strings.HasSuffix(f.Name, ".go"):
			file, err := parser.ParseFile(fset, f.Name, f.Data, 0)
			if err != nil {
				t.Fatalf("parsing %s: %v", f.Name, err)
			}
			files = append(files, file)
		}
	}

	check := func(t *testing.T, api *API) {
		t.Helper()
		gotNames := symbolNames(api.symbols)
		wantNames := slices.Collect(maps.Keys(want))
		slices.Sort(wantNames)
		if !slices.Equal(gotNames, wantNames) {
			t.Errorf("API.symbols: got %v, want %v", gotNames, wantNames)
		}

		for name, wantKind := range want {
			if got := api.symbols.symbols[name].kind.String(); got != wantKind {
				t.Errorf("API.symbols[%q].kind = %v, want %v", name, got, wantKind)
			}
		}
	}

	api, err := NewAPI("p", "v1.0.0", files)
	if err != nil {
		t.Fatal(err)
	}
	check(t, api)

	pkg := godoc.NewPackage(fset, nil)
	for _, f := range files {
		pkg.AddFile(f, true)
	}
	testFile, err := parser.ParseFile(fset, "a_test.go", "package p\nfunc ExportedTestFunc() {}\n", 0)
	if err != nil {
		t.Fatal(err)
	}
	pkg.AddFile(testFile, true)

	apiFromPkg, err := NewAPIFromPackage("p", "v1.0.0", pkg)
	if err != nil {
		t.Fatal(err)
	}
	check(t, apiFromPkg)

	t.Run("NewAPIFromPackage sorts files by name", func(t *testing.T) {
		f1, err := parser.ParseFile(fset, "b.go", "package p\nfunc Dup(int) {}\n", 0)
		if err != nil {
			t.Fatal(err)
		}
		f2, err := parser.ParseFile(fset, "a.go", "package p\nfunc Dup(string) {}\n", 0)
		if err != nil {
			t.Fatal(err)
		}
		pkg1 := godoc.NewPackage(fset, nil)
		pkg1.AddFile(f1, true)
		pkg1.AddFile(f2, true)

		pkg2 := godoc.NewPackage(fset, nil)
		pkg2.AddFile(f2, true)
		pkg2.AddFile(f1, true)

		api1, err := NewAPIFromPackage("p", "v1.0.0", pkg1)
		if err != nil {
			t.Fatal(err)
		}
		api2, err := NewAPIFromPackage("p", "v1.0.0", pkg2)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := api1.Definition("Dup"), "func Dup(int)"; got != want {
			t.Errorf("api1.Definition(\"Dup\") = %q, want %q", got, want)
		}
		if got, want := api2.Definition("Dup"), "func Dup(int)"; got != want {
			t.Errorf("api2.Definition(\"Dup\") = %q, want %q", got, want)
		}
	})
}
func TestAPIChanges(t *testing.T) {
	oldFiles, newFiles, want := parseCombinedTxtar(t, filepath.Join("testdata", "changes.txtar"))

	oldSet, err := NewAPI("p", "v1.0.0", oldFiles)
	if err != nil {
		t.Fatalf("newAPI(old): %v", err)
	}
	newSet, err := NewAPI("p", "v1.1.0", newFiles)
	if err != nil {
		t.Fatalf("newAPI(new): %v", err)
	}
	changes := oldSet.Changes(newSet)
	var got []string
	for k, v := range changes {
		got = append(got, fmt.Sprintf("%s: %v", k, v))
	}
	slices.Sort(got)

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("mismatch (-want, +got):\n%s", diff)
	}

	t.Run("package exempt", func(t *testing.T) {
		fset := token.NewFileSet()
		mustAPI := func(src, version string) *API {
			t.Helper()
			f, err := parser.ParseFile(fset, "p.go", src, parser.ParseComments)
			if err != nil {
				t.Fatal(err)
			}
			api, err := NewAPI("p", version, []*ast.File{f})
			if err != nil {
				t.Fatal(err)
			}
			return api
		}
		oldAPI := mustAPI("// Package p is experimental.\npackage p\nvar X int\nvar Y int\n", "v1.0.0")
		newAPI := mustAPI("package p\nvar X string\nvar Y string\n", "v1.1.0")
		got := maps.Collect(oldAPI.Changes(newAPI))
		want := map[string]ChangeKind{"": ChangeExempt}
		if !maps.Equal(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}

		// Identical API and compatible-only additions should yield no changes,
		// even though the package is exempt.
		if got := maps.Collect(oldAPI.Changes(oldAPI)); len(got) != 0 {
			t.Errorf("identical API: got %v, want empty", got)
		}
		compatAPI := mustAPI("package p\nvar X int\nvar Y int\nvar Z bool\n", "v1.0.1")
		if got := maps.Collect(oldAPI.Changes(compatAPI)); len(got) != 0 {
			t.Errorf("compatible addition: got %v, want empty", got)
		}
	})
}

func parseCombinedTxtar(t *testing.T, filename string) (oldFiles, newFiles []*ast.File, want []string) {
	t.Helper()
	ar, err := txtar.ParseFile(filename)
	if err != nil {
		t.Fatalf("txtar.ParseFile(%q): %v", filename, err)
	}
	fset := token.NewFileSet()
	for _, f := range ar.Files {
		if !strings.HasSuffix(f.Name, ".go") {
			continue
		}
		var oldLines, newLines []string
		mode := "both"
		for line := range strings.SplitSeq(string(f.Data), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 0 {
				continue
			}
			// Directive lines begin "//LETTER".
			if strings.HasPrefix(fields[0], "//") && len(fields[0]) > 2 && unicode.IsLetter(rune(fields[0][2])) {
				switch fields[0] {
				case "//old":
					mode = "old"
				case "//new":
					mode = "new"
				case "//both":
					mode = "both"
				case "//breaking":
					for _, sym := range fields[1:] {
						want = append(want, fmt.Sprintf("%s: %v", sym, ChangeBreaking))
					}
				case "//cc":
					for _, sym := range fields[1:] {
						want = append(want, fmt.Sprintf("%s: %v", sym, ChangeCallCompatible))
					}
				case "//exempt":
					for _, sym := range fields[1:] {
						want = append(want, fmt.Sprintf("%s: %v", sym, ChangeExempt))
					}
				default:
					t.Fatalf("unrecognized directive: %q", line)
				}
				continue
			}

			switch mode {
			case "old":
				oldLines = append(oldLines, line)
			case "new":
				newLines = append(newLines, line)
			case "both":
				oldLines = append(oldLines, line)
				newLines = append(newLines, line)
			}
		}
		oldFile, err := parser.ParseFile(fset, f.Name, strings.Join(oldLines, "\n"), parser.ParseComments)
		if err != nil {
			t.Fatalf("parser.ParseFile(%q) (old): %v", f.Name, err)
		}
		newFile, err := parser.ParseFile(fset, f.Name, strings.Join(newLines, "\n"), parser.ParseComments)
		if err != nil {
			t.Fatalf("parser.ParseFile(%q) (new): %v", f.Name, err)
		}
		oldFiles = append(oldFiles, oldFile)
		newFiles = append(newFiles, newFile)
	}
	slices.Sort(want)
	return oldFiles, newFiles, want
}

func TestNewValueSpecType(t *testing.T) {
	parseSpec := func(src string) (token.Token, *ast.ValueSpec) {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "p.go", "package p\n"+src, 0)
		if err != nil {
			t.Fatalf("parser.ParseFile(%q): %v", src, err)
		}
		gd := f.Decls[0].(*ast.GenDecl)
		return gd.Tok, gd.Specs[0].(*ast.ValueSpec)
	}

	testCases := []struct {
		decl string
		idx  int
		want string
	}{
		// Const with explicit type
		{decl: "const C int = 1", want: "int"},
		// Const with no type
		{decl: "const C = 1", want: "untyped int"},
		{decl: "const C = -1", want: "untyped int"},
		{decl: "const C = +1", want: "untyped int"},
		{decl: "const C = 1.5", want: "untyped float"},
		{decl: "const C = -1.5", want: "untyped float"},
		{decl: "const C = 1i", want: "untyped imag"},
		{decl: "const C = 'a'", want: "untyped char"},
		{decl: "const C = \"hello\"", want: "untyped string"},
		{decl: "const C = true", want: "untyped bool"},
		{decl: "const C = false", want: "untyped bool"},
		{decl: "const C = 1 + 2", want: "?"},
		{decl: "const C = (1)", want: "untyped int"},
		// Var with explicit type
		{decl: "var V int = 1", want: "int"},
		{decl: "var V string", want: "string"},
		// Var with no type
		{decl: "var V = 1", want: "int"},
		{decl: "var V = -1", want: "int"},
		{decl: "var V = +1", want: "int"},
		{decl: "var V = 1.5", want: "float64"},
		{decl: "var V = -1.5", want: "float64"},
		{decl: "var V = 1i", want: "complex128"},
		{decl: "var V = 'a'", want: "int32"},
		{decl: "var V = \"hello\"", want: "string"},
		{decl: "var V = true", want: "bool"},
		{decl: "var V = false", want: "bool"},
		{decl: "var V = !true", want: "bool"},
		{decl: "var V = (1)", want: "int"},
		{decl: "var V = []int{1, 2}", want: "[]int"},
		{decl: "var V = f()", want: "?"},
		// Multi-value specs
		{decl: "var A, B = 1, \"hello\"", idx: 0, want: "int"},
		{decl: "var A, B = 1, \"hello\"", idx: 1, want: "string"},
		{decl: "const A, B = 1, \"hello\"", idx: 0, want: "untyped int"},
		{decl: "const A, B = 1, \"hello\"", idx: 1, want: "untyped string"},
		// Multi-name with single value
		{decl: "var A, B = f()", idx: 0, want: "?"},
		{decl: "var A, B = f()", idx: 1, want: "?"},
	}

	for _, tc := range testCases {
		testName := tc.decl
		if tc.idx > 0 {
			testName = fmt.Sprintf("%s[%d]", tc.decl, tc.idx)
		}
		t.Run(testName, func(t *testing.T) {
			tok, spec := parseSpec(tc.decl)
			var val ast.Expr
			if tc.idx < len(spec.Values) {
				val = spec.Values[tc.idx]
			}
			st := newValueSpecType(tok, spec.Type, val, buildCtx{})
			if got := st.String(); got != tc.want {
				t.Errorf("newValueSpecType(%q, idx=%d) = %q, want %q", tc.decl, tc.idx, got, tc.want)
			}
		})
	}

	t.Run("composite literal struct", func(t *testing.T) {
		tok, spec := parseSpec("var V = struct{ X int }{}")
		st := newValueSpecType(tok, spec.Type, spec.Values[0], buildCtx{})
		if _, ok := st.(*structType); !ok {
			t.Fatalf("expected *structType, got %T", st)
		}
	})

	t.Run("func literal", func(t *testing.T) {
		tok, spec := parseSpec("var V = func(int) bool { return true }")
		st := newValueSpecType(tok, spec.Type, spec.Values[0], buildCtx{})
		if _, ok := st.(*funcType); !ok {
			t.Fatalf("expected *funcType, got %T", st)
		}
	})

	t.Run("shadowed universe type", func(t *testing.T) {
		// A literal's default type is always the universe type, even when the
		// package declares its own type with the same name. An explicit type
		// annotation, on the other hand, refers to the package's declaration.
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "p.go", "package p\ntype int string\ntype bool string\nvar V = 1\nvar W = true\nvar X int\n", 0)
		if err != nil {
			t.Fatalf("ParseFile: %v", err)
		}
		defs, err := newDefs([]*ast.File{f})
		if err != nil {
			t.Fatalf("newDefs: %v", err)
		}
		bctx := buildCtx{defs: defs}
		universeInt := &typeName{kind: nameUniverse, name: "int"}
		localInt := &typeName{kind: nameLocal, name: "int"}
		universeBool := &typeName{kind: nameUniverse, name: "bool"}

		var got []syntaxType
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			spec := gd.Specs[0].(*ast.ValueSpec)
			var val ast.Expr
			if len(spec.Values) > 0 {
				val = spec.Values[0]
			}
			got = append(got, newValueSpecType(gd.Tok, spec.Type, val, bctx))
		}
		want := []syntaxType{universeInt, universeBool, localInt}
		if len(got) != len(want) {
			t.Fatalf("got %d types, want %d", len(got), len(want))
		}
		for i := range want {
			if !typesEqual(got[i], want[i], nil) {
				t.Errorf("var #%d: got %v (%T), want %v", i, got[i], got[i], want[i])
			}
		}
		if typesEqual(universeInt, localInt, nil) {
			t.Errorf("universe int and local int compared equal")
		}
	})
}

func TestAPIDefinition(t *testing.T) {
	oldFiles, newFiles, _ := parseCombinedTxtar(t, filepath.Join("testdata", "changes.txtar"))
	oldAPI, err := NewAPI("p", "v1.0.0", oldFiles)
	if err != nil {
		t.Fatalf("NewAPI(old): %v", err)
	}
	newAPI, err := NewAPI("p", "v1.1.0", newFiles)
	if err != nil {
		t.Fatalf("NewAPI(new): %v", err)
	}

	testCases := []struct {
		sym     string
		wantOld string
		wantNew string
	}{
		{"C", "const C int", "const C bool"},
		{"V", "var V []int", "var V []string"},
		{"F", "func F(float32)", "func F(float64)"},
		{"S.I", "S.I int", "S.I any"},
		{"S.H", "S.H rune", ""},
		{"I1.M2", "I1.M2(int)", "I1.M2(bool)"},
		{"I1.M4", "I1.M4()", ""},
		{"I1.M5", "", "I1.M5()"},
		{"S.M3", "func (S) M3()", "func (*S) M3()"},
		{"S.M4", "func (S) M4(int)", "func (S) M4()"},
		{"AliasToDef", "type AliasToDef = int", "type AliasToDef int"},
		{"DefToAlias", "type DefToAlias int", "type DefToAlias = int"},
		{"AnyPkg", "func AnyPkg(any.T)", "func AnyPkg(any.T)"},
		{"AnyPkgAlias", "func AnyPkgAlias(any.AnyT)", "func AnyPkgAlias(any.AnyT)"},
		{"NoSuchSymbol", "", ""},
	}

	for _, tc := range testCases {
		t.Run(tc.sym, func(t *testing.T) {
			if got := oldAPI.Definition(tc.sym); got != tc.wantOld {
				t.Errorf("oldAPI.Definition(%q) = %q, want %q", tc.sym, got, tc.wantOld)
			}
			if got := newAPI.Definition(tc.sym); got != tc.wantNew {
				t.Errorf("newAPI.Definition(%q) = %q, want %q", tc.sym, got, tc.wantNew)
			}
		})
	}
}

func TestBuiltinAliasShadowing(t *testing.T) {
	newAPI := func(t *testing.T, version, src string) *API {
		t.Helper()
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "p.go", src, 0)
		if err != nil {
			t.Fatalf("ParseFile: %v", err)
		}
		api, err := NewAPI("p", version, []*ast.File{f})
		if err != nil {
			t.Fatalf("NewAPI: %v", err)
		}
		return api
	}

	testCases := []struct {
		name        string
		oldSrc      string
		newSrc      string
		sym         string
		wantDefOld  string
		wantChanges []string
	}{
		{
			name:        "shadow byte with defined type",
			oldSrc:      "package p\ntype byte int\nfunc F(byte) {}\n",
			newSrc:      "package p\ntype byte int\nfunc F(uint8) {}\n",
			sym:         "F",
			wantDefOld:  "func F(byte)",
			wantChanges: []string{"F: breaking"},
		},
		{
			name:        "shadow rune with defined type",
			oldSrc:      "package p\ntype rune int\nfunc F(rune) {}\n",
			newSrc:      "package p\ntype rune int\nfunc F(int32) {}\n",
			sym:         "F",
			wantDefOld:  "func F(rune)",
			wantChanges: []string{"F: breaking"},
		},
		{
			name:        "shadow any with defined type",
			oldSrc:      "package p\ntype any int\nfunc F(any) {}\n",
			newSrc:      "package p\ntype any int\nfunc F(interface{}) {}\n",
			sym:         "F",
			wantDefOld:  "func F(any)",
			wantChanges: []string{"F: breaking"},
		},
		{
			name:        "shadow byte with local alias",
			oldSrc:      "package p\ntype byte = string\nfunc F(byte) {}\nfunc G(byte) {}\n",
			newSrc:      "package p\ntype byte = string\nfunc F(string) {}\nfunc G(uint8) {}\n",
			sym:         "F",
			wantDefOld:  "func F(byte)",
			wantChanges: []string{"G: breaking"},
		},
		{
			name:        "colliding local alias with selector any.T",
			oldSrc:      "package p\ntype T = string\nfunc AnyPkg(any.T) {}\nfunc F(any.T) {}\nfunc G(T) {}\n",
			newSrc:      "package p\ntype T = string\nfunc AnyPkg(any.T) {}\nfunc F(any.string) {}\nfunc G(string) {}\n",
			sym:         "AnyPkg",
			wantDefOld:  "func AnyPkg(any.T)",
			wantChanges: []string{"F: breaking"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			oldAPI := newAPI(t, "v1.0.0", tc.oldSrc)
			newAPI := newAPI(t, "v1.1.0", tc.newSrc)
			if got := oldAPI.Definition(tc.sym); got != tc.wantDefOld {
				t.Errorf("oldAPI.Definition(%q) = %q, want %q", tc.sym, got, tc.wantDefOld)
			}
			var gotChanges []string
			for k, v := range oldAPI.Changes(newAPI) {
				gotChanges = append(gotChanges, fmt.Sprintf("%s: %v", k, v))
			}
			slices.Sort(gotChanges)
			if diff := cmp.Diff(tc.wantChanges, gotChanges); diff != "" {
				t.Errorf("changes mismatch (-want, +got):\n%s", diff)
			}
		})
	}
}

func TestSymbolDoc(t *testing.T) {
	src1 := `// Package p doc
// line 2.
package p

// Func line 1
// Func line 2
func F() {}

// Const decl doc.
const (
	// Const spec doc.
	C1 = 1
	C2 = 2
)

// Var group doc.
var (
	// Var single doc.
	V1 int
)

// S is a struct.
type S struct {
	// Field X
	// doc.
	X int
}

// M is a method.
func (S) M() {}

// I is an interface.
type I interface {
	// IM is an interface method.
	IM()
}
`
	src2 := `// Second file doc.
package p
`
	fset := token.NewFileSet()
	file1, err := parser.ParseFile(fset, "p1.go", src1, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	file2, err := parser.ParseFile(fset, "p2.go", src2, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	api, err := NewAPI("p", "v1.0.0", []*ast.File{file1, file2})
	if err != nil {
		t.Fatal(err)
	}

	if got, want := api.packageDoc, "Package p doc line 2.\n\nSecond file doc."; got != want {
		t.Errorf("packageDoc = %q, want %q", got, want)
	}

	checkDoc := func(sym *symbol, name, want string) {
		t.Helper()
		if sym == nil {
			t.Fatalf("missing symbol %s", name)
		}
		if sym.doc != want {
			t.Errorf("%s doc = %q, want %q", name, sym.doc, want)
		}
	}

	checkDoc(api.symbols.symbols["F"], "F", "Func line 1 Func line 2")
	checkDoc(api.symbols.symbols["C1"], "C1", "Const decl doc.\nConst spec doc.")
	checkDoc(api.symbols.symbols["C2"], "C2", "Const decl doc.")
	checkDoc(api.symbols.symbols["V1"], "V1", "Var group doc.\nVar single doc.")
	checkDoc(api.symbols.symbols["S"], "S", "S is a struct.")
	checkDoc(api.symbols.symbols["I"], "I", "I is an interface.")

	sNamed := api.symbols.symbols["S"].stype.(*namedType)
	checkDoc(sNamed.methods.symbols["M"], "S.M", "M is a method.")
	sStruct := sNamed.underlying.(*structType)
	checkDoc(sStruct.topLevelFields.symbols["X"], "S.X (topLevel)", "Field X doc.")
	checkDoc(sStruct.selectableFields.symbols["X"], "S.X (selectable)", "Field X doc.")

	iNamed := api.symbols.symbols["I"].stype.(*namedType)
	iType := iNamed.underlying.(*interfaceType)
	checkDoc(iType.methods.symbols["IM"], "I.IM", "IM is an interface method.")
}

func TestAPIDoc(t *testing.T) {
	src := `// Package p doc.
package p

// Func doc.
func F() {}

// Const group doc.
const (
	// C1 doc.
	C1 = 1
)

type embedded struct {
	// Promoted field doc.
	Promoted int
}

// Struct S doc.
type S struct {
	embedded
	// Field X doc.
	X int
	// Inline struct doc.
	Inner struct {
		// Nested field doc.
		Nested int
	}
}

// Method M doc.
func (S) M() {}

// Interface I doc.
type I interface {
	// Interface method doc.
	IM()
}

// Alias A doc.
type A = struct {
	// Alias field doc.
	AF int
}
`
	f, err := parser.ParseFile(token.NewFileSet(), "p.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	api, err := NewAPI("example.com/p", "v1.0.0", []*ast.File{f})
	if err != nil {
		t.Fatal(err)
	}

	var nilAPI *API
	if got := nilAPI.Doc("F"); got != "" {
		t.Errorf("nilAPI.Doc = %q, want empty", got)
	}
	if got := (&API{}).Doc("F"); got != "" {
		t.Errorf("zeroAPI.Doc = %q, want empty", got)
	}

	tests := []struct {
		name string
		want string
	}{
		{"", "Package p doc."},
		{"F", "Func doc."},
		{"C1", "Const group doc.\nC1 doc."},
		{"S", "Struct S doc."},
		{"S.X", "Field X doc."},
		{"S.Promoted", "Promoted field doc."},
		{"S.Inner", "Inline struct doc."},
		{"S.Inner.Nested", "Nested field doc."},
		{"S.M", "Method M doc."},
		{"I", "Interface I doc."},
		{"I.IM", "Interface method doc."},
		{"A", "Alias A doc."},
		{"A.AF", "Alias field doc."},
		{"Missing", ""},
		{"S.Missing", ""},
		{"S.Inner.Missing", ""},
	}
	for _, tc := range tests {
		if got := api.Doc(tc.name); got != tc.want {
			t.Errorf("Doc(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestImportIdentifiers(t *testing.T) {
	parse := func(t *testing.T, name, src string) *ast.File {
		t.Helper()
		f, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
		if err != nil {
			t.Fatalf("ParseFile(%s): %v", name, err)
		}
		return f
	}
	check := func(t *testing.T, oldFiles, newFiles []*ast.File, want map[string]ChangeKind) (*API, *API) {
		t.Helper()
		oldAPI, err := NewAPI("p", "v1.0.0", oldFiles)
		if err != nil {
			t.Fatalf("NewAPI(old): %v", err)
		}
		newAPI, err := NewAPI("p", "v1.1.0", newFiles)
		if err != nil {
			t.Fatalf("NewAPI(new): %v", err)
		}
		got := maps.Collect(oldAPI.Changes(newAPI))
		if !maps.Equal(got, want) {
			t.Errorf("changes = %v, want %v", got, want)
		}
		return oldAPI, newAPI
	}

	t.Run("same path different identifiers", func(t *testing.T) {
		oldFile := parse(t, "p.go", "package p\nimport p1 \"example.com/pkg\"\nvar V p1.T\n")
		newFile := parse(t, "p.go", "package p\nimport p2 \"example.com/pkg\"\nvar V p2.T\n")
		oldAPI, newAPI := check(t, []*ast.File{oldFile}, []*ast.File{newFile}, nil)
		if got, want := oldAPI.Definition("V"), "var V example.com/pkg.T"; got != want {
			t.Errorf("oldAPI.Definition(\"V\") = %q, want %q", got, want)
		}
		if got, want := newAPI.Definition("V"), "var V example.com/pkg.T"; got != want {
			t.Errorf("newAPI.Definition(\"V\") = %q, want %q", got, want)
		}
		// Original ASTs must not be mutated.
		sel := oldFile.Decls[1].(*ast.GenDecl).Specs[0].(*ast.ValueSpec).Type.(*ast.SelectorExpr)
		if got := sel.X.(*ast.Ident).Name; got != "p1" {
			t.Errorf("caller AST mutated: sel.X = %q, want \"p1\"", got)
		}
	})

	t.Run("unnamed vs named import", func(t *testing.T) {
		oldFile := parse(t, "p.go", "package p\nimport \"example.com/pkg\"\nvar V pkg.T\n")
		newFile := parse(t, "p.go", "package p\nimport p2 \"example.com/pkg\"\nvar V p2.T\n")
		check(t, []*ast.File{oldFile}, []*ast.File{newFile}, nil)
	})

	t.Run("same identifier different paths", func(t *testing.T) {
		oldFile := parse(t, "p.go", "package p\nimport p \"example.com/a\"\nvar V p.T\n")
		newFile := parse(t, "p.go", "package p\nimport p \"example.com/b\"\nvar V p.T\n")
		oldAPI, newAPI := check(t, []*ast.File{oldFile}, []*ast.File{newFile}, map[string]ChangeKind{"V": ChangeBreaking})
		if got, want := oldAPI.Definition("V"), "var V example.com/a.T"; got != want {
			t.Errorf("oldAPI.Definition(\"V\") = %q, want %q", got, want)
		}
		if got, want := newAPI.Definition("V"), "var V example.com/b.T"; got != want {
			t.Errorf("newAPI.Definition(\"V\") = %q, want %q", got, want)
		}
	})

	t.Run("unnamed same base name different major version", func(t *testing.T) {
		oldFile := parse(t, "p.go", "package p\nimport \"example.com/pkg/v2\"\nvar V pkg.T\n")
		newFile := parse(t, "p.go", "package p\nimport \"example.com/pkg/v3\"\nvar V pkg.T\n")
		check(t, []*ast.File{oldFile}, []*ast.File{newFile}, map[string]ChangeKind{"V": ChangeBreaking})
	})

	t.Run("unnamed v2 vs named v2", func(t *testing.T) {
		oldFile := parse(t, "p.go", "package p\nimport \"example.com/pkg/v2\"\nvar V pkg.T\n")
		newFile := parse(t, "p.go", "package p\nimport pv2 \"example.com/pkg/v2\"\nvar V pv2.T\n")
		check(t, []*ast.File{oldFile}, []*ast.File{newFile}, nil)
	})

	t.Run("v1 directory name preserved", func(t *testing.T) {
		oldFile := parse(t, "p.go", "package p\nimport \"k8s.io/api/core/v1\"\nvar V v1.Pod\n")
		newFile := parse(t, "p.go", "package p\nimport corev1 \"k8s.io/api/core/v1\"\nvar V corev1.Pod\n")
		check(t, []*ast.File{oldFile}, []*ast.File{newFile}, nil)
	})

	t.Run("v2 directory name fallback", func(t *testing.T) {
		oldFile := parse(t, "p.go", "package p\nimport \"k8s.io/api/autoscaling/v2\"\nvar V v2.HPA\n")
		newFile := parse(t, "p.go", "package p\nimport asv2 \"k8s.io/api/autoscaling/v2\"\nvar V asv2.HPA\n")
		check(t, []*ast.File{oldFile}, []*ast.File{newFile}, nil)
	})

	t.Run("gopkg.in version change", func(t *testing.T) {
		oldFile := parse(t, "p.go", "package p\nimport \"gopkg.in/yaml.v2\"\nvar V yaml.Node\n")
		newFile := parse(t, "p.go", "package p\nimport \"gopkg.in/yaml.v3\"\nvar V yaml.Node\n")
		check(t, []*ast.File{oldFile}, []*ast.File{newFile}, map[string]ChangeKind{"V": ChangeBreaking})
	})

	t.Run("go prefix import", func(t *testing.T) {
		oldFile := parse(t, "p.go", "package p\nimport \"example.com/go-rand\"\nvar V rand.T\n")
		newFile := parse(t, "p.go", "package p\nimport r \"example.com/go-rand\"\nvar V r.T\n")
		check(t, []*ast.File{oldFile}, []*ast.File{newFile}, nil)
	})

	t.Run("swapped import identifiers", func(t *testing.T) {
		oldFile := parse(t, "p.go", `package p
import (
	p1 "example.com/a"
	p2 "example.com/b"
)
var A p1.T
var B p2.T
`)
		newFile := parse(t, "p.go", `package p
import (
	p1 "example.com/b"
	p2 "example.com/a"
)
var A p2.T
var B p1.T
`)
		check(t, []*ast.File{oldFile}, []*ast.File{newFile}, nil)
	})

	t.Run("type positions and composite literals", func(t *testing.T) {
		oldFile := parse(t, "p.go", `package p
import p1 "example.com/pkg"

const C p1.T = 0
var (
	V1 p1.T
	V2 [p1.N]p1.T
	V3 = p1.T{}
	V4 = [...]p1.T{}
	V5 = func(p1.T) p1.U { return p1.U{} }
	V6 [p1.S.N]int
)
type A = p1.T
type Named p1.T
type GT[T p1.Constraint] []T
type S struct {
	p1.Embedded
	F  map[p1.K][]p1.V
	In interface {
		p1.Reader
		M(p1.T) p1.U
	}
}
func F[T p1.Constraint](x T, y p1.G[T]) p1.R { return p1.R{} }
func (S) M(x p1.T) p1.U { return p1.U{} }
`)
		newFile := parse(t, "p.go", `package p
import p2 "example.com/pkg"

const C p2.T = 0
var (
	V1 p2.T
	V2 [p2.N]p2.T
	V3 = p2.T{}
	V4 = [...]p2.T{}
	V5 = func(p2.T) p2.U { return p2.U{} }
	V6 [p2.S.N]int
)
type A = p2.T
type Named p2.T
type GT[T p2.Constraint] []T
type S struct {
	p2.Embedded
	F  map[p2.K][]p2.V
	In interface {
		p2.Reader
		M(p2.T) p2.U
	}
}
func F[T p2.Constraint](x T, y p2.G[T]) p2.R { return p2.R{} }
func (S) M(x p2.T) p2.U { return p2.U{} }
`)
		check(t, []*ast.File{oldFile}, []*ast.File{newFile}, nil)
	})

	t.Run("cross-file type alias preserves originating import", func(t *testing.T) {
		oldF1 := parse(t, "a.go", "package p\nimport x \"example.com/a\"\ntype Alias = x.T\n")
		oldF2 := parse(t, "b.go", "package p\nimport x \"example.com/b\"\nvar V1 Alias\nvar V2 x.T\n")
		newF1 := parse(t, "a.go", "package p\nimport y \"example.com/a\"\ntype Alias = y.T\n")
		newF2 := parse(t, "b.go", "package p\nimport z \"example.com/b\"\nvar V1 z.T\nvar V2 z.T\n")
		check(t, []*ast.File{oldF1, oldF2}, []*ast.File{newF1, newF2}, map[string]ChangeKind{"V1": ChangeBreaking})
	})

	t.Run("cross-file embedded struct preserves originating import", func(t *testing.T) {
		oldF1 := parse(t, "a.go", "package p\nimport x \"example.com/a\"\ntype E struct { X x.T }\n")
		oldF2 := parse(t, "b.go", "package p\nimport x \"example.com/b\"\ntype S struct { E; Y x.T }\n")
		newF1 := parse(t, "a.go", "package p\nimport y \"example.com/a\"\ntype E struct { X y.T }\n")
		newF2 := parse(t, "b.go", "package p\nimport z \"example.com/c\"\ntype S struct { E; Y z.T }\n")
		check(t, []*ast.File{oldF1, oldF2}, []*ast.File{newF1, newF2}, map[string]ChangeKind{"S.Y": ChangeBreaking})
	})

	t.Run("cross-file method preserves originating import", func(t *testing.T) {
		oldF1 := parse(t, "a.go", "package p\nimport x \"example.com/a\"\ntype S struct { X x.T }\n")
		oldF2 := parse(t, "b.go", "package p\nimport x \"example.com/b\"\nfunc (S) M(x.T) {}\n")
		newF1 := parse(t, "a.go", "package p\nimport y \"example.com/a\"\ntype S struct { X y.T }\n")
		newF2 := parse(t, "b.go", "package p\nimport z \"example.com/b\"\nfunc (S) M(z.T) {}\n")
		check(t, []*ast.File{oldF1, oldF2}, []*ast.File{newF1, newF2}, nil)
	})

	t.Run("blank and dot imports ignored", func(t *testing.T) {
		oldFile := parse(t, "p.go", "package p\nimport _ \"example.com/side\"\nimport . \"example.com/dot\"\nvar V int\n")
		newFile := parse(t, "p.go", "package p\nvar V int\n")
		check(t, []*ast.File{oldFile}, []*ast.File{newFile}, nil)
	})
}

func TestAliasMatching(t *testing.T) {
	parseAPI := func(t *testing.T, version string, srcs ...string) *API {
		t.Helper()
		fset := token.NewFileSet()
		var files []*ast.File
		for i, src := range srcs {
			f, err := parser.ParseFile(fset, fmt.Sprintf("f%d.go", i), src, parser.ParseComments)
			if err != nil {
				t.Fatalf("ParseFile(f%d.go): %v", i, err)
			}
			files = append(files, f)
		}
		api, err := NewAPI("example.com/p", version, files)
		if err != nil {
			t.Fatalf("NewAPI: %v", err)
		}
		return api
	}

	testCases := []struct {
		name   string
		oldSrc string
		newSrc string
		want   map[string]ChangeKind
	}{
		{
			name: "move type out keeping alias name",
			oldSrc: `package p
type Foo struct { X int }
func F(Foo) {}
func G(*Foo) []Foo { return nil }
var V = Foo{}
`,
			newSrc: `package p
import "example.com/other"
type Foo = other.Foo
func F(Foo) {}
func G(*Foo) []Foo { return nil }
var V = Foo{}
`,
		},
		{
			name: "move type out updating callers to external name in wrappers",
			oldSrc: `package p
type Foo struct { X int }
var (
	V1 Foo
	V2 *Foo
	V3 []Foo
	V4 [3]Foo
	V5 map[string]Foo
	V6 chan Foo
	V7 = Foo{}
)
func F(a Foo, b func(*Foo) []Foo) (map[Foo]Foo, error) { return nil, nil }
func CC(Foo) {}
func StructParam(struct{ X Foo }) {}
func IfaceParam(interface{ M(Foo) }) {}
type C[T ~int] int
`,
			newSrc: `package p
import "example.com/other"
type Foo = other.Bar
var (
	V1 other.Bar
	V2 *other.Bar
	V3 []other.Bar
	V4 [3]other.Bar
	V5 map[string]other.Bar
	V6 chan other.Bar
	V7 = other.Bar{}
)
func F(a other.Bar, b func(*other.Bar) []other.Bar) (map[other.Bar]other.Bar, error) { return nil, nil }
func CC(other.Bar, ...int) {}
func StructParam(struct{ X other.Bar }) {}
func IfaceParam(interface{ M(other.Bar) }) {}
type C[T ~int] int
`,
			want: map[string]ChangeKind{"CC": ChangeCallCompatible},
		},
		{
			name: "move type out through chained alias",
			oldSrc: `package p
type Foo struct { X int }
func F(Foo) {}
`,
			newSrc: `package p
import "example.com/other"
type Mid = other.Foo
type Foo = Mid
func F(other.Foo) {}
`,
		},
		{
			name: "move type out does not match pointer alias",
			oldSrc: `package p
type Foo struct { X int }
`,
			newSrc: `package p
import "example.com/other"
type Foo = *other.Foo
`,
			want: map[string]ChangeKind{"Foo": ChangeBreaking},
		},
		{
			name: "move type in from external package",
			oldSrc: `package p
import "example.com/other"
type Foo = other.Foo
func F(other.Foo) {}
func G(Foo) {}
func H(*other.Foo) {}
`,
			newSrc: `package p
type Foo struct { X int }
func F(Foo) {}
func G(Foo) {}
func H(*Foo) {}
`,
		},
		{
			name: "alias removed after moving out keeps func compatible",
			oldSrc: `package p
import "example.com/other"
type Foo = other.Foo
func F(Foo) {}
`,
			newSrc: `package p
import "example.com/other"
func F(other.Foo) {}
`,
			want: map[string]ChangeKind{"Foo": ChangeBreaking},
		},
		{
			name: "same-package rename via alias preserving fields and methods",
			oldSrc: `package p
type Old struct {
	X    int
	Self *Old
}
func (Old) M() {}
func (*Old) N() {}
func F(Old) {}
type Mid = Old
`,
			newSrc: `package p
type New struct {
	X    int
	Y    string
	Self *New
}
type Old = New
func (New) M() {}
func (*Old) N() {}
func F(New) {}
type Mid = New
`,
		},
		{
			name: "same-package rename drops field catches breaking change",
			oldSrc: `package p
type Old struct { X int; Drop string }
func (Old) M() {}
`,
			newSrc: `package p
type New struct { X int }
type Old = New
func (*New) M() {}
`,
			want: map[string]ChangeKind{
				"Old.Drop": ChangeBreaking,
				"Old.M":    ChangeBreaking,
			},
		},
		{
			name: "same-package rename to unexported defined type checks fields",
			oldSrc: `package p
type Old struct { X int; Y string }
`,
			newSrc: `package p
type impl struct { X int }
type Old = impl
`,
			want: map[string]ChangeKind{"Old.Y": ChangeBreaking},
		},
		{
			name: "same-package rename from unexported alias to exported defined type",
			oldSrc: `package p
type impl struct { X int }
type Old = impl
`,
			newSrc: `package p
type Old struct { X int; Y string }
`,
		},
		{
			name: "unaliased cross-package names stay breaking",
			oldSrc: `package p
import "io"
type Foo struct{}
func A(Foo) {}
func B(io.Reader) {}
func C(int) {}
func D(int) {}
`,
			newSrc: `package p
import "io"
type Foo struct{}
func A(io.Reader) {}
func B(io.Writer) {}
func C(string) {}
func D(Foo) {}
`,
			want: map[string]ChangeKind{
				"A": ChangeBreaking,
				"B": ChangeBreaking,
				"C": ChangeBreaking,
				"D": ChangeBreaking,
			},
		},
		{
			name: "alias to different external types is breaking",
			oldSrc: `package p
import (
	"example.com/p1"
	"io"
)
type A = p1.X
type B = io.Reader
`,
			newSrc: `package p
import (
	"example.com/p2"
	"io"
)
type A = p2.X
type B = io.Writer
`,
			want: map[string]ChangeKind{
				"A": ChangeBreaking,
				"B": ChangeBreaking,
			},
		},
		{
			name: "distinct unchanged aliases do not match",
			oldSrc: `package p
import (
	"example.com/a"
	"example.com/b"
)
type U = a.U
type O = b.O
func F(U) {}
`,
			newSrc: `package p
import (
	"example.com/a"
	"example.com/b"
)
type U = a.U
type O = b.O
func F(O) {}
`,
			want: map[string]ChangeKind{"F": ChangeBreaking},
		},
		{
			name: "broken alias does not bridge unrelated declarations",
			oldSrc: `package p
type A = int
type B = A
var V []int
func F(A) {}
func G(int) {}
`,
			newSrc: `package p
type A = string
type B = A
var V []string
func F(A) {}
func G(string) {}
`,
			want: map[string]ChangeKind{
				"A": ChangeBreaking,
				"B": ChangeBreaking,
				"V": ChangeBreaking,
				"F": ChangeBreaking,
				"G": ChangeBreaking,
			},
		},
		{
			name: "broken alias leaves safe func using resolved target unchanged",
			oldSrc: `package p
type A = int
type B = int
func F(A) {}
`,
			newSrc: `package p
type A = string
type B = int
func F(B) {}
`,
			want: map[string]ChangeKind{"A": ChangeBreaking},
		},
		{
			name: "unexported alias does not bridge across versions",
			oldSrc: `package p
type t = int
type u = int
func F(t) {}
func G(int) {}
`,
			newSrc: `package p
type t = string
type u = string
func F(t) {}
func G(string) {}
`,
			want: map[string]ChangeKind{
				"F": ChangeBreaking,
				"G": ChangeBreaking,
			},
		},
		{
			name: "unexported defined type does not bridge across versions",
			oldSrc: `package p
type t int
func F(t) {}
`,
			newSrc: `package p
type t = string
func F(t) {}
`,
			want: map[string]ChangeKind{"F": ChangeBreaking},
		},
		{
			name: "no cross-version merging zig-zag",
			oldSrc: `package p
type A struct{}
type B = int
func F(A) {}
`,
			newSrc: `package p
type A = int
type B struct{}
func F(B) {}
`,
			want: map[string]ChangeKind{
				"A": ChangeBreaking,
				"B": ChangeBreaking,
				"F": ChangeBreaking,
			},
		},
		{
			name: "shadowing universe type across versions is breaking",
			oldSrc: `package p
func F(string) {}
`,
			newSrc: `package p
type string int
func F(string) {}
`,
			want: map[string]ChangeKind{"F": ChangeBreaking},
		},
		{
			name: "method receiver on local alias attached to underlying named type",
			oldSrc: `package p
type S struct{}
type A = S
func (A) M() {}
func (*A) N(int) {}
`,
			newSrc: `package p
type S struct{}
type A = S
func (*S) M() {}
func (*S) N(int) {}
`,
			want: map[string]ChangeKind{"S.M": ChangeBreaking},
		},
		{
			name: "embedded alias field name preserved",
			oldSrc: `package p
type Core struct { X int }
type Base = Core
type S struct { Base }
`,
			newSrc: `package p
type Core struct { X int }
type Base = Core
type S struct { Core }
`,
			want: map[string]ChangeKind{"S.Base": ChangeBreaking},
		},
		{
			name: "embedded alias promotes target struct fields",
			oldSrc: `package p
type core struct { Keep, Drop int }
type Base = core
type S struct { Base }
`,
			newSrc: `package p
type core struct { Keep int }
type Base = core
type S struct { Base }
`,
			want: map[string]ChangeKind{
				"S.Drop": ChangeBreaking,
			},
		},
		{
			name: "embedded alias to same-named external type unchanged",
			oldSrc: `package p
import "example.com/other"
type Base = other.Base
type S struct { Base }
`,
			newSrc: `package p
import "example.com/other"
type Base = other.Base
type S struct { other.Base }
`,
		},
		{
			name: "generic type alias moved out",
			oldSrc: `package p
type Box[T any] struct { V T }
type Elem struct{}
func F(Box[int]) {}
func G(Box[Elem]) {}
func H(Box[int]) {}
`,
			newSrc: `package p
import "example.com/other"
type Box[T any] = other.Box[T]
type Elem = other.Elem
func F(other.Box[int]) {}
func G(other.Box[other.Elem]) {}
func H(other.Box[string]) {}
`,
			want: map[string]ChangeKind{"H": ChangeBreaking},
		},
		{
			name: "generic type alias moved out while element moved in",
			oldSrc: `package p
import "example.com/other"
type Box[T any] struct { V T }
type Elem = other.Elem
func F(Box[other.Elem]) {}
`,
			newSrc: `package p
import "example.com/other"
type Box[T any] = other.Box[T]
type Elem struct{}
func F(other.Box[Elem]) {}
`,
		},
		{
			name: "generic type alias rejects unexported defined arg leak",
			oldSrc: `package p
type u int
type Box[T any] struct { V T }
func F(Box[u]) {}
`,
			newSrc: `package p
import "example.com/other"
type u = string
type Box[T any] = other.Box[T]
func F(other.Box[string]) {}
`,
			want: map[string]ChangeKind{"F": ChangeBreaking},
		},
		{
			name: "generic type alias rejects unexported alias arg change",
			oldSrc: `package p
type u = int
type Box[T any] struct { V T }
func F(Box[u]) {}
`,
			newSrc: `package p
import "example.com/other"
type u = string
type Box[T any] = other.Box[T]
func F(other.Box[string]) {}
`,
			want: map[string]ChangeKind{"F": ChangeBreaking},
		},
		{
			name: "generic type alias constraint or param order change",
			oldSrc: `package p
import "example.com/other"
type Pair[A, B any] = other.Pair[A, B]
type Box[T any] struct { V T }
func F(Pair[int, string]) {}
`,
			newSrc: `package p
import "example.com/other"
type Pair[A, B any] = other.Pair[B, A]
type Box[T comparable] = other.Box[T]
func F(Pair[int, string]) {}
`,
			want: map[string]ChangeKind{
				"Pair": ChangeBreaking,
				"Box":  ChangeBreaking,
				"F":    ChangeBreaking,
			},
		},
		{
			name: "generic same-package rename via alias",
			oldSrc: `package p
type Old[T any] struct { X T }
`,
			newSrc: `package p
type New[U any] struct { X U; Y int }
type Old[T any] = New[T]
`,
		},
		{
			name: "chained generic type alias",
			oldSrc: `package p
type Box[T any] struct { V T }
func F(Box[int]) {}
`,
			newSrc: `package p
import "example.com/other"
type Mid[T any] = other.Box[T]
type Box[T any] = Mid[T]
func F(other.Box[int]) {}
`,
		},
		{
			name: "inline struct order tags unexported and embedded names matter",
			oldSrc: `package p
type B struct{}
type A = B
func Order(struct{ X int; Y string }) {}
func TagSame(struct{ X int ` + "`json:\"x\"`" + ` }) {}
func TagDiff(struct{ X int ` + "`json:\"x\"`" + ` }) {}
func Unexp(struct{ x int }) {}
func Added(struct{ X int }) {}
func EmbAlias(struct{ A }) {}
`,
			newSrc: `package p
type B struct{}
type A = B
func Order(struct{ Y string; X int }) {}
func TagSame(struct{ X int "json:\"x\"" }) {}
func TagDiff(struct{ X int ` + "`json:\"y\"`" + ` }) {}
func Unexp(struct{ x string }) {}
func Added(struct{ X int; Y int }) {}
func EmbAlias(struct{ B }) {}
`,
			want: map[string]ChangeKind{
				"Order":    ChangeBreaking,
				"TagDiff":  ChangeBreaking,
				"Unexp":    ChangeBreaking,
				"Added":    ChangeBreaking,
				"EmbAlias": ChangeBreaking,
			},
		},
		{
			name: "inline interface and union order independent",
			oldSrc: `package p
import "io"
func I(interface{ io.Reader; any; M() }) {}
func U[T ~int | ~string](T) {}
func UDiff[T ~int | ~string](T) {}
func P((int)) {}
`,
			newSrc: `package p
import "io"
func I(interface{ M(); io.Reader }) {}
func U[T ~string | ~int](T) {}
func UDiff[T ~int | ~bool](T) {}
func P(int) {}
`,
			want: map[string]ChangeKind{"UDiff": ChangeBreaking},
		},
		{
			name: "func to var of aliased func type",
			oldSrc: `package p
func F(int) {}
func G(int) {}
`,
			newSrc: `package p
type MyFunc = func(int)
type VarFunc = func(int, ...string)
var F MyFunc
var G VarFunc
`,
			want: map[string]ChangeKind{"G": ChangeCallCompatible},
		},
		{
			name: "recursive defined type with alias is allowed",
			oldSrc: `package p
type Node struct { Next *Alias }
type Alias = Node
`,
			newSrc: `package p
type Node struct { Next *Node }
type Alias = Node
`,
		},
		{
			name: "generic type alias with compound and container targets",
			oldSrc: `package p
type Ptr[T any] = *T
type Slice[T any] = []T
type Arr[T any] = [2]T
type Map[K comparable, V any] = map[K]V
type Ch[T any] = chan T
type Fn[T any] = func(T, ...T) T
type Str[T any] = struct { V T }
type Iface[T any] = interface { M(T) }
type Approx[T any] interface { ~int | ~string }
var (
	VP1 Ptr[int]
	VP2 Ptr[int]
	VS  Slice[int]
	VA  Arr[int]
	VM  Map[string, int]
	VC  Ch[int]
	VF  Fn[int]
	VSt1 Str[int]
	VSt2 Str[int]
	VI1  Iface[int]
	VI2  Iface[int]
)
func F(Ptr[int], Slice[int], Arr[int], Map[string, int], Ch[int], Fn[int], Str[int], Iface[int]) {}
func G(Ptr[int]) {}
`,
			newSrc: `package p
type Ptr[T any] = *T
type Slice[T any] = []T
type Arr[T any] = [2]T
type Map[K comparable, V any] = map[K]V
type Ch[T any] = chan T
type Fn[T any] = func(T, ...T) T
type Str[T any] = struct { V T }
type Iface[T any] = interface { M(T) }
type Approx[T any] interface { ~string | ~int }
var (
	VP1 *int
	VP2 *string
	VS  []int
	VA  [2]int
	VM  map[string]int
	VC  chan int
	VF  func(int, ...int) int
	VSt1 struct { V int }
	VSt2 Str[string]
	VI1  interface { M(int) }
	VI2  Iface[string]
)
func F(*int, []int, [2]int, map[string]int, chan int, func(int, ...int) int, struct { V int }, interface { M(int) }) {}
func G(Ptr[string]) {}
`,
			want: map[string]ChangeKind{
				"VP2":    ChangeBreaking,
				"VSt2.V": ChangeBreaking,
				"VI2.M":  ChangeBreaking,
				"G":      ChangeBreaking,
			},
		},
		{
			name: "generic type alias with inline constraint union",
			oldSrc: `package p
type Set[T any] = interface { ~[]T | *T }
func F[X Set[int]](X) {}
func G[X Set[int]](X) {}
`,
			newSrc: `package p
type Set[T any] = interface { ~[]T | *T }
func F[X interface { *int | ~[]int }](X) {}
func G[X interface { *string | ~[]string }](X) {}
`,
			want: map[string]ChangeKind{"G": ChangeBreaking},
		},
		{
			name: "array length expressions with import identifiers",
			oldSrc: `package p
import (
	"unsafe"
	p1 "example.com/pkg"
)
var (
	A [(p1.N)]int
	B [p1.N + 1]int
	C [unsafe.Sizeof(p1.G[p1.T]{})]int
	D [unsafe.Sizeof(p1.S{F: p1.N})]int
	E [p1.N]int
)
`,
			newSrc: `package p
import (
	"unsafe"
	p2 "example.com/pkg"
	other "example.com/other"
)
var (
	A [p2.N]int
	B [p2.N + 1]int
	C [unsafe.Sizeof(p2.G[p2.T]{})]int
	D [unsafe.Sizeof(p2.S{F: p2.N})]int
	E [other.N]int
)
`,
			want: map[string]ChangeKind{"E": ChangeBreaking},
		},
		{
			name: "generic alias to defined type rejects non-identity args mismatch",
			oldSrc: `package p
type Pair[A, B any] struct { First A; Second B }
`,
			newSrc: `package p
type Rev[X, Y any] struct { First Y; Second X }
type Pair[A, B any] = Rev[B, A]
`,
			want: map[string]ChangeKind{"Pair": ChangeBreaking},
		},
		{
			name: "generic alias moved out missing alias arg or wrong arity",
			oldSrc: `package p
import "example.com/other"
type Box[T any] = other.Box[T]
type Drop[T any] struct { X T }
`,
			newSrc: `package p
type Box[T any] struct { X T }
type Drop = int
`,
			want: map[string]ChangeKind{"Drop": ChangeBreaking},
		},
		{
			name: "alias to same-named external type is not a cycle",
			oldSrc: `package p
import "example.com/other"
type T = other.T
`,
			newSrc: `package p
import "example.com/other"
type T = other.T
`,
		},
		{
			name: "embedded local interface replaced by its methods",
			oldSrc: `package p
type I interface{ M() }
type J interface { I; N() }
func F(interface{ I; N() }) {}
`,
			newSrc: `package p
type I interface{ M() }
type J interface { M(); N() }
func F(interface{ M(); N() }) {}
`,
		},
		{
			name: "methods moved into embedded local interface",
			oldSrc: `package p
type I interface{ M() }
type J interface { M(); N() }
func F(interface{ M(); N() }) {}
`,
			newSrc: `package p
type I interface{ M() }
type J interface { I; N() }
func F(interface{ I; N() }) {}
`,
		},
		{
			name: "embedded interface via alias and generic instantiation",
			oldSrc: `package p
type I interface{ M() }
type A = I
type G[T any] interface{ Get() T }
type J interface { A; G[int] }
`,
			newSrc: `package p
type I interface{ M() }
type A = I
type G[T any] interface{ Get() T }
type J interface { M(); Get() int }
`,
		},
		{
			name: "embedded local interface changes are reported",
			oldSrc: `package p
type I interface{ M(); unexp() }
type J interface { I; N() }
type L interface{ P() }
type K interface { L }
`,
			newSrc: `package p
type I interface{ M(int); O() }
type J interface { I; N() }
type L interface{ P() }
type K interface { L; O() }
`,
			want: map[string]ChangeKind{
				"I.M": ChangeBreaking,
				"J.M": ChangeBreaking,
				"K.O": ChangeBreaking,
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			oldAPI := parseAPI(t, "v1.0.0", tc.oldSrc)
			newAPI := parseAPI(t, "v1.1.0", tc.newSrc)
			got := maps.Collect(oldAPI.Changes(newAPI))
			if len(got) == 0 && len(tc.want) == 0 {
				return
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("changes mismatch (-want +got):\n%s", diff)
			}
		})
	}

	t.Run("definition and doc through local alias", func(t *testing.T) {
		src := `package p

type impl struct {
	// Field X doc.
	X int
}

// M doc.
func (impl) M() {}

// Exported alias doc.
type A = impl

type G[T any] = []T
`
		api := parseAPI(t, "v1.0.0", src)
		if got, want := api.Definition("A"), "type A = impl"; got != want {
			t.Errorf("Definition(A) = %q, want %q", got, want)
		}
		if got, want := api.Definition("A.X"), "A.X int"; got != want {
			t.Errorf("Definition(A.X) = %q, want %q", got, want)
		}
		if got, want := api.Definition("A.M"), "func (A) M()"; got != want {
			t.Errorf("Definition(A.M) = %q, want %q", got, want)
		}
		if got, want := api.Definition("G"), "type G[any] = []#0"; got != want {
			t.Errorf("Definition(G) = %q, want %q", got, want)
		}
		if got, want := api.Doc("A.X"), "Field X doc."; got != want {
			t.Errorf("Doc(A.X) = %q, want %q", got, want)
		}
		if got, want := api.Doc("A.M"), "M doc."; got != want {
			t.Errorf("Doc(A.M) = %q, want %q", got, want)
		}
	})
}

func TestAliasCycleError(t *testing.T) {
	testCases := []struct {
		name string
		src  string
	}{
		{"self cycle", "package p\ntype A = A\n"},
		{"mutual cycle", "package p\ntype A = B\ntype B = A\n"},
		{"compound cycle", "package p\ntype A = *B\ntype B = []A\n"},
		{"array cycle", "package p\ntype A = [2]A\n"},
		{"map cycle", "package p\ntype A = map[string]B\ntype B = chan A\n"},
		{"func cycle", "package p\ntype A = func(A, ...A) A\n"},
		{"struct cycle", "package p\ntype A = struct { X A }\n"},
		{"interface method cycle", "package p\ntype A = interface { M(A) }\n"},
		{"interface embed union cycle", "package p\ntype A = interface { ~A | int }\n"},
		{"generic alias constraint cycle", "package p\ntype A[T A[T]] = int\n"},
		{"generic alias cycle", "package p\ntype G[T any] = G[*T]\n"},
		{"builtin shadow self cycle", "package p\ntype byte = byte\n"},
		{"method on cyclic alias", "package p\ntype A = B\ntype B = A\nfunc (A) M() {}\n"},
		{"embedded cyclic alias", "package p\ntype A = B\ntype B = A\ntype S struct { A }\n"},
		{"embedded struct alias cycle", "package p\ntype A = struct { B }\ntype B = struct { A }\n"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			f, err := parser.ParseFile(token.NewFileSet(), "p.go", tc.src, 0)
			if err != nil {
				t.Fatalf("ParseFile: %v", err)
			}
			if _, err := NewAPI("p", "v1.0.0", []*ast.File{f}); err == nil {
				t.Errorf("NewAPI(%s): expected error for alias cycle, got nil", tc.name)
			}
		})
	}
}
