// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package breakings

//lint:file-ignore U1000 Will be used in a subsequent CL.

import (
	"go/ast"
	"go/token"
	"maps"
	"path"
	"strconv"
	"strings"
	"unicode"
)

// fileImports returns a map from local package identifier to import path for
// the imports declared in file.
//
// Explicit import names (import foo "a/b") are exact and always take
// precedence. For unnamed imports (import "a/b"), the identifier is inferred
// from the import path since we only have the package's own AST; ambiguous
// inferred names shared by different unnamed imports in the same tier are
// omitted. Note that because we do not load imported packages, adding a second
// unnamed /v2+ import in a later version can make the "v2" fallback ambiguous
// and stop resolving a package whose package clause is `package v2`.
func fileImports(file *ast.File) map[string]string {
	// Collect identifier->path mappings in four tiers so higher-certainty names
	// always override lower-certainty ones regardless of import order, and
	// collisions among inferred names can be dropped without hiding stronger
	// matches:
	//   - exact: explicitly named imports (`import foo "a/b"`), guaranteed exact.
	//   - exactBase: unstripped last path segment of an unnamed import
	//     (`import "a/b"` -> "b", `import "k8s.io/api/core/v1"` -> "v1").
	//   - derived: inferred name obtained by stripping `/v2+`, `go-`, or
	//     truncating at non-identifier punctuation (`"math/rand/v2"` -> "rand",
	//     `"gopkg.in/yaml.v3"` -> "yaml", `"example.com/foo-bar"` -> "foo").
	//   - fallback: raw version segment for unnamed /v2+ imports (`"v2"` for
	//     `k8s.io/api/autoscaling/v2`, whose package clause may be `package v2`).
	// In exactBase, derived, and fallback, a value of "" marks a collision
	// between two different unnamed imports (ambiguous).
	exact := map[string]string{}
	exactBase := map[string]string{}
	derived := map[string]string{}
	fallback := map[string]string{}

	addUnique := func(m map[string]string, name, importPath string) {
		if name == "" {
			return
		}
		if prev, exists := m[name]; exists {
			if prev != importPath {
				m[name] = "" // ambiguous
			}
			return
		}
		m[name] = importPath
	}

	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil || importPath == "" {
			continue
		}
		if spec.Name != nil { // import name "path"
			if spec.Name.Name != "_" && spec.Name.Name != "." {
				exact[spec.Name.Name] = importPath
			}
			continue
		}
		// Unnamed import: infer the local package identifier from importPath.
		// Unstripped last segments go in exactBase so that e.g. both
		// "k8s.io/api/autoscaling" (package autoscaling) and
		// "k8s.io/api/autoscaling/v2" (package v2) can coexist without masking
		// "autoscaling". For /v2+ paths, the raw version segment (vSuffix, e.g.
		// "v2") is also placed in fallback for packages whose package clause
		// uses the version name.
		name, vSuffix, isExactBase := assumedImportName(importPath)
		if isExactBase {
			addUnique(exactBase, name, importPath)
		} else {
			addUnique(derived, name, importPath)
		}
		if vSuffix != "" {
			addUnique(fallback, vSuffix, importPath)
		}
	}

	// Merge tiers in ascending precedence: fallback < derived < exactBase < exact.
	// Ambiguous entries (value == "") are skipped and delete any lower-tier
	// mapping for the same identifier so an unsafe guess cannot leak through.
	// Explicit names always win.
	res := make(map[string]string)
	mergeTier := func(tier map[string]string) {
		for k, v := range tier {
			if v != "" {
				res[k] = v
			} else {
				delete(res, k)
			}
		}
	}
	mergeTier(fallback)
	mergeTier(derived)
	mergeTier(exactBase)
	maps.Copy(res, exact)
	return res
}

// assumedImportName guesses the local package identifier of an unnamed import
// path. It is similar to importPathToAssumedName in
// internal/godoc/importer/importer.go (copied from
// golang.org/x/tools/internal/imports.ImportPathToAssumedName), except that it:
//   - preserves /v0 and /v1 as package names (only /v2+ are Go module major
//     version suffixes),
//   - returns the raw version segment as fallback for /v2+ paths whose package
//     clause uses the version name (e.g. k8s.io/api/autoscaling/v2),
//   - validates the result with token.IsIdentifier (rejecting keywords and "_"),
//   - reports whether name equals the unstripped last path segment (exactBase).
func assumedImportName(importPath string) (name, fallback string, exactBase bool) {
	base := path.Base(importPath)
	exactBase = true
	if isMajorVersionSuffix(base) {
		if dir := path.Dir(importPath); dir != "." {
			fallback = base
			// For a two-segment path like "example.com/v2", dir is the host
			// name "example.com", which truncates at '.' to "example"
			// (matching x/tools' ImportPathToAssumedName).
			base = path.Base(dir)
			exactBase = false
		}
	}
	if trimmed, ok := strings.CutPrefix(base, "go-"); ok {
		base = trimmed
		exactBase = false
	}
	if i := strings.IndexFunc(base, func(r rune) bool { return !isIdentifierRune(r) }); i >= 0 {
		base = base[:i]
		exactBase = false
	}
	if base == "_" || !token.IsIdentifier(base) {
		return "", fallback, false
	}
	return base, fallback, exactBase
}

// isMajorVersionSuffix reports whether elem is a Go module major version path
// element ("v2", "v3", ..., with no leading zero).
func isMajorVersionSuffix(elem string) bool {
	n, ok := strings.CutPrefix(elem, "v")
	if !ok || n == "" || n[0] == '0' || n == "1" {
		return false
	}
	return strings.TrimLeft(n, "0123456789") == ""
}

func isIdentifierRune(ch rune) bool {
	return ch == '_' || unicode.IsLetter(ch) || unicode.IsDigit(ch)
}
