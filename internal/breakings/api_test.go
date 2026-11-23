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
			gotMethods = append(gotMethods, typeName+"."+fn.Name.Name)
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
		oldFile, err := parser.ParseFile(fset, f.Name, strings.Join(oldLines, "\n"), 0)
		if err != nil {
			t.Fatalf("parser.ParseFile(%q) (old): %v", f.Name, err)
		}
		newFile, err := parser.ParseFile(fset, f.Name, strings.Join(newLines, "\n"), 0)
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
			if !typesEqual(got[i], want[i]) {
				t.Errorf("var #%d: got %v (%T), want %v", i, got[i], got[i], want[i])
			}
		}
		if typesEqual(universeInt, localInt) {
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
		{"S.I", "S.I int", "S.I interface{}"},
		{"S.H", "S.H int32", ""},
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
			wantDefOld:  "func F(string)",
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
