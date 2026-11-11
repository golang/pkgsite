// Copyright 2023 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package fakedatasource provides a fake implementation of the internal.DataSource interface.
package fakedatasource

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
	"golang.org/x/pkgsite/internal"
	"golang.org/x/pkgsite/internal/derrors"
	"golang.org/x/pkgsite/internal/licenses"
	"golang.org/x/pkgsite/internal/version"
)

var errNotImplemented = fmt.Errorf("not implemented: %w", derrors.Unsupported)

// FakeDataSource provides a fake implementation of the internal.DataSource interface.
type FakeDataSource struct {
	modules    map[module.Version]*internal.Module
	importedBy map[string][]string
	downloads  map[string]*internal.ModuleDownloads
}

// New returns an initialized FakeDataSource.
func New() *FakeDataSource {
	return &FakeDataSource{
		modules:    make(map[module.Version]*internal.Module),
		importedBy: make(map[string][]string),
		downloads:  make(map[string]*internal.ModuleDownloads),
	}
}

// InsertModule adds the module to the FakeDataSource.
func (ds *FakeDataSource) MustInsertModule(t *testing.T, m *internal.Module) {
	_, err := ds.InsertModule(t.Context(), m, nil)
	if err != nil {
		t.Fatalf("error returned by InsertModule: %v", err)
	}
}
func (ds *FakeDataSource) MustInsertModuleGoMod(_ context.Context, t *testing.T, m *internal.Module, _ string) {
	ds.MustInsertModule(t, m)
}

// compareLicenses reports whether i < j according to our license sorting
// semantics. This is what the postgres database uses to sort licenses.
func compareLicenses(i, j *licenses.Metadata) bool {
	if len(strings.Split(i.FilePath, "/")) > len(strings.Split(j.FilePath, "/")) {
		return true
	}
	return i.FilePath < j.FilePath
}

func sameLicense(a, b licenses.Metadata) bool {
	return a.FilePath == b.FilePath
}

func (ds *FakeDataSource) populateUnitSubdirectories(u *internal.Unit, m *internal.Module) {
	p := u.Path + "/"
	for _, u2 := range m.Units {
		if strings.HasPrefix(u2.Path, p) || u.Path == "std" {
			var syn string
			if len(u2.Documentation) > 0 {
				syn = u2.Documentation[0].Synopsis
			}
			u.Subdirectories = append(u.Subdirectories, &internal.PackageMeta{
				Path:              u2.Path,
				Name:              u2.Name,
				Synopsis:          syn,
				IsRedistributable: u2.IsRedistributable,
				Licenses:          u2.Licenses,
			})
		}
	}
}

// compareVersion returns -1 if a's version is less than b's, 0 if they're the same
// and 1 if a's version is greater than b's.
// It panics if they don't have the same module path with the major version
// suffix removed.
func compareVersion(a, b *internal.ModuleInfo) int {
	aprefix, asuffix, _ := module.SplitPathVersion(a.ModulePath)
	bprefix, bsuffix, _ := module.SplitPathVersion(b.ModulePath)
	if aprefix != bprefix {
		panic("compareVersion called for two modules with different paths")
	}

	if asuffix == bsuffix {
		return semver.Compare(a.Version, b.Version)
	}
	return semver.Compare(module.PathMajorPrefix(asuffix), module.PathMajorPrefix(bsuffix))
}

// GetNestedModules returns the latest major version of all nested modules
// given a modulePath path prefix.
func (ds *FakeDataSource) GetNestedModules(ctx context.Context, modulePath string) ([]*internal.ModuleInfo, error) {
	latest := map[string]*internal.ModuleInfo{}
	for _, mod := range ds.modules {
		if mod.ModulePath != modulePath && !strings.HasPrefix(mod.ModulePath, modulePath+"/") {
			continue
		}

		prefix, _, _ := module.SplitPathVersion(mod.ModulePath)
		curlatest, ok := latest[prefix]
		if !ok {
			latest[prefix] = &mod.ModuleInfo
			continue
		}
		if compareVersion(&mod.ModuleInfo, curlatest) > 0 {
			latest[prefix] = &mod.ModuleInfo
		}
	}
	var infos []*internal.ModuleInfo
	for _, info := range latest {
		infos = append(infos, info)
	}
	sort.Slice(infos, func(i, j int) bool {
		prefixi, _, _ := module.SplitPathVersion(infos[i].ModulePath)
		prefixj, _, _ := module.SplitPathVersion(infos[j].ModulePath)
		return prefixi < prefixj
	})
	return infos, nil
}

// GetUnit returns information about a directory, which may also be a
// module and/or package. The module and version must both be known.
// The BuildContext selects the documentation to read.
func (ds *FakeDataSource) GetUnit(ctx context.Context, um *internal.UnitMeta, fields internal.FieldSet, bc internal.BuildContext) (*internal.Unit, error) {
	m := ds.getModule(um.ModulePath, um.Version)
	if m == nil {
		return nil, derrors.NotFound
	}
	u := findUnit(m, um.Path)
	if u == nil {
		return nil, fmt.Errorf("import path %s not found in module %s: %w", um.Path, um.ModulePath, derrors.NotFound)
	}
	// Since we cache the module and its units, we have to copy this unit before we modify it.
	// It can be a shallow copy, since we're only modifying the Unit.Documentation field.
	u2 := *u
	// Return licenses only if requested.
	if fields&internal.WithLicenses == 0 {
		u2.Licenses = nil
		u2.LicenseContents = nil
	}
	// Return imports only if requested.
	if fields&internal.WithImports == 0 {
		u2.Imports = nil
	}
	// Return only the Documentation matching the given BuildContext, if any.
	// Like the postgres DataSource, include its Source only if WithDocsSource
	// is set, and return no Documentation at all unless WithMain or
	// WithDocsSource is set.
	d := internal.DocumentationForBuildContext(u.Documentation, bc)
	switch {
	case d == nil, fields&(internal.WithMain|internal.WithDocsSource) == 0:
		u2.Documentation = nil
	case fields&internal.WithDocsSource != 0:
		u2.Documentation = []*internal.Documentation{d}
	default:
		u2.Documentation = []*internal.Documentation{{GOOS: d.GOOS, GOARCH: d.GOARCH, Synopsis: d.Synopsis}}
	}
	return &u2, nil
}

// GetUnitMeta returns information about a path.
func (ds *FakeDataSource) GetUnitMeta(ctx context.Context, path, requestedModulePath, requestedVersion string) (_ *internal.UnitMeta, err error) {
	module := ds.findModule(path, requestedModulePath, requestedVersion)
	if module == nil {
		return nil, fmt.Errorf("could not find module for import path %s: %w", path, derrors.NotFound)
	}
	um := &internal.UnitMeta{
		Path:       path,
		ModuleInfo: module.ModuleInfo,
	}
	u := findUnit(module, path)
	if u == nil {
		return nil, derrors.NotFound
	}
	um.Name = u.Name
	return um, nil
}

// findModule finds the module with longest module path containing the given
// package path. It returns an error if no module is found.
func (ds *FakeDataSource) findModule(pkgPath, modulePath, version string) *internal.Module {
	if modulePath != internal.UnknownModulePath {
		return ds.getModule(modulePath, version)
	}
	pkgPath = strings.TrimLeft(pkgPath, "/")
	for _, modulePath := range internal.CandidateModulePaths(pkgPath) {
		if m := ds.getModule(modulePath, version); m != nil {
			return m
		}
	}
	return nil
}

func (ds *FakeDataSource) getModule(modulePath, vers string) *internal.Module {
	if vers == version.Latest {
		return ds.getLatestModule(modulePath)
	}
	return ds.modules[module.Version{Path: modulePath, Version: vers}]
}

func (ds *FakeDataSource) getLatestModule(modulePath string) *internal.Module {
	var latestVersion module.Version
	var latestModule *internal.Module
	for vers, mod := range ds.modules {
		if vers.Path == modulePath &&
			(latestVersion == (module.Version{}) ||
				version.Later(vers.Version, latestVersion.Version)) {
			latestVersion = vers
			latestModule = mod
			continue
		}
	}
	if latestModule == nil {
		return nil
	}
	return latestModule
}

// findUnit returns the unit with the given path in m, or nil if none.
func findUnit(m *internal.Module, path string) *internal.Unit {
	for _, u := range m.Units {
		if u.Path == path {
			return u
		}
	}
	return nil
}

// GetModuleReadme is not implemented.
func (ds *FakeDataSource) GetModuleReadme(ctx context.Context, modulePath, resolvedVersion string) (*internal.Readme, error) {
	m := ds.getModule(modulePath, resolvedVersion)
	if m == nil {
		return nil, derrors.NotFound
	}
	u := findUnit(m, modulePath)
	if u == nil {
		return nil, nil
	}
	return u.Readme, nil
}

// GetLatestInfo gets information about the latest versions of a unit and module.
// See LatestInfo for documentation.
func (ds *FakeDataSource) GetLatestInfo(ctx context.Context, unitPath, modulePath string, latestUnitMeta *internal.UnitMeta) (latest internal.LatestInfo, err error) {
	latestModule := ds.getLatestModule(modulePath)
	if latestModule == nil {
		return internal.LatestInfo{}, fmt.Errorf("could not find module %s: %w", modulePath, derrors.NotFound)
	}
	var unitFound bool
	for _, unit := range latestModule.Units {
		if unit.Path == unitPath {
			unitFound = true
		}
	}

	// Determine MajorModulePath and MajorUnitPath
	if !strings.HasPrefix(unitPath, modulePath) {
		panic(fmt.Errorf("module path %q is not a prefix of unit path %q", modulePath, unitPath))
	}
	rel := strings.TrimPrefix(unitPath, modulePath)
	prefix, _, _ := module.SplitPathVersion(modulePath)
	var latestMajorModule *internal.Module
	for _, m := range ds.modules {
		curPrefix, _, _ := module.SplitPathVersion(m.ModulePath)
		if curPrefix != prefix {
			continue
		}
		if latestMajorModule == nil || compareVersion(&m.ModuleInfo, &latestMajorModule.ModuleInfo) > 0 {
			latestMajorModule = m
		}
	}
	if latestMajorModule == nil {
		panic(fmt.Errorf("a module exists with the module path %q at the same major version,"+
			"but we couldn't find the latest version of the module", modulePath))
	}
	majorModulePath := latestMajorModule.ModulePath
	majorUnitPath := majorModulePath // We don't set it to the unit path unless one is found
	expectedMajorUnitPath := majorModulePath + rel
	for _, unit := range latestMajorModule.Units {
		if unit.Path == expectedMajorUnitPath {
			majorUnitPath = unit.Path
		}
	}

	return internal.LatestInfo{
		MinorVersion:      latestModule.Version,
		MinorModulePath:   latestModule.ModulePath,
		UnitExistsAtMinor: unitFound,
		MajorModulePath:   majorModulePath,
		MajorUnitPath:     majorUnitPath,
	}, nil
}

// GetModulePackages returns a list of packages in the given module version.
func (ds *FakeDataSource) GetModulePackages(ctx context.Context, modulePath, version string) ([]*internal.PackageMeta, error) {
	m := ds.getModule(modulePath, version)
	if m == nil {
		return nil, derrors.NotFound
	}
	var pkgs []*internal.PackageMeta
	for _, u := range m.Units {
		if u.IsPackage() {
			var syn string
			if len(u.Documentation) > 0 {
				syn = u.Documentation[0].Synopsis
			}
			pkgs = append(pkgs, &internal.PackageMeta{
				Path:              u.Path,
				Name:              u.Name,
				Synopsis:          syn,
				IsRedistributable: u.IsRedistributable,
				Licenses:          u.Licenses,
			})
		}
	}
	sort.Slice(pkgs, func(i, j int) bool {
		return pkgs[i].Path < pkgs[j].Path
	})
	return pkgs, nil
}

// GetSymbols returns symbols for the given unit and build context.
func (ds *FakeDataSource) GetSymbols(ctx context.Context, pkgPath, modulePath, version string, bc internal.BuildContext) ([]*internal.Symbol, error) {
	m := ds.getModule(modulePath, version)
	if m == nil {
		return nil, derrors.NotFound
	}
	u := findUnit(m, pkgPath)
	if u == nil {
		return nil, derrors.NotFound
	}

	doc := internal.DocumentationForBuildContext(u.Documentation, bc)
	if doc == nil {
		return nil, fmt.Errorf("no doc matching %s: %w", bc, derrors.NotFound)
	}
	return doc.API, nil
}

// SearchSupport reports the search types supported by this datasource.
func (ds *FakeDataSource) SearchSupport() internal.SearchSupport {
	// internal/frontend.TestDetermineSearchAction depends on us returning FullSearch
	// even though it doesn't depend on the search results.
	return internal.FullSearch
}

// Search searches for packages matching the given query.
// It's a basic search of documentation synopses only enough to satisfy unit tests.
func (ds *FakeDataSource) Search(ctx context.Context, q string, opts internal.SearchOptions) (results []*internal.SearchResult, err error) {
	terms := strings.Fields(q)

	for _, m := range ds.modules {
		for _, u := range m.Units {
			var containsAllTerms bool
			if len(terms) > 0 {
				containsAllTerms = true
			}
			var synopsis strings.Builder
			for _, d := range u.Documentation {
				synopsis.WriteString(d.Synopsis)
			}
			for _, term := range terms {
				containsAllTerms = containsAllTerms && strings.Contains(synopsis.String(), term)
			}
			if containsAllTerms {
				counts, err := ds.GetImportedByCounts(ctx, u.Path, m.ModulePath)
				if err != nil {
					return nil, err
				}
				result := &internal.SearchResult{
					Name:             u.Name,
					PackagePath:      u.Path,
					ModulePath:       m.ModulePath,
					Version:          m.Version,
					Synopsis:         synopsis.String(),
					CommitTime:       m.CommitTime,
					ImportedByCounts: counts,
				}
				for _, licence := range u.Licenses {
					result.Licenses = append(result.Licenses, licence.Types...)
				}
				results = append(results, result)
			}

		}
	}
	total := len(results)
	if opts.MaxResultCount > 0 && total > opts.MaxResultCount {
		total = opts.MaxResultCount
	}
	for _, r := range results {
		r.NumResults = uint64(total)
	}
	return results, nil
}

func (ds *FakeDataSource) IsExcluded(ctx context.Context, path, version string) bool {
	return false
}

// GetImportedBy returns the paths of packages that import the given package.
func (ds *FakeDataSource) GetImportedBy(ctx context.Context, pkgPath, modulePath string, start string, limit int) ([]string, error) {
	paths := ds.importedBy[pkgPath]
	// Copy to avoid mutating the underlying slice in the fake DB
	sorted := make([]string, len(paths))
	copy(sorted, paths)
	sort.Strings(sorted)

	var filtered []string
	for _, p := range sorted {
		if p >= start {
			// Deduplicate to match DB's DISTINCT behavior
			if len(filtered) == 0 || filtered[len(filtered)-1] != p {
				filtered = append(filtered, p)
				if len(filtered) == limit {
					break
				}
			}
		}
	}
	return filtered, nil
}

// GetImportedByCounts returns the counts of packages and modules that import the given package.
func (ds *FakeDataSource) GetImportedByCounts(ctx context.Context, pkgPath, modulePath string) (internal.ImportedByCounts, error) {
	pkgs := make(map[string]bool)
	mods := make(map[string]bool)
	for _, m := range ds.modules {
		if ds.getLatestModule(m.ModulePath) != m {
			continue
		}
		for _, u := range m.Units {
			if slices.Contains(u.Imports, pkgPath) {
				if m.ModulePath != modulePath {
					pkgs[u.Path] = true
				}
				mods[m.ModulePath] = true
			}
		}
	}
	now := time.Now()
	return internal.ImportedByCounts{
		Packages:          len(pkgs),
		PackagesUpdatedAt: now,
		Modules:           len(mods),
		ModulesUpdatedAt:  now,
	}, nil
}

// GetImporterRank returns the 1-based rank of pkgPath among all packages
// ordered by imported-by module count descending, or 0 if the count is unknown.
func (ds *FakeDataSource) GetImporterRank(ctx context.Context, pkgPath string) (int, error) {
	var targetUnit *internal.Unit
	var targetMod *internal.Module
	for _, m := range ds.modules {
		if ds.getLatestModule(m.ModulePath) != m {
			continue
		}
		for _, u := range m.Units {
			if u.Path == pkgPath {
				targetUnit = u
				targetMod = m
				break
			}
		}
		if targetUnit != nil {
			break
		}
	}
	if targetUnit == nil || !targetUnit.IsPackage() || targetUnit.NumImportedByModules < 0 {
		return 0, nil
	}

	targetCounts, err := ds.GetImportedByCounts(ctx, pkgPath, targetMod.ModulePath)
	if err != nil {
		return 0, err
	}

	higher := 0
	for _, m := range ds.modules {
		if ds.getLatestModule(m.ModulePath) != m {
			continue
		}
		for _, u := range m.Units {
			if !u.IsPackage() || u.NumImportedByModules < 0 {
				continue
			}
			counts, err := ds.GetImportedByCounts(ctx, u.Path, m.ModulePath)
			if err != nil {
				return 0, err
			}
			if counts.Modules > targetCounts.Modules {
				higher++
			}
		}
	}
	return higher + 1, nil
}

func (ds *FakeDataSource) GetLatestMajorPathForV1Path(ctx context.Context, v1path string) (string, int, error) {
	return "", 0, errNotImplemented
}

func (ds *FakeDataSource) GetStdlibPathsWithSuffix(ctx context.Context, suffix string) ([]string, error) {
	return nil, errNotImplemented
}

func (ds *FakeDataSource) GetSymbolHistory(ctx context.Context, packagePath, modulePath string) (*internal.SymbolHistory, error) {
	return &internal.SymbolHistory{}, nil
}

func (ds *FakeDataSource) GetVersionMap(ctx context.Context, modulePath, requestedVersion string) (*internal.VersionMap, error) {
	return nil, errNotImplemented
}

func (ds *FakeDataSource) GetVersionMaps(ctx context.Context, paths []string, requestedVersion string) ([]*internal.VersionMap, error) {
	return nil, errNotImplemented
}

// GetPathVersions returns a list of versions for the given path.
func (ds *FakeDataSource) GetPathVersions(ctx context.Context, path, start string, limit int, versionTypes ...version.Type) (_ []*internal.ModuleInfo, next string, err error) {

	// Find the v1 path for the argument path.
	// For example, if path is example.com/foo/v2, then the
	// v1 path is example.com/foo.
	// If path is a package, the v1 path is the v1 path of the module
	// followed by the relative package path.
	// For example: example.com/foo/v2/pkg -> example.com/foo/pkg.
	var targetV1Path string
	for _, m := range ds.modules {
		if findUnit(m, path) != nil {
			targetV1Path = internal.V1Path(path, m.ModulePath)
			break
		}
	}
	if targetV1Path == "" {
		return nil, "", nil
	}

	// Find all modules with a package whose v1 path matches
	// the target v1 path.
	var infos []*internal.ModuleInfo
	for _, m := range ds.modules {
		for _, u := range m.Units {
			if internal.V1Path(u.Path, m.ModulePath) == targetV1Path {
				infos = append(infos, &m.ModuleInfo)
				break
			}
		}
	}

	// Keep only those modules whose version type is one of the
	// requested ones.
	var filtered []*internal.ModuleInfo
	for _, mi := range infos {
		t, err := version.ParseType(mi.Version)
		if err != nil {
			return nil, "", err
		}
		if slices.Contains(versionTypes, t) {
			filtered = append(filtered, mi)
		}
	}

	if len(filtered) == 0 {
		return nil, "", nil
	}

	sort.Slice(filtered, func(i, j int) bool {
		return semver.Compare(filtered[i].Version, filtered[j].Version) > 0
	})

	// Apply start and limit to the list.
	if start != "" {
		startIndex := slices.IndexFunc(filtered, func(mi *internal.ModuleInfo) bool {
			return semver.Compare(mi.Version, start) <= 0
		})
		fmt.Println("sx", startIndex)
		if startIndex == -1 {
			return nil, "", nil
		}
		filtered = filtered[startIndex:]
	}

	if limit > 0 && len(filtered) > limit {
		filtered = filtered[:limit]
	}

	if len(filtered) == 0 {
		return nil, "", nil
	}

	return filtered, filtered[len(filtered)-1].Version, nil
}

// GetVersionsForPath returns a list of tagged versions sorted in
// descending semver order if any exist. If none, it returns the 10 most
// recent from a list of pseudo-versions sorted in descending semver order.
func (ds *FakeDataSource) GetVersionsForPath(ctx context.Context, path string) ([]*internal.ModuleInfo, error) {
	versions, _, err := ds.GetPathVersions(ctx, path, "", 800, version.TypeRelease, version.TypePrerelease)
	if err != nil {
		return nil, err
	}
	if len(versions) != 0 {
		return versions, nil
	}
	versions, _, err = ds.GetPathVersions(ctx, path, "", 10, version.TypePseudo)
	if err != nil {
		return nil, err
	}
	return versions, nil
}

// InsertModule inserts m into the FakeDataSource. It is only implemented for
// lmv == nil.
func (ds *FakeDataSource) InsertModule(ctx context.Context, m *internal.Module, lmv *internal.LatestModuleVersions) (isLatest bool, err error) {
	if lmv != nil {
		return false, errNotImplemented
	}

	if m != nil {
		for _, u := range m.Units {
			ds.populateUnitSubdirectories(u, m)

			// Make license info consistent.
			if u.Licenses != nil {
				// Sort licenses as postgres database does.
				sort.Slice(u.Licenses, func(i, j int) bool {
					return compareLicenses(u.Licenses[i], u.Licenses[j])
				})
				// Make sure LicenseContents match up with Licenses
				u.LicenseContents = nil
				for _, ul := range u.Licenses {
					for _, ml := range m.Licenses {
						if sameLicense(*ul, *ml.Metadata) {
							u.LicenseContents = append(u.LicenseContents, ml)
						}
					}
				}
			}

			for _, pkg := range u.Imports {
				ds.importedBy[pkg] = append(ds.importedBy[pkg], u.Path)
			}
		}
	}

	ds.modules[module.Version{Path: m.ModulePath, Version: m.Version}] = m
	latest := ds.getLatestModule(m.ModulePath)
	if latest == nil {
		panic(fmt.Errorf("getLatestModule returned no modules for %v, even though we just inserted a module with that path", m.ModulePath))
	}
	return m == latest, nil
}

func (ds *FakeDataSource) UpsertVersionMap(ctx context.Context, vm *internal.VersionMap) error {
	return errNotImplemented
}

// SetModuleDownloads sets download statistics for a module in the FakeDataSource.
func (ds *FakeDataSource) SetModuleDownloads(modulePath string, md *internal.ModuleDownloads) {
	ds.downloads[modulePath] = md
}

// GetModuleDownloads returns download statistics for the given module.
func (ds *FakeDataSource) GetModuleDownloads(ctx context.Context, modulePath string) (*internal.ModuleDownloads, error) {
	if modulePath == "" {
		return nil, fmt.Errorf("modulePath cannot be empty: %w", derrors.InvalidArgument)
	}
	if md := ds.downloads[modulePath]; md != nil {
		cp := *md
		cp.Weekly = slices.Clone(md.Weekly)
		return &cp, nil
	}
	return nil, derrors.NotFound
}
