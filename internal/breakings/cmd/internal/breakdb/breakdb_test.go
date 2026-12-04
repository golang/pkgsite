// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package breakdb

import (
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"golang.org/x/pkgsite/internal/godoc"
)

func TestBreakablePackagesQuery(t *testing.T) {
	got := breakablePackagesQuery()
	want := `
		SELECT DISTINCT ON (p.path) p.path, d.source
		FROM modules m
		INNER JOIN units u ON u.module_id = m.id
		INNER JOIN paths p ON p.id = u.path_id
		INNER JOIN documentation d ON d.unit_id = u.id
		WHERE m.module_path = $1
		  AND m.version = $2
		  AND u.name != 'main'
		  AND d.source IS NOT NULL
		ORDER BY
			p.path,
			CASE
				WHEN d.goos = 'all' AND d.goarch = 'all' THEN 0
				WHEN d.goos = 'linux' AND d.goarch = 'amd64' THEN 1
				WHEN d.goos = 'windows' AND d.goarch = 'amd64' THEN 2
				WHEN d.goos = 'darwin' AND d.goarch = 'amd64' THEN 3
				WHEN d.goos = 'js' AND d.goarch = 'wasm' THEN 4
				ELSE 5
			END,
			d.goos,
			d.goarch
	`
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("breakablePackagesQuery mismatch (-want, +got):\n%s", diff)
	}
}

func TestPackageAPI(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", "package p\nfunc F() {}\n", parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	docPkg := godoc.NewPackage(fset, nil)
	docPkg.AddFile(f, true)
	encoded, err := docPkg.Encode(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	p := newPackage("example.com/m/p", "v1.0.0", encoded)
	if len(p.source) == 0 {
		t.Fatal("source empty before API() call")
	}
	api1, err := p.API()
	if err != nil {
		t.Fatalf("API() error = %v", err)
	}
	if p.source != nil {
		t.Error("source not released after API() call")
	}
	if got := api1.Definition("F"); got != "func F()" {
		t.Errorf("Definition(F) = %q, want %q", got, "func F()")
	}
	api2, err := p.API()
	if err != nil {
		t.Fatalf("second API() error = %v", err)
	}
	if api1 != api2 {
		t.Error("second API() call did not return cached API")
	}

	bad := newPackage("example.com/m/bad", "v1.0.0", []byte("not an encoded package"))
	if _, err := bad.API(); err == nil || !strings.Contains(err.Error(), "example.com/m/bad@v1.0.0: decoding package:") {
		t.Errorf("bad.API() error = %v, want wrapped decoding error", err)
	}
}
