// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package breakdb reads the packages relevant to breaking-change analysis from
// a pkgsite database.
//
// The relevant ("breakable") packages at a version are those that other modules
// can import: all but commands and internal packages.
package breakdb

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"golang.org/x/pkgsite/internal"
	"golang.org/x/pkgsite/internal/breakings"
	"golang.org/x/pkgsite/internal/godoc"
	"golang.org/x/pkgsite/internal/postgres"
)

// A Package is a package at a particular module version.
type Package struct {
	Path    string
	Version string
	source  []byte         // encoded godoc.Package; nil once api is set
	api     *breakings.API // constructed on demand
}

// newPackage returns a Package whose API will be constructed from source, an
// encoded godoc.Package.
func newPackage(path, version string, source []byte) *Package {
	return &Package{Path: path, Version: version, source: source}
}

// NewPackageFromAPI returns a Package with an already-constructed API.
func NewPackageFromAPI(path, version string, api *breakings.API) *Package {
	return &Package{Path: path, Version: version, api: api}
}

// API returns the API of the package, constructing it on the first call.
// The encoded source is released after the API is constructed.
func (p *Package) API() (*breakings.API, error) {
	if p.api != nil {
		return p.api, nil
	}
	gpkg, err := godoc.DecodePackage(p.source)
	if err != nil {
		return nil, fmt.Errorf("%s@%s: decoding package: %w", p.Path, p.Version, err)
	}
	api, err := breakings.NewAPIFromPackage(p.Path, p.Version, gpkg)
	if err != nil {
		return nil, fmt.Errorf("%s@%s: constructing API: %w", p.Path, p.Version, err)
	}
	p.api = api
	p.source = nil
	return api, nil
}

// BreakablePackages returns the packages of modulePath at version for which
// a breaking change matters, keyed by package path. Those are the packages
// that other modules can import: all but commands and internal packages.
//
// Each path maps to a single documentation source, chosen in the precedence
// order of [internal.BuildContexts] (with all/all preferred first, matching
// [internal.CompareBuildContexts]).
func BreakablePackages(ctx context.Context, db *postgres.DB, modulePath, version string) (map[string]*Package, error) {
	pkgs := map[string]*Package{}
	err := db.Underlying().RunQuery(ctx, breakablePackagesQuery(), func(rows *sql.Rows) error {
		var (
			path   string
			source []byte
		)
		if err := rows.Scan(&path, &source); err != nil {
			return err
		}
		if !breakings.IsInternal(path) {
			pkgs[path] = newPackage(path, version, source)
		}
		return nil
	}, modulePath, version)
	if err != nil {
		return nil, err
	}
	return pkgs, nil
}

// breakablePackagesQuery returns the SQL query for BreakablePackages.
// It uses DISTINCT ON (p.path) ordered to match [internal.CompareBuildContexts]
// so Postgres returns a single deterministic documentation row per path.
func breakablePackagesQuery() string {
	var order strings.Builder
	order.WriteString("CASE\n")
	fmt.Fprintf(&order, "\t\t\t\tWHEN d.goos = '%s' AND d.goarch = '%s' THEN 0\n",
		internal.BuildContextAll.GOOS, internal.BuildContextAll.GOARCH)
	for i, bc := range internal.BuildContexts {
		fmt.Fprintf(&order, "\t\t\t\tWHEN d.goos = '%s' AND d.goarch = '%s' THEN %d\n",
			bc.GOOS, bc.GOARCH, i+1)
	}
	fmt.Fprintf(&order, "\t\t\t\tELSE %d\n\t\t\tEND", len(internal.BuildContexts)+1)
	return fmt.Sprintf(`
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
			%s,
			d.goos,
			d.goarch
	`, order.String())
}
