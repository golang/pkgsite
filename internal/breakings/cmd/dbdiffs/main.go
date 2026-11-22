// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// The dbdiffs command connects to a pkgsite database and prints the breaking
// changes between consecutive versions of a module.
//
// Only non-retracted release versions at v1 or higher are considered, and
// transitions across major versions (e.g. v1 -> v2+incompatible) are skipped.
// Only packages that other modules can import are checked: commands and
// internal packages are ignored.
//
// The database connection is configured with the GO_DISCOVERY_DATABASE_*
// environment variables; see doc/postgres.md.
package main

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"slices"
	"strings"

	_ "github.com/jackc/pgx/v5/stdlib" // for pgx driver
	"golang.org/x/mod/semver"
	"golang.org/x/pkgsite/internal"
	"golang.org/x/pkgsite/internal/breakings"
	"golang.org/x/pkgsite/internal/config/serverconfig"
	"golang.org/x/pkgsite/internal/database"
	"golang.org/x/pkgsite/internal/godoc"
)

func main() {
	log.SetFlags(0)
	log.SetPrefix("dbdiffs: ")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "usage: %s MODULE_PATH\n", os.Args[0])
		fmt.Fprintf(flag.CommandLine.Output(), "The database is configured with the GO_DISCOVERY_DATABASE_* environment variables. ")
		fmt.Fprintf(flag.CommandLine.Output(), "See doc/postgres.md for details.\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	ctx := context.Background()
	cfg, err := serverconfig.Init(ctx)
	if err != nil {
		log.Fatal(err)
	}
	if err := run(ctx, cfg.DBConnInfo(), flag.Arg(0)); err != nil {
		log.Fatal(err)
	}
}

// A pkg is a package at a particular module version.
type pkg struct {
	path    string
	version string
	source  []byte         // encoded godoc.Package; nil once api is set
	api     *breakings.API // constructed on demand
}

// API returns the API of the package, constructing it on the first call.
func (p *pkg) API() (*breakings.API, error) {
	if p.api != nil {
		return p.api, nil
	}
	gpkg, err := godoc.DecodePackage(p.source)
	if err != nil {
		return nil, fmt.Errorf("%s@%s: decoding package: %w", p.path, p.version, err)
	}
	api, err := breakings.NewAPIFromPackage(p.path, p.version, gpkg)
	if err != nil {
		return nil, fmt.Errorf("%s@%s: constructing API: %w", p.path, p.version, err)
	}
	p.api = api
	p.source = nil
	return api, nil
}

func run(ctx context.Context, dbConnInfo, modulePath string) error {
	db, err := database.Open("pgx", dbConnInfo, "dbdiffs")
	if err != nil {
		return err
	}
	defer db.Close()

	nrel, versions, err := breakableVersions(ctx, db, modulePath)
	if err != nil {
		return err
	}
	if nrel == 0 {
		fmt.Printf("no release versions or nonexistent module\n")
		return nil
	}
	fmt.Printf("%d breakable versions\n", len(versions))
	if len(versions) < 2 {
		fmt.Println("nothing to compare")
		return nil
	}
	if !hasComparableVersions(versions) {
		fmt.Println("nothing to compare (no same-major pair)")
		return nil
	}

	return diffVersions(os.Stdout, versions, func(ver string) (map[string]*pkg, error) {
		return breakablePackages(ctx, db, modulePath, ver)
	})
}

// sameMajor reports whether a and b are valid semantic versions with the same
// major version.
func sameMajor(a, b string) bool {
	m := semver.Major(a)
	return m != "" && m == semver.Major(b)
}

// hasSameMajorNeighbor reports whether versions[i] has an adjacent version with
// the same major version. versions must be sorted in increasing semver order.
func hasSameMajorNeighbor(versions []string, i int) bool {
	return (i > 0 && sameMajor(versions[i-1], versions[i])) ||
		(i+1 < len(versions) && sameMajor(versions[i], versions[i+1]))
}

// hasComparableVersions reports whether versions, which must be sorted in
// increasing semver order, contains at least one pair of consecutive versions
// with the same major version.
func hasComparableVersions(versions []string) bool {
	if len(versions) < 2 {
		return false
	}
	for i := range len(versions) - 1 {
		if sameMajor(versions[i], versions[i+1]) {
			return true
		}
	}
	return false
}

// loadFunc loads the breakable packages of a module at the given version.
type loadFunc func(version string) (map[string]*pkg, error)

// diffVersions writes breaking changes between consecutive same-major versions
// in versions (which must be sorted in increasing semver order). Transitions
// across major versions (such as v1 -> v2+incompatible) are skipped, and
// versions with no same-major neighbor are not loaded.
func diffVersions(w io.Writer, versions []string, load loadFunc) error {
	var (
		prev    map[string]*pkg
		prevVer string
	)
	for i, ver := range versions {
		// Release the previous major version's packages before loading the next
		// major version so they can be garbage-collected during the load. This
		// also covers the case where ver has no same-major neighbor: prevVer, if
		// any, must then be from a different major version.
		if prev != nil && !sameMajor(prevVer, ver) {
			prev = nil
			prevVer = ""
		}
		if !hasSameMajorNeighbor(versions, i) {
			continue
		}
		curr, err := load(ver)
		if err != nil {
			return err
		}
		if prev != nil {
			if err := printChanges(w, prevVer, ver, prev, curr); err != nil {
				return err
			}
		}
		prev = curr
		prevVer = ver
	}
	return nil
}

// latestModuleVersions returns the latest_module_versions entry for modulePath,
// used to identify retracted versions. If no row exists or status is not 200,
// there is no retraction information; it logs that and returns nil, nil, and
// the caller proceeds without filtering retracted versions.
//
// This mirrors getLatestModuleVersions in internal/postgres/version.go; the
// query is run directly against *database.DB to avoid instantiating
// postgres.New, which spawns a background poller.
func latestModuleVersions(ctx context.Context, db *database.DB, modulePath string) (*internal.LatestModuleVersions, error) {
	var (
		raw, cooked, good string
		goModBytes        []byte
		status            int
	)
	err := db.QueryRow(ctx, `
		SELECT r.raw_version, r.cooked_version, r.good_version, r.raw_go_mod_bytes, r.status
		FROM latest_module_versions r
		INNER JOIN paths p ON p.id = r.module_path_id
		WHERE p.path = $1
	`, modulePath).Scan(&raw, &cooked, &good, &goModBytes, &status)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			log.Printf("%s: no latest-version info; not filtering retracted versions", modulePath)
			return nil, nil
		}
		return nil, fmt.Errorf("latestModuleVersions(%q): %w", modulePath, err)
	}
	if status != 200 {
		log.Printf("%s: latest-version info has status %d; not filtering retracted versions", modulePath, status)
		return nil, nil
	}
	lmv, err := internal.NewLatestModuleVersions(modulePath, raw, cooked, good, goModBytes)
	if err != nil {
		return nil, fmt.Errorf("latestModuleVersions(%q): %w", modulePath, err)
	}
	return lmv, nil
}

// breakableVersions returns the versions of modulePath for which a breaking
// change matters, in increasing order. Those are the non-retracted release
// versions other than v0. It also returns the number of release versions in
// total (including v0 and retracted versions).
//
// NOTE: This includes v2+incompatible versions so changes within the same major
// version (e.g. v2.0.0+incompatible -> v2.1.0+incompatible) are still checked;
// transitions across major versions are skipped when diffing.
func breakableVersions(ctx context.Context, db *database.DB, modulePath string) (int, []string, error) {
	lmv, err := latestModuleVersions(ctx, db, modulePath)
	if err != nil {
		return 0, nil, err
	}
	const query = `
		SELECT version
		FROM modules
		WHERE module_path = $1
		  AND version_type = 'release'
	`
	var raw []string
	err = db.RunQuery(ctx, query, func(rows *sql.Rows) error {
		var v string
		if err := rows.Scan(&v); err != nil {
			return err
		}
		raw = append(raw, v)
		return nil
	}, modulePath)
	if err != nil {
		return 0, nil, err
	}
	return len(raw), filterBreakableVersions(raw, lmv), nil
}

// filterBreakableVersions returns the non-retracted release versions at v1 or
// higher from raw, sorted in increasing semver order and deduplicated.
// Prerelease versions are dropped even though the caller's query should not
// return them; +incompatible versions are not prereleases and are kept.
func filterBreakableVersions(raw []string, lmv *internal.LatestModuleVersions) []string {
	var versions []string
	for _, v := range raw {
		// Skip invalid versions, and v0 and prerelease versions, which do not
		// need to be compatible.
		m := semver.Major(v)
		if m == "" || m == "v0" || semver.Prerelease(v) != "" {
			continue
		}
		// IsRetracted compares with semver.Compare, which ignores build metadata,
		// so a retract range like [v2.0.0, v2.9.9] also retracts v2.5.0+incompatible.
		// That matches the go command's behavior.
		if lmv != nil && lmv.IsRetracted(v) {
			continue
		}
		versions = append(versions, v)
	}
	slices.SortFunc(versions, func(a, b string) int {
		// semver.Compare ignores build metadata (such as "+incompatible"),
		// so fall back to cmp.Compare for a deterministic order.
		return cmp.Or(semver.Compare(a, b), cmp.Compare(a, b))
	})
	// (module_path, version) is the primary key of the modules table, so there
	// should be no duplicates; this is purely defensive.
	return slices.Compact(versions)
}

// breakablePackages returns the packages of modulePath at version for which
// a breaking change matters, keyed by package path. Those are the packages
// that other modules can import: all but commands and internal packages.
//
// Each path maps to a single documentation source, chosen in the precedence
// order of [internal.BuildContexts] (with all/all preferred first, matching
// [internal.CompareBuildContexts]).
func breakablePackages(ctx context.Context, db *database.DB, modulePath, version string) (map[string]*pkg, error) {
	pkgs := map[string]*pkg{}
	err := db.RunQuery(ctx, breakablePackagesQuery(), func(rows *sql.Rows) error {
		var (
			path   string
			source []byte
		)
		if err := rows.Scan(&path, &source); err != nil {
			return err
		}
		if !isInternal(path) {
			pkgs[path] = &pkg{path: path, version: version, source: source}
		}
		return nil
	}, modulePath, version)
	if err != nil {
		return nil, err
	}
	return pkgs, nil
}

// breakablePackagesQuery returns the SQL query for breakablePackages.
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

// isInternal reports whether path is the import path of an internal package.
func isInternal(path string) bool {
	return slices.Contains(strings.Split(path, "/"), "internal")
}

// printChanges writes to w the breaking changes between the packages of two
// versions of a module. It writes nothing if there are none.
//
// Removing a package is a breaking change. For a package in both versions,
// the breaking changes are those between its two APIs.
func printChanges(w io.Writer, oldVersion, newVersion string, prev, curr map[string]*pkg) error {
	wroteHeader := false
	printf := func(format string, args ...any) {
		if !wroteHeader {
			fmt.Fprintf(w, "%s -> %s:\n", oldVersion, newVersion)
			wroteHeader = true
		}
		fmt.Fprintf(w, format, args...)
	}

	for _, path := range slices.Sorted(maps.Keys(prev)) {
		currPkg, ok := curr[path]
		if !ok {
			printf("  %s: package removed\n", path)
			continue
		}
		oldAPI, err := prev[path].API()
		if err != nil {
			return err
		}
		newAPI, err := currPkg.API()
		if err != nil {
			return err
		}
		lines := changes(oldAPI, newAPI)
		if len(lines) == 0 {
			continue
		}
		printf("  %s:\n", path)
		for _, line := range lines {
			printf("%s\n", line)
		}
	}
	return nil
}

// changes returns a list of formatted entries describing the changes between
// two versions of a package's API, sorted by symbol name. It returns nil unless
// at least one change is breaking.
// It does not consider call-compatible changes as breaking.
func changes(oldAPI, newAPI *breakings.API) []string {
	type change struct {
		sym  string
		kind breakings.ChangeKind
	}
	var cs []change
	hasBreaking := false
	for sym, kind := range oldAPI.Changes(newAPI) {
		if kind == breakings.ChangeBreaking {
			hasBreaking = true
		}
		cs = append(cs, change{sym, kind})
	}
	if !hasBreaking {
		return nil
	}
	slices.SortFunc(cs, func(a, b change) int {
		return cmp.Or(cmp.Compare(a.sym, b.sym), cmp.Compare(a.kind, b.kind))
	})
	var lines []string
	for _, c := range cs {
		if c.kind == breakings.ChangeBreaking {
			oldDef := cmp.Or(oldAPI.Definition(c.sym), "(none)")
			newDef := cmp.Or(newAPI.Definition(c.sym), "(none)")
			lines = append(lines, fmt.Sprintf("    %s: %v\n      old: %s\n      new: %s", c.sym, c.kind, oldDef, newDef))
		} else {
			lines = append(lines, fmt.Sprintf("    %s: %v", c.sym, c.kind))
		}
	}
	return lines
}
