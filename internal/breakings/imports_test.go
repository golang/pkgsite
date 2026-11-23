// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package breakings

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestFileImports(t *testing.T) {
	parse := func(t *testing.T, src string) *ast.File {
		t.Helper()
		f, err := parser.ParseFile(token.NewFileSet(), "p.go", src, 0)
		if err != nil {
			t.Fatalf("ParseFile: %v", err)
		}
		return f
	}

	testCases := []struct {
		name string
		src  string
		want map[string]string
	}{
		{
			name: "no imports",
			src:  "package p\n",
			want: map[string]string{},
		},
		{
			name: "named and unnamed imports",
			src: `package p
import (
	"io"
	"example.com/pkg"
	alias "example.com/other"
	"example.com/go-rand"
	"gopkg.in/yaml.v3"
	"k8s.io/api/core/v1"
	"k8s.io/api/autoscaling/v2"
)
`,
			want: map[string]string{
				"io":          "io",
				"pkg":         "example.com/pkg",
				"alias":       "example.com/other",
				"rand":        "example.com/go-rand",
				"yaml":        "gopkg.in/yaml.v3",
				"v1":          "k8s.io/api/core/v1",
				"autoscaling": "k8s.io/api/autoscaling/v2",
				"v2":          "k8s.io/api/autoscaling/v2",
			},
		},
		{
			name: "blank and dot imports ignored",
			src: `package p
import (
	_ "example.com/side"
	. "example.com/dot"
	"example.com/keep"
)
`,
			want: map[string]string{
				"keep": "example.com/keep",
			},
		},
		{
			name: "ambiguous unnamed imports omitted",
			src: `package p
import (
	"example.com/a/foo"
	"example.com/b/foo"
	"k8s.io/api/autoscaling/v2"
	"k8s.io/api/batch/v2"
	"example.com/dup"
	"example.com/dup"
	"github.com/satori/go.uuid"
	""
	ok "example.com/explicit"
)
`,
			want: map[string]string{
				"autoscaling": "k8s.io/api/autoscaling/v2",
				"batch":       "k8s.io/api/batch/v2",
				"dup":         "example.com/dup",
				"ok":          "example.com/explicit",
			},
		},
		{
			name: "exact base segment beats derived guess",
			src: `package p
import (
	"k8s.io/api/autoscaling"
	"k8s.io/api/autoscaling/v2"
	"example.com/foo"
	"example.com/foo-bar"
)
`,
			want: map[string]string{
				"autoscaling": "k8s.io/api/autoscaling",
				"v2":          "k8s.io/api/autoscaling/v2",
				"foo":         "example.com/foo",
			},
		},
		{
			name: "ambiguous higher tier deletes fallback",
			src: `package p
import (
	"example.com/a/go-v2"
	"example.com/b/go-v2"
	"example.com/pkg/v2"
)
`,
			want: map[string]string{
				"pkg": "example.com/pkg/v2",
			},
		},
		{
			name: "ambiguous exactBase deletes derived",
			src: `package p
import (
	"example.com/a/foo"
	"example.com/b/foo"
	"example.com/foo/v2"
)
`,
			want: map[string]string{
				"v2": "example.com/foo/v2",
			},
		},
		{
			name: "three imports repeating collided name stay omitted",
			src: `package p
import (
	"example.com/a/foo"
	"example.com/b/foo"
	"example.com/a/foo"
)
`,
			want: map[string]string{},
		},
		{
			name: "explicit import overrides assumed name",
			src: `package p
import (
	"example.com/a/foo"
	foo "example.com/explicit"
)
`,
			want: map[string]string{
				"foo": "example.com/explicit",
			},
		},
		{
			name: "explicit import overrides ambiguous lower tier",
			src: `package p
import (
	"example.com/a/foo"
	"example.com/b/foo"
	foo "example.com/explicit"
)
`,
			want: map[string]string{
				"foo": "example.com/explicit",
			},
		},
		{
			name: "blank and dot v2 imports do not pollute fallback",
			src: `package p
import (
	_ "example.com/a/v2"
	. "example.com/b/v2"
	"example.com/c/v2"
)
`,
			want: map[string]string{
				"c":  "example.com/c/v2",
				"v2": "example.com/c/v2",
			},
		},
		{
			name: "raw string import literals",
			src:  "package p\nimport (\n\t`io`\n\talias `example.com/pkg`\n)\n",
			want: map[string]string{
				"io":    "io",
				"alias": "example.com/pkg",
			},
		},
		{
			name: "non-ASCII import identifier",
			src: `package p
import "example.com/αβ"
`,
			want: map[string]string{
				"αβ": "example.com/αβ",
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := fileImports(parse(t, tc.src))
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("fileImports mismatch (-want +got):\n%s", diff)
			}
		})
	}

	t.Run("unquoted import spec ignored", func(t *testing.T) {
		f := &ast.File{
			Imports: []*ast.ImportSpec{
				{Path: &ast.BasicLit{Kind: token.STRING, Value: "unquoted"}},
				{Path: &ast.BasicLit{Kind: token.STRING, Value: `"io"`}},
			},
		}
		got := fileImports(f)
		want := map[string]string{"io": "io"}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("fileImports mismatch (-want +got):\n%s", diff)
		}
	})
}

func TestAssumedImportName(t *testing.T) {
	tests := []struct {
		path          string
		wantName      string
		wantFallback  string
		wantExactBase bool
	}{
		{"io", "io", "", true},
		{"encoding/json", "json", "", true},
		{"math/rand/v2", "rand", "v2", false},
		{"example.com/pkg/v10", "pkg", "v10", false},
		{"example.com/pkg/v999999999999999999999999999999", "pkg", "v999999999999999999999999999999", false},
		{"example.com/go-rand", "rand", "", false},
		{"example.com/go-rand/v2", "rand", "v2", false},
		{"gopkg.in/yaml.v3", "yaml", "", false},
		{"gopkg.in/mgo.v2/bson", "bson", "", true},
		{"github.com/satori/go.uuid", "", "", false}, // truncates to "go", a keyword
		{"example.com/type", "", "", false},          // Go keyword
		{"example.com/chan", "", "", false},          // Go keyword
		{"example.com/go-func", "", "", false},       // Go keyword after stripping "go-"
		{"k8s.io/api/core/v1", "v1", "", true},
		{"k8s.io/api/core/v0", "v0", "", true},
		{"k8s.io/api/autoscaling/v2", "autoscaling", "v2", false},
		{"k8s.io/api/admission/v1beta1", "v1beta1", "", true},
		{"v2", "v2", "", true},
		{"example.com/v", "v", "", true},
		{"example.com/pkg/v2a", "v2a", "", true},
		{"example.com/v2", "example", "v2", false},
		{"example.com/v2/v2", "v2", "v2", false},
		{"example.com/foo_bar", "foo_bar", "", true},
		{"example.com/αβ", "αβ", "", true},
		{"example.com/αβ-pkg", "αβ", "", false},
		{"example.com/go-", "", "", false},
		{"example.com/0bad", "", "", false},
		{"example.com/_", "", "", false},
		{"example.com/foo/v02", "v02", "", true},
		{".", "", "", false},
		{"/", "", "", false},
		{"/v2", "", "v2", false},
	}
	for _, tc := range tests {
		gotName, gotFallback, gotExact := assumedImportName(tc.path)
		if gotName != tc.wantName || gotFallback != tc.wantFallback || gotExact != tc.wantExactBase {
			t.Errorf("assumedImportName(%q) = (%q, %q, %t), want (%q, %q, %t)",
				tc.path, gotName, gotFallback, gotExact, tc.wantName, tc.wantFallback, tc.wantExactBase)
		}
	}
}
