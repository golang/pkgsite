// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package breakings

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

func TestExemptionRegexps(t *testing.T) {
	tests := []struct {
		doc  string
		want bool
	}{
		{"This symbol is not subject to the Go 1 compatibility guarantee.", true},
		{"Not subject to backwards compatibility guarantee.", true},
		{"This is an implementation detail.", true},
		{"These are implementation details.", true},
		{"Do not use directly.", true},
		{"Must not be used directly.", true},
		{"Not intended to be used directly.", true},
		{"This API is unstable.", true},
		{"This function is not yet stable.", true},
		{"Not considered stable.", true},
		{"Not guaranteed to be stable.", true},
		{"This package should only ever be imported by generated messages.", true},
		{"This is a stable public API.", false},
		{"should not be used directly by anything", true},
		{"This function is EXPERIMENTAL and may be changed", true},

		// Additional true positives from open-source corpus.
		{"should not be used be directly by anything", true}, // verbatim typo from prometheus/client_golang
		{"This package is partially excluded from semantic version requirements.", true},
		{"It is not covered by the semantic versioning compatibility guarantee.", true},
		{"There is no backward compatibility guarantee.", true},
		{"This interface is not part of the stability guarantee.", true},
		{"Updates to the spec will not be considered a breaking change.", true},
		// Reserving the right to add methods exempts only added methods; see mayAddMethodsRegexp.
		{"Warning: Methods may be added to this interface in minor releases.", false},
		{"Package internal_gengo is internal to the protobuf module.", true},
		{"It is meant for grpc-internal usage and is not intended to be imported directly by users.", true},
		{"It's for gRPC internal test only.", true},
		{"This is intended for gRPC-internal use ONLY.", true},
		{"Package utilities provides members for internal use in grpc-gateway.", true},
		{"This is exposed here only for internal use.", true},
		{"This function is only used internally, and will be removed in the next release.", true},
		{"This is internal, do not use.", true},
		{"This library will likely only be of use for users internal to MongoDB.", true},
		{"Package utils contains internal helper functions for go-ethereum commands.", true},
		{"RangeAllocation is not a public type.", true},
		{"This object is not an API and can be changed from one release to the next.", true},
		{"It is not intended for external consumption.", true},
		{"Disclaimer: users should NEVER reference this package directly.", true},
		{"It is not meant to be called directly.", true},
		{"Do not import terst directly.", true},
		{"This package is under experiments and the API might be changed.", true},
		{"Package experimental contains xds implementation, still in experimental state.", true},
		{"Notice: Experimental Preview.", true},
		{"EXPERIMENTAL: This API is subject to change.", true},
		{"EXPERIMENTAL and subject to change.", true},
		{"Experimental feature; subject to change or removal.", true},
		{"DISCLAIMER: this is an alpha API.", true},
		{"Package discv5 is a prototype implementation.", true},
		{"This interface can change at any time.", true},
		{"The API may change without advance notice during the preview period.", true},
		{"This facility is used for testing purposes only.", true},
		{"This routine is used for testing and debugging only.", true},
		{"This routine is used for testing and analysis only.", true},
		{"This is only meant for testing.", true},
		{"Soft-release feature.", true},
		{"Go defines js \"EXPERIMENTAL... exempt from the Go compatibility promise.\"", true},
		{"Provider-defined function support is offered without compatibility promises.", true},
		{"It is not covered by the semantic versioning compatibility.", true},
		{"Experimental: Firestore Pipelines is currently in preview and is subject to potential breaking changes.", true},
		{"All features here may be changed or deleted at any time.", true},
		{"It is not intended for users to directly interact with.", true},
		{"Experimental.", true},
		{"XTransforms is a list of transforms. Experimental.", true},
		{"It should be considered an internal package, as of Go 1.4.", true},
		{"The live module is experimental.", true},
		{"This package is a work-in-progress.", true},
		{"This API is beta.", true},
		{"This function is only available internally, it is not part of the external API.", true},
		{"This case is not part of the contract and is subject to change.", true},
		{"These APIs are used internally by Kibana.", true},
		{"Not subject to compatibility policies.", true},
		{"Package foo is internal", true},
		{"This feature is currently experimental and its API surface may change.", true},
		{"Changes are not considered breaking changes.", true},
		{"This is not an API", true},
		{"This package is internal; do not use.", true},
		{"Package foo is internal  Do not use.", true},
		{"Foo. This is currently an experimental feature.", true},
		{"Foo does things.  Foo is experimental.", true},
		{"Experimental. Foo computes bar.", true},
		// A blank comment line becomes two spaces (see cleanDoc).
		{"See: https://example.com/x.html  Experimental.", true},
		{"Pipe connects things.  Experimental: subject to change.", true},
		{"Does things.  Pipe is experimental.", true},
		{"Does things.  Experimental and subject to change.", true},

		// False-positive regressions (should not exempt).
		{"", false},
		{"You must use a credential that is not an API key.", false},
		{"The splitting criterion is based on Lucene document IDs, which are not stable across changes to the index.", false},
		{"Number of routing shards specifies the hashing space that is used internally to distribute documents across shards.", false},
		{"It is used internally in the default parsing of hstores, but is exported for use in custom code.", false},
		{"Typically cache implementations deal with internal implementation details at the backend level.", false},
		{"In most cases applications will not import this package directly.", false},
		// Specific feature, not a symbol or package.
		{"Connection Sharing (Multiplexing) Note: This feature is EXPERIMENTAL and subject to change.", false},
		{"Because of the internal buffering an error returned by Exec() might not be related.", false},
		{"The Client has internal state (watchers and leases).", false},
		{"Package klog implements logging analogous to the Google-internal C++ INFO/ERROR/V setup.", false},
		{"HTTP 500 - Internal Server Error.", false},
		{"Package fxevent defines a means of changing how Fx logs internal events.", false},
		{"ParseInternal whether swag should parse internal packages.", false},
		{"See internal/x for information about the experimental features.", false},
		{"Deprecated: use experimental.WithRecvBufferPool instead.", false},
		{"Compression [Experimental] Per message compression extensions are experimentally supported.", false},
		{"Use of compression is experimental and may result in decreased performance.", false},
		{"# Experimental gRPC API This package includes support for the Cloud Storage gRPC API.", false},
		{"This target had previously only experimental status because of a now resolved memory leak.", false},
		{"CommonAPIClient is the common methods between stable and experimental versions of APIClient.", false},
		{"HasExperimental checks if the backend supports experimental features.", false},
		{"Backend is empty so that the package can compile in non-experimental.", false},
		{"The read cursor is an opaque implementation detail that you cannot access.", false},
		{"See fyne.io/cloud package for implementation details.", false},
		{"Requests execution against the pending block, not the stable head of the chain.", false},
		{"Does not copy the slice. This is a stable API.", false},
		{"For example, 1.8.13-unstable-21c059b6 for unstable releases.", false},
		{"If the volume is referenced by a container it is not removed This is called directly from the remote API.", false},
		{"Packages should not reference these interfaces directly, only implement them.", false},
		{"This value is not reused directly.", false},
		{"This is not part of the contractor agreement.", false},
		{"This is not a public symbolizer.", false},
		{"This is internal state used by the cache.", false},
		{"Deprecated: see pkg.Foo is experimental.", false},
		{"See pkg.experimental. It has details.", false},
	}
	for _, tt := range tests {
		got, _ := exemptDoc(tt.doc)
		if (got != "") != tt.want {
			t.Errorf("doc %q: exemptDoc=%q, want match=%v", tt.doc, got, tt.want)
		}
	}
}

func TestExemptions(t *testing.T) {
	mustAPI := func(t *testing.T, pkgPath, src string) *API {
		t.Helper()
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "p.go", src, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		api, err := NewAPI(pkgPath, "v1.0.0", []*ast.File{f})
		if err != nil {
			t.Fatal(err)
		}
		return api
	}

	oldPkgExempt := mustAPI(t, "example.com/foo", `
// Package foo is not subject to the Go 1 compatibility guarantee.
package foo

var Bar int
`)

	oldPkgNotExempt := mustAPI(t, "example.com/foo", `
// Package foo is a stable package.
package foo

// Bar is an implementation detail.
var Bar int

// S is a stable struct.
type S struct {
	// X is experimental.
	X int
	Y int
	Inner struct {
		// Nested is unstable.
		Nested int
		Normal int
		XXX_Nested int
	}
	// ExemptInner is experimental.
	ExemptInner struct {
		Field int
	}
}

// M is unstable.
func (S) M() {}

func (S) XXX_Method() {}

// I is a stable interface.
type I interface {
	// IM is unstable.
	IM()
	XXX_IM()
	Stable()
}

// A is a stable alias.
type A = struct {
	// AF is experimental.
	AF int
	XXX_AF int
	Stable int
}

// ExemptType is only for testing.
type ExemptType struct {
	Field int
}

type embedded struct {
	// Shadowed is experimental.
	Shadowed int
	// Promoted is experimental.
	Promoted int
}

type WithShadow struct {
	embedded
}

// Shadowed is a stable public method.
func (WithShadow) Shadowed() {}

func XXX_Unmarshal() {}

type XXX_Type struct {
	Field int
}

type Foo struct {
	XXX_unrecognized []byte
}

type FileDescriptorResponse struct {
	XXX_sizecache int32
}

// Named is a stable type.
type Named struct{}

// NM is unstable.
func (Named) NM() {}

func (Named) Stable() {}

// NamedAlias is a stable alias.
type NamedAlias = Named

type local struct {
	// LF is experimental.
	LF int
}

// LocalAlias is a stable alias.
type LocalAlias = local
`)

	t.Run("PackageExemptReason", func(t *testing.T) {
		var nilAPI *API
		if got := nilAPI.PackageExemptReason(); got != "" {
			t.Errorf("nilAPI.PackageExemptReason() = %q, want empty", got)
		}
		if got := oldPkgNotExempt.PackageExemptReason(); got != "" {
			t.Errorf("oldPkgNotExempt.PackageExemptReason() = %q, want empty", got)
		}
		wantSub := "not subject to the Go 1 compatibility guarantee"
		if got := oldPkgExempt.PackageExemptReason(); !strings.Contains(got, wantSub) {
			t.Errorf("oldPkgExempt.PackageExemptReason() = %q, want containing %q", got, wantSub)
		}
		// Long package docs should produce a bounded reason containing only the matched substring.
		longPadding := strings.Repeat("word ", 500)
		longPkg := mustAPI(t, "example.com/long", "// Package long "+longPadding+"This package is unstable.\npackage long\n")
		gotLong := longPkg.PackageExemptReason()
		if !strings.Contains(gotLong, "is unstable") || strings.Contains(gotLong, longPadding) {
			t.Errorf("longPkg.PackageExemptReason() = %q (len %d), want bounded match containing %q", gotLong, len(gotLong), "is unstable")
		}
		privPkg := mustAPI(t, "example.com/private/foo", "package foo\nvar Bar int\n")
		if got := privPkg.PackageExemptReason(); !strings.Contains(got, "'private' in import path") {
			t.Errorf("privPkg.PackageExemptReason() = %q, want containing %q", got, "'private' in import path")
		}
		pathTests := []struct {
			path string
			want bool
		}{
			{"example.com/private/foo", true},
			{"example.com/foo/private", true},
			{"private", true},
			{"example.com/privatekey/foo", false},
			{"example.com/myprivate", false},
			{"", false},
		}
		for _, tt := range pathTests {
			pkg := mustAPI(t, tt.path, "package foo\nvar Bar int\n")
			if got := pkg.PackageExemptReason() != ""; got != tt.want {
				t.Errorf("PackageExemptReason for path %q: got exempt=%v, want %v", tt.path, got, tt.want)
			}
		}
	})

	symbolTests := []struct {
		sym     string
		wantSub string // empty means expect not exempt ("")
	}{
		{"Bar", "is an implementation detail"},
		{"S.X", "X is experimental"},
		{"S.Y", ""},
		{"S.Inner.Nested", "is unstable"},
		{"S.Inner.Normal", ""},
		{"S.Inner.XXX_Nested", "likely protobuf internal symbol"},
		{"S.ExemptInner.Field", "ExemptInner is experimental"},
		{"S.M", "is unstable"},
		{"S.XXX_Method", "likely protobuf internal symbol"},
		{"I.IM", "is unstable"},
		{"I.XXX_IM", "likely protobuf internal symbol"},
		{"I.Stable", ""},
		{"A.AF", "AF is experimental"},
		{"A.XXX_AF", "likely protobuf internal symbol"},
		{"A.Stable", ""},
		{"ExemptType.Field", "only for testing"},
		{"WithShadow.Promoted", "Promoted is experimental"},
		{"WithShadow.Shadowed", ""},
		{"XXX_Unmarshal", "likely protobuf internal symbol"},
		{"XXX_Type.Field", "likely protobuf internal symbol"},
		{"Foo.XXX_unrecognized", "likely protobuf internal symbol"},
		{"FileDescriptorResponse.XXX_sizecache", "likely protobuf internal symbol"},
		{"NamedAlias.NM", "is unstable"},
		{"NamedAlias.Stable", ""},
		{"LocalAlias.LF", "LF is experimental"},
		{"XXX_Missing", ""},
		{"DoesNotExist.XXX_foo", ""},
		{"S.XXX_Missing", ""},
		{"I.XXX_Missing", ""},
		{"Unknown", ""},
		{"", ""},
	}

	t.Run("SymbolExemptReason", func(t *testing.T) {
		var nilAPI *API
		for _, sym := range []string{"Bar", "XXX_Unmarshal"} {
			if got := nilAPI.SymbolExemptReason(sym); got != "" {
				t.Errorf("nilAPI.SymbolExemptReason(%q) = %q, want empty", sym, got)
			}
			if got := (&API{}).SymbolExemptReason(sym); got != "" {
				t.Errorf("zeroAPI.SymbolExemptReason(%q) = %q, want empty", sym, got)
			}
		}
		for _, tt := range symbolTests {
			got := oldPkgNotExempt.SymbolExemptReason(tt.sym)
			if tt.wantSub == "" {
				if got != "" {
					t.Errorf("SymbolExemptReason(%q) = %q, want empty", tt.sym, got)
				}
			} else if !strings.Contains(got, tt.wantSub) {
				t.Errorf("SymbolExemptReason(%q) = %q, want containing %q", tt.sym, got, tt.wantSub)
			}
		}
	})

	t.Run("package exempt predicate", func(t *testing.T) {
		if oldPkgExempt.PackageExemptReason() == "" {
			t.Error("oldPkgExempt.PackageExemptReason() = \"\", want non-empty")
		}
		if r := oldPkgNotExempt.PackageExemptReason(); r != "" {
			t.Errorf("oldPkgNotExempt.PackageExemptReason() = %q, want empty", r)
		}
		privPkg := mustAPI(t, "example.com/private/foo", "package foo\nvar Bar int\n")
		if privPkg.PackageExemptReason() == "" {
			t.Error("privPkg.PackageExemptReason() = \"\", want non-empty")
		}
	})

	t.Run("symbol exempt predicate", func(t *testing.T) {
		var nilAPI *API
		if nilAPI.SymbolExemptReason("Bar") != "" || nilAPI.SymbolExemptReason("XXX_Unmarshal") != "" {
			t.Error("nilAPI.SymbolExemptReason returned non-empty, want empty")
		}
		if (&API{}).SymbolExemptReason("Bar") != "" || (&API{}).SymbolExemptReason("XXX_Unmarshal") != "" {
			t.Error("zeroAPI.SymbolExemptReason returned non-empty, want empty")
		}
		for _, tt := range symbolTests {
			want := tt.wantSub != ""
			if got := oldPkgNotExempt.SymbolExemptReason(tt.sym) != ""; got != want {
				t.Errorf("SymbolExemptReason(%q) != \"\" = %v, want %v", tt.sym, got, want)
			}
		}
	})
}
