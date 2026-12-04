// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package breakings

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"golang.org/x/mod/semver"
	"golang.org/x/pkgsite/internal"
	"golang.org/x/pkgsite/internal/version"
)

// BreakableVersions queries ds for the release versions of path in modulePath
// and returns the total number of release versions found (including v0,
// retracted, and superseded +incompatible versions) along with the breakable
// versions sorted in increasing semver order and deduplicated.
//
// Breakable versions are the non-retracted release versions at v1 or higher,
// excluding +incompatible versions if the latest non-retracted compatible
// release (including v0) has a go.mod file, matching the go command's rules
// (see [version.LatestVersion]).
func BreakableVersions(ctx context.Context, ds internal.DataSource, path, modulePath string) (numRelease int, breakable []string, err error) {
	infos, _, err := ds.GetPathVersions(ctx, path, "", 0, version.TypeRelease)
	if err != nil {
		return 0, nil, err
	}
	numRelease, breakable = filterBreakableVersions(infos, modulePath)
	return numRelease, breakable, nil
}

// filterBreakableVersions counts the release versions in infos belonging to
// modulePath and returns the breakable ones, sorted in increasing semver
// order and deduplicated.
func filterBreakableVersions(infos []*internal.ModuleInfo, modulePath string) (numRelease int, breakable []string) {
	var (
		versions     []string
		latestCompat *internal.ModuleInfo // latest non-retracted compatible release
	)
	for _, mi := range infos {
		// Keep only release versions from the same module path. Different
		// major-version modules (e.g. /v2) are allowed to break compatibility.
		if mi.ModulePath != modulePath {
			continue
		}
		// Skip invalid and prerelease versions.
		m := semver.Major(mi.Version)
		if m == "" || semver.Prerelease(mi.Version) != "" {
			continue
		}
		numRelease++
		if mi.Retracted {
			continue
		}
		if !version.IsIncompatible(mi.Version) && (latestCompat == nil || version.Later(mi.Version, latestCompat.Version)) {
			latestCompat = mi
		}
		// Skip v0 versions, which carry no compatibility guarantee.
		if m != "v0" {
			versions = append(versions, mi.Version)
		}
	}
	// Like the go command (see version.LatestVersion), ignore +incompatible
	// versions if the latest compatible version has a go.mod file: the module
	// has adopted proper versioning, and the +incompatible versions are
	// superseded pre-module tags.
	if latestCompat != nil && latestCompat.HasGoMod {
		versions = slices.DeleteFunc(versions, version.IsIncompatible)
	}
	if len(versions) == 0 {
		return numRelease, nil
	}
	slices.SortFunc(versions, func(a, b string) int {
		// semver.Compare ignores build metadata (such as "+incompatible"),
		// so fall back to cmp.Compare for a deterministic order.
		return cmp.Or(semver.Compare(a, b), cmp.Compare(a, b))
	})
	return numRelease, slices.Compact(versions)
}

// SameMajor reports whether a and b are valid semantic versions with the same
// major version.
func SameMajor(a, b string) bool {
	m := semver.Major(a)
	return m != "" && m == semver.Major(b)
}

// HasSameMajorNeighbor reports whether versions[i] has an adjacent version with
// the same major version. versions must be sorted in increasing semver order.
func HasSameMajorNeighbor(versions []string, i int) bool {
	return (i > 0 && SameMajor(versions[i-1], versions[i])) ||
		(i+1 < len(versions) && SameMajor(versions[i], versions[i+1]))
}

// HasComparableVersions reports whether versions, which must be sorted in
// increasing semver order, contains at least one pair of consecutive versions
// with the same major version.
func HasComparableVersions(versions []string) bool {
	if len(versions) < 2 {
		return false
	}
	for i := range len(versions) - 1 {
		if SameMajor(versions[i], versions[i+1]) {
			return true
		}
	}
	return false
}

// IsInternal reports whether path is the import path of an internal package.
func IsInternal(path string) bool {
	return strings.Contains("/"+path+"/", "/internal/")
}
