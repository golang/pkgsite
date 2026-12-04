// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// The dbdiffs command connects to a pkgsite database and prints the breaking
// changes between consecutive versions of a module.
//
// Only non-retracted release versions at v1 or higher are considered
// (excluding +incompatible versions once the module has adopted a go.mod file),
// and transitions across major versions (e.g. v1 -> v2+incompatible) are
// skipped. Only packages that other modules can import are checked: commands
// and internal packages are ignored.
//
// The database connection is configured with the GO_DISCOVERY_DATABASE_*
// environment variables; see doc/postgres.md.
package main

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"slices"

	_ "github.com/jackc/pgx/v5/stdlib" // for pgx driver
	"golang.org/x/pkgsite/internal/breakings"
	"golang.org/x/pkgsite/internal/breakings/cmd/internal/breakdb"
	"golang.org/x/pkgsite/internal/config/serverconfig"
	"golang.org/x/pkgsite/internal/database"
	"golang.org/x/pkgsite/internal/postgres"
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

func run(ctx context.Context, dbConnInfo, modulePath string) error {
	ddb, err := database.Open("pgx", dbConnInfo, "dbdiffs")
	if err != nil {
		return err
	}
	db := postgres.NewWithoutPoller(ddb)
	defer db.Close()

	nrel, versions, err := breakings.BreakableVersions(ctx, db, modulePath, modulePath)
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
	if !breakings.HasComparableVersions(versions) {
		fmt.Println("nothing to compare (no same-major pair)")
		return nil
	}

	return diffVersions(os.Stdout, versions, func(ver string) (map[string]*breakdb.Package, error) {
		return breakdb.BreakablePackages(ctx, db, modulePath, ver)
	})
}

// loadFunc loads the breakable packages of a module at the given version.
type loadFunc func(version string) (map[string]*breakdb.Package, error)

// diffVersions writes breaking changes between consecutive same-major versions
// in versions (which must be sorted in increasing semver order). Transitions
// across major versions (such as v1 -> v2+incompatible) are skipped, and
// versions with no same-major neighbor are not loaded.
func diffVersions(w io.Writer, versions []string, load loadFunc) error {
	var (
		prev    map[string]*breakdb.Package
		prevVer string
	)
	for i, ver := range versions {
		// Release the previous major version's packages before loading the next
		// major version so they can be garbage-collected during the load. This
		// also covers the case where ver has no same-major neighbor: prevVer, if
		// any, must then be from a different major version.
		if prev != nil && !breakings.SameMajor(prevVer, ver) {
			prev = nil
			prevVer = ""
		}
		if !breakings.HasSameMajorNeighbor(versions, i) {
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

// printChanges writes to w the breaking changes between the packages of two
// versions of a module. It writes nothing if there are none.
//
// Removing a package is a breaking change. For a package in both versions,
// the breaking changes are those between its two APIs.
func printChanges(w io.Writer, oldVersion, newVersion string, prev, curr map[string]*breakdb.Package) error {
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
