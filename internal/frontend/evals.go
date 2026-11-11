// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// The evaluations page, which displays signals for
// package and module quality.

package frontend

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/printer"
	"go/token"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/safehtml"
	"github.com/google/safehtml/uncheckedconversions"
	"golang.org/x/mod/semver"
	"golang.org/x/pkgsite/internal"
	"golang.org/x/pkgsite/internal/breakings"
	"golang.org/x/pkgsite/internal/derrors"
	"golang.org/x/pkgsite/internal/fetchdatasource"
	"golang.org/x/pkgsite/internal/frontend/serrors"
	"golang.org/x/pkgsite/internal/godoc"
	"golang.org/x/pkgsite/internal/godoc/dochtml"
	"golang.org/x/pkgsite/internal/log"
	"golang.org/x/pkgsite/internal/stdlib"
	"golang.org/x/pkgsite/internal/version"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

type evalType struct {
	Label       string // displayed on the page
	Description string // displayed from "?" icon
	MaxScore    int    // number of bars
}

var (
	licenseEval = &evalType{
		Label: "License for this package or module",
		Description: `The module license.
0: no license
1: non-redistributable license
2: redistributable license`,
		MaxScore: 2,
	}

	moduleVersionEval = &evalType{
		Label: "Module version",
		Description: `Version of this module.
0: untagged
1: tagged, unstable (v0)
2: tagged, stable (v1 or higher)`,
		MaxScore: 2,
	}

	docCoverageEval = &evalType{
		Label: "Documentation coverage",
		Description: `Score for documentation on package and exported symbols.
The score is 10% whether the package has a comment, 90% the fraction of exported
symbols that are commented. The format of the comments doesn't matter.
0: no comments
1: 1% - 20%
2: 21% - 40%
3: 41% - 60%
4: 61% - 80%
5: 81% - 100%`,
		MaxScore: 5,
	}

	importerRankEval = &evalType{
		Label: "Importer rank",
		Description: `Rank of this package by number of importing modules.
0: no importing modules, or unknown imported-by module count
1: rank > 100,000
2: top 100,000
3: top 10,000
4: top 1,000
5: top 100`,
		MaxScore: 5,
	}

	breakingReleasesEval = &evalType{
		Label: "Breaking releases",
		Description: `The fraction of the most recent releases of this package with at least one breaking change.
Considers up to the most recent 11 non-retracted stable releases (v1+) of the module, regardless of the version shown, so at most 10 releases are compared with their predecessor.
Ignores call-compatible changes, documented exemptions, major-version jumps (e.g. +incompatible), and versions without documentation.
0: too few versions, exempt, not applicable, or unavailable
1: every release breaks
2: more than half of the releases break
3: more than a quarter, up to half
4: up to a quarter
5: no release breaks`,
		MaxScore: 5,
	}

	downloadRankEval = &evalType{
		Label: "Download rank",
		Description: `Rank of this module by downloads in the last 30 days.
0: unknown download rank, or standard library
1: rank > 100,000
2: top 100,000
3: top 10,000
4: top 1,000
5: top 100`,
		MaxScore: 5,
	}
)

type eval struct {
	Type  *evalType
	Value string // displayed on the page
	Score int    // number of colored bars
}

type evalsDetails struct {
	Evals           []eval
	Downloads30d    int64
	WeeklyDownloads []internal.WeeklyDownloads
	DownloadsChart  *downloadsChart
}

// downloadsChart holds the rendered SVG sparkline and sparse axis labels
// for the weekly downloads chart.
type downloadsChart struct {
	SVG       safehtml.HTML
	AriaLabel string
	MaxLabel  string
	StartDate string
	EndDate   string
}

func fetchEvalsDetails(ctx context.Context, ds internal.DataSource, um *internal.UnitMeta) (*evalsDetails, error) {
	if _, ok := ds.(*fetchdatasource.FetchDataSource); ok {
		// FetchDataSource does not support the evals page.
		return nil, serrors.DatasourceNotSupportedError()
	}
	u, err := ds.GetUnit(ctx, um, internal.WithLicenses|internal.WithDocsSource, internal.BuildContext{})
	if err != nil {
		return nil, err
	}

	licEval := eval{Type: licenseEval}
	switch {
	case len(u.LicenseContents) == 0:
		licEval.Score = 0
		licEval.Value = "no license"
	case !u.IsRedistributable:
		licEval.Score = 1
		licEval.Value = "non-redistributable license"
	default:
		licEval.Score = 2
		licEval.Value = "redistributable license"
	}

	modEval := eval{Type: moduleVersionEval}
	versionType, err := version.ParseType(um.Version)
	if err != nil {
		return nil, err
	}
	switch {
	case version.IsPseudo(um.Version) || !semver.IsValid(um.Version):
		modEval.Score = 0
		modEval.Value = "untagged"
	case semver.Major(um.Version) == "v0" || versionType == version.TypePrerelease:
		modEval.Score = 1
		modEval.Value = "tagged, unstable"
	default:
		modEval.Score = 2
		modEval.Value = "tagged, stable"
	}

	var docPkg *godoc.Package
	if len(u.Documentation) > 0 && len(u.Documentation[0].Source) > 0 {
		var err error
		docPkg, err = godoc.DecodePackage(u.Documentation[0].Source)
		if err != nil {
			return nil, fmt.Errorf("decoding package: %w", err)
		}
	}
	docEval := evalDocCoverage(summarizeDocumentation(docPkg))

	numModules, rank, err := computeImporterRank(ctx, ds, um)
	if err != nil {
		return nil, err
	}
	impEval := evalImporterRank(numModules, rank)

	var brkEval eval
	brk, err := computeBreakingReleases(ctx, ds, um, docPkg)
	if err != nil {
		// A failure to load or analyze one of the previous versions should not
		// take down the other evals.
		log.Errorf(ctx, "computeBreakingReleases(%s@%s): %v", um.Path, um.Version, err)
		brkEval = eval{Type: breakingReleasesEval, Value: "unavailable"}
	} else {
		brkEval = evalBreakingReleases(brk)
	}

	var (
		dlEval eval
		md     *internal.ModuleDownloads
	)
	if um.ModulePath == stdlib.ModulePath {
		dlEval = eval{Type: downloadRankEval, Value: "N/A"}
	} else {
		if db, ok := ds.(internal.PostgresDB); ok {
			md, err = db.GetModuleDownloads(ctx, um.ModulePath)
			if err != nil && !errors.Is(err, derrors.NotFound) {
				return nil, err
			}
		}
		dlEval = evalDownloadRank(md)
	}

	details := &evalsDetails{
		Evals: []eval{licEval, modEval, docEval, impEval, brkEval, dlEval},
	}
	if md != nil {
		details.Downloads30d = md.Downloads30d
		details.WeeklyDownloads = md.Weekly
		details.DownloadsChart = makeDownloadsChart(md.Weekly)
	}
	return details, nil
}

// evalDownloadRank converts 30-day module download statistics into a rank evaluation.
func evalDownloadRank(md *internal.ModuleDownloads) eval {
	e := eval{Type: downloadRankEval}
	if md == nil || md.Downloads30d <= 0 || md.Rank <= 0 {
		e.Value = "unknown"
		return e
	}
	e.Score = rankScore(md.Rank)
	e.Value = message.NewPrinter(language.English).Sprint(md.Rank)
	return e
}

// makeDownloadsChart computes SVG polyline/polygon coordinates and sparse axis
// labels for a weekly downloads sparkline chart, similar to pub.dev's weekly
// downloads chart. It returns nil if weekly is empty.
func makeDownloadsChart(weekly []internal.WeeklyDownloads) *downloadsChart {
	if len(weekly) == 0 {
		return nil
	}
	const (
		width     = 320
		height    = 80
		padX      = 4.0
		padTop    = 6.0
		padBottom = 6.0
		plotW     = float64(width) - 2*padX
		plotH     = float64(height) - padTop - padBottom
	)

	var maxDL int64
	for _, w := range weekly {
		maxDL = max(maxDL, w.Downloads)
	}
	scaleMax := max(maxDL, 1)

	pts := make([]string, len(weekly))
	for i, w := range weekly {
		var x float64
		if len(weekly) == 1 {
			x = padX + plotW/2
		} else {
			x = padX + float64(i)*plotW/float64(len(weekly)-1)
		}
		dl := max(0, w.Downloads)
		y := padTop + plotH - (float64(dl)/float64(scaleMax))*plotH
		pts[i] = fmt.Sprintf("%.1f,%.1f", x, y)
	}

	firstX := padX
	lastX := padX + plotW
	if len(weekly) == 1 {
		firstX = padX + plotW/2
		lastX = firstX
	}
	baseY := padTop + plotH
	linePoints := strings.Join(pts, " ")
	areaPoints := fmt.Sprintf("%s %.1f,%.1f %.1f,%.1f", linePoints, lastX, baseY, firstX, baseY)

	maxLabel := message.NewPrinter(language.English).Sprint(maxDL)
	var ariaLabel string
	if len(weekly) == 1 {
		ariaLabel = fmt.Sprintf("Weekly downloads over the past week, peak %s", maxLabel)
	} else {
		ariaLabel = fmt.Sprintf("Weekly downloads over the past %d weeks, peak %s", len(weekly), maxLabel)
	}

	const dateFormat = "Jan 2, 2006"
	var startDate, endDate string
	if first := weekly[0].WeekStart; !first.IsZero() {
		startDate = first.Format(dateFormat)
	}
	if len(weekly) > 1 {
		if last := weekly[len(weekly)-1].WeekStart; !last.IsZero() {
			endDate = last.Format(dateFormat)
		}
	}

	svg := fmt.Sprintf(
		`<svg class="DownloadsChart-svg" viewBox="0 0 %d %d" width="%d" height="%d" aria-hidden="true">`+
			`<polygon class="DownloadsChart-area" points="%s"></polygon>`+
			`<polyline class="DownloadsChart-line" points="%s"></polyline>`+
			`</svg>`,
		width, height, width, height, areaPoints, linePoints,
	)

	return &downloadsChart{
		// Safe: safehtml/template rejects actions inside SVG element attributes,
		// and svg interpolates only integer/float literals derived from constants
		// and finite download counts.
		SVG:       uncheckedconversions.HTMLFromStringKnownToSatisfyTypeContract(svg),
		AriaLabel: ariaLabel,
		MaxLabel:  maxLabel,
		StartDate: startDate,
		EndDate:   endDate,
	}
}

// computeImporterRank returns the number of modules that import the package
// described by um, and its 1-based rank among all packages by that number.
// numModules is -1 if the count is unknown, including when um is not a package.
// rank is 0 if it is unknown or wasn't computed.
func computeImporterRank(ctx context.Context, ds internal.DataSource, um *internal.UnitMeta) (numModules, rank int, err error) {
	if !um.IsPackage() {
		return -1, 0, nil
	}
	counts, err := ds.GetImportedByCounts(ctx, um.Path, um.ModulePath)
	if err != nil {
		return 0, 0, err
	}
	if counts.ModulesUpdatedAt.IsZero() {
		return -1, 0, nil
	}
	// Packages with no importers all tie for last place, so don't
	// bother computing their rank.
	if counts.Modules == 0 {
		return 0, 0, nil
	}
	rank, err = ds.GetImporterRank(ctx, um.Path)
	if err != nil {
		return 0, 0, err
	}
	return counts.Modules, rank, nil
}

// evalImporterRank converts an importer rank into an evaluation.
// numModules is the number of modules that import the package, or -1 if
// unknown. rank is the package's 1-based importer rank, or 0 if unknown.
func evalImporterRank(numModules, rank int) eval {
	e := eval{Type: importerRankEval}
	switch {
	case numModules == 0:
		e.Value = "no importers"
		return e
	case numModules < 0 || rank <= 0:
		e.Value = "unknown"
		return e
	}
	e.Score = rankScore(rank)
	e.Value = message.NewPrinter(language.English).Sprint(rank)
	return e
}

// rankScore maps a positive 1-based rank to a score in [1, 5] using powers of 10.
func rankScore(rank int) int {
	switch {
	case rank <= 100:
		return 5
	case rank <= 1_000:
		return 4
	case rank <= 10_000:
		return 3
	case rank <= 100_000:
		return 2
	default:
		return 1
	}
}

// maxBreakableVersions is the number of versions considered by
// computeBreakingReleases, so at most maxBreakableVersions-1 releases are
// compared with their predecessor.
const maxBreakableVersions = 11

// breakingReleases is the result of computeBreakingReleases.
type breakingReleases struct {
	// breaking is the number of releases with at least one breaking change
	// relative to their predecessor.
	breaking int
	// releases is the number of releases compared with their predecessor,
	// that is, the number of same-major version transitions. It is -1 if the
	// unit is not a breakable package (not a package, a command, or an
	// internal package), and 0 if there are no comparable same-major versions
	// with documentation.
	releases int
	// exempt reports whether the package at its latest breakable version is
	// exempt from breaking-change checks (see breakings.PackageExemptReason).
	// If so, breaking and releases are 0.
	exempt bool
}

// computeBreakingReleases returns the number of releases of the package
// described by um that have at least one breaking change relative to the
// previous release, and the number of releases compared, over its last
// maxBreakableVersions (at most) non-retracted release versions (v1 or higher,
// in the same module), starting from the latest version. Transitions across
// major versions (such as v1 -> v2+incompatible) are skipped. Call-compatible
// and exempt changes are ignored, and nothing is compared if the package
// itself is exempt.
//
// If currentDocPkg is non-nil, it is reused for um.Version to avoid reloading it.
func computeBreakingReleases(ctx context.Context, ds internal.DataSource, um *internal.UnitMeta, currentDocPkg *godoc.Package) (breakingReleases, error) {
	if !um.IsPackage() || um.IsCommand() || isInternalPath(um.Path) {
		return breakingReleases{releases: -1}, nil
	}

	loadAPI := func(ver string) (*breakings.API, error) {
		var docPkg *godoc.Package
		if ver == um.Version && currentDocPkg != nil {
			docPkg = currentDocPkg
		} else {
			vum := *um
			vum.Version = ver
			vu, err := ds.GetUnit(ctx, &vum, internal.WithDocsSource, internal.BuildContext{})
			if err != nil {
				if errors.Is(err, derrors.NotFound) {
					return nil, nil
				}
				return nil, err
			}
			if len(vu.Documentation) == 0 || len(vu.Documentation[0].Source) == 0 {
				return nil, nil
			}
			docPkg, err = godoc.DecodePackage(vu.Documentation[0].Source)
			if err != nil {
				// There's something wrong with this version of the package, and
				// since versions never change, there always will be. Skip it
				// instead of providing no information for the entire set of
				// releases. Only DataSource errors are returned.
				log.Debugf(ctx, "%s@%s: decoding package: %v", um.Path, ver, err)
				return nil, nil
			}
		}
		if isMainPackage(docPkg) {
			return nil, nil
		}
		api, err := breakings.NewAPIFromPackage(um.Path, ver, docPkg)
		if err != nil {
			// See the comment on DecodePackage above.
			log.Debugf(ctx, "%s@%s: constructing API: %v", um.Path, ver, err)
			return nil, nil
		}
		return api, nil
	}

	infos, _, err := ds.GetPathVersions(ctx, um.Path, "", 0, version.TypeRelease)
	if err != nil {
		return breakingReleases{}, err
	}
	var (
		versions     []string
		latestCompat *internal.ModuleInfo // latest non-retracted compatible release
	)
	for _, mi := range infos {
		// Keep only non-retracted release versions from the same module path at
		// v1 or higher. Different major-version modules (e.g. /v2) are allowed
		// to break compatibility, and v0 releases carry no compatibility guarantee.
		if mi.ModulePath != um.ModulePath || mi.Retracted {
			continue
		}
		if !version.IsIncompatible(mi.Version) && (latestCompat == nil || version.Later(mi.Version, latestCompat.Version)) {
			latestCompat = mi
		}
		if m := semver.Major(mi.Version); m != "" && m != "v0" {
			versions = append(versions, mi.Version)
		}
	}
	// Like the go command (see version.LatestVersion), ignore +incompatible
	// versions if the latest compatible version has a go.mod file: the module
	// has adopted proper versioning, and the +incompatible versions are
	// superseded pre-module tags. Otherwise, being later in semver order,
	// they would displace the live versions from the window below.
	if latestCompat != nil && latestCompat.HasGoMod {
		versions = slices.DeleteFunc(versions, version.IsIncompatible)
	}
	slices.SortFunc(versions, func(a, b string) int {
		// semver.Compare ignores build metadata (such as "+incompatible"),
		// so fall back to cmp.Compare for a deterministic order.
		return cmp.Or(semver.Compare(a, b), cmp.Compare(a, b))
	})
	versions = slices.Compact(versions)
	if len(versions) > maxBreakableVersions {
		versions = versions[len(versions)-maxBreakableVersions:]
	}
	if len(versions) < 2 {
		return breakingReleases{}, nil
	}

	// An exempt package (experimental, deprecated, private, ...) makes no
	// compatibility promises, so there is nothing to score. Check the latest
	// breakable version so the result does not depend on um.Version.
	latestVer := versions[len(versions)-1]
	latestAPI, err := loadAPI(latestVer)
	if err != nil {
		return breakingReleases{}, err
	}
	if latestAPI != nil && latestAPI.PackageExemptReason() != "" {
		return breakingReleases{exempt: true}, nil
	}

	var (
		res     breakingReleases
		prev    *breakings.API
		prevVer string
	)
	for i, ver := range versions {
		hasNeighbor := (i > 0 && sameMajorVersion(versions[i-1], ver)) ||
			(i+1 < len(versions) && sameMajorVersion(ver, versions[i+1]))
		if !hasNeighbor {
			prev = nil
			prevVer = ""
			continue
		}
		var curr *breakings.API
		if ver == latestVer {
			curr = latestAPI
		} else {
			curr, err = loadAPI(ver)
			if err != nil {
				return breakingReleases{}, err
			}
		}
		if prev != nil && curr != nil && sameMajorVersion(prevVer, ver) {
			res.releases++
			for _, kind := range prev.Changes(curr) {
				if kind == breakings.ChangeBreaking {
					res.breaking++
					break
				}
			}
		}
		prev = curr
		prevVer = ver
	}
	return res, nil
}

func sameMajorVersion(a, b string) bool {
	m := semver.Major(a)
	return m != "" && m == semver.Major(b)
}

// isInternalPath reports whether path is the import path of an internal package.
func isInternalPath(path string) bool {
	return strings.Contains("/"+path+"/", "/internal/")
}

// isMainPackage reports whether docPkg represents a main package.
func isMainPackage(docPkg *godoc.Package) bool {
	for _, f := range docPkg.Files {
		if f == nil || f.AST == nil || strings.HasSuffix(f.Name, "_test.go") {
			continue
		}
		return f.AST.Name.Name == "main"
	}
	return false
}

// evalBreakingReleases converts the result of computeBreakingReleases into an
// evaluation.
func evalBreakingReleases(br breakingReleases) eval {
	n, m := br.breaking, br.releases
	e := eval{Type: breakingReleasesEval}
	switch {
	case m < 0:
		e.Value = "not applicable"
		return e
	case br.exempt:
		e.Value = "exempt"
		return e
	case m == 0:
		e.Value = "too few versions"
		return e
	case n == 0:
		e.Score = 5
	case n == m:
		e.Score = 1
	case 4*n <= m: // at most a quarter
		e.Score = 4
	case 2*n <= m: // at most half
		e.Score = 3
	default: // more than half, but not all
		e.Score = 2
	}
	e.Value = fmt.Sprintf("%d of %d", n, m)
	return e
}

// evalDocCoverage converts a docSummary into an evaluation.
// The fraction of exported symbols documented is combined
// with the presence of a package comment to produce a raw Score out of 100.
// The number of bars (docEval.Score) divides this range into groups of 20.
// Thus a 5% score is 1 bar, an 82% score is 5 bars, and so on.
//
// The presence of a package doc is worth packageDocFraction, and the fraction
// of documented symbols counts for the rest. For example, if packageDocFraction = 10%,
// then the raw score is:
//
//	10% * (1 if package doc else 0) + 90% * (fraction of doc symbols)
func evalDocCoverage(summary docSummary) eval {
	const packageDocFraction = 0.10

	docEval := eval{Type: docCoverageEval}
	if !summary.packageHasDoc && summary.numHaveDoc == 0 {
		docEval.Score = 0
		docEval.Value = "no comments"
		return docEval
	}

	var rawScore float64
	if summary.packageHasDoc {
		rawScore += packageDocFraction
	}
	f := 1.0
	if summary.numExportedSymbols > 0 {
		f = float64(summary.numHaveDoc) / float64(summary.numExportedSymbols)
	}
	rawScore += (1 - packageDocFraction) * f

	// The score (number of bars) is basically the percentage divided by 20.
	pct := int(math.Round(rawScore * 100))
	if pct == 0 {
		// We know rawScore > 0, so don't use a zero here. Reserve that for
		// when there is really no documentation at all.
		docEval.Score = 1
		// Show percentage to one decimal; "0%" would be confusing.
		// (Although we might still get "0.0%" sometimes.)
		docEval.Value = fmt.Sprintf("%.1f%%", rawScore*100)
	} else {
		// Map a percentage from 1 to 100 to a score from 1 to 5,
		// with 1-20 => 1, 21-40 => 2, etc.
		docEval.Score = (pct-1)/20 + 1
		docEval.Value = fmt.Sprintf("%d%%", pct)
	}
	return docEval
}

const (
	day   = 24 * time.Hour
	month = 31 * day
	year  = 365 * day
)

// ageString formats a time.Duration into a human-readable age string.
func ageString(dur time.Duration) string {
	pluralize := func(n time.Duration, s string) string {
		if n == 1 {
			return fmt.Sprintf("1 %s", s)
		}
		return fmt.Sprintf("%d %ss", n, s)
	}

	if dur < day {
		return "less than a day"
	}
	if dur < month {
		return pluralize(dur/day, "day")
	}
	if dur < year {
		monthStr := pluralize(dur/month, "month")
		days := (dur % month) / day
		if days == 0 {
			return monthStr
		}
		return monthStr + ", " + pluralize(days, "day")
	}

	yearStr := pluralize(dur/year, "year")
	months := (dur % year) / month
	if months == 0 {
		return yearStr
	}
	return yearStr + ", " + pluralize(months, "month")
}

// docSummary is a summary of a package's documentation, intended
// for creating an evaluation.
type docSummary struct {
	packageHasDoc      bool
	numExportedSymbols int // that need documentation
	numHaveDoc         int // number of exported symbols that need doc and have it
}

// summarizeDocumentation produces a docSummary for the given package.
func summarizeDocumentation(docPkg *godoc.Package) docSummary {
	var summary docSummary

	if docPkg == nil || len(docPkg.Files) == 0 {
		return summary
	}

	var files []*ast.File
	for _, f := range docPkg.Files {
		if f == nil || f.AST == nil {
			continue
		}
		if strings.HasSuffix(f.Name, "_test.go") {
			continue
		}
		files = append(files, f.AST)
	}

	if len(files) == 0 {
		return summary
	}

	// We don't insist that main packages have doc.
	// TODO(jba): consider checking the documentation of main packages.
	// They should at least have a package doc.
	// On the other hand, many main packages have an extensive README.md but
	// no package doc.
	pkgName := files[0].Name.Name
	if pkgName == "main" {
		return summary
	}

	for _, file := range files {
		if file.Doc != nil {
			summary.packageHasDoc = true
		}
	}

	CollectSymbols(files, func(_ *ast.Ident, has bool) {
		summary.numExportedSymbols++
		if has {
			summary.numHaveDoc++
		}
	})

	return summary
}

// collectInterfaceMethods walks files looking for top-level exported interface
// declarations. For every exported method in those interfaces (including methods
// embedded from other interfaces) that has documentation, it records a mapping
// from the method's name to its signature (e.g., "() string").
// This map is formatted identically to conventionalMethods.
func collectInterfaceMethods(files []*ast.File) map[interfaceMethod]bool {
	// First pass: index all top-level interface declarations in the package by their
	// type name (both exported and unexported). We need to index unexported interfaces
	// as well because an exported interface may embed an unexported interface from the
	// same package, and we must be able to look up its AST to collect those embedded methods.
	ifaceMap := make(map[string]*ast.InterfaceType)
	for _, file := range files {
		for _, decl := range file.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				if t, ok := ts.Type.(*ast.InterfaceType); ok {
					ifaceMap[ts.Name.Name] = t
				}
			}
		}
	}

	methods := make(map[interfaceMethod]bool)

	// collect visits all methods defined in itype and adds any exported,
	// documented methods to the methods map. When it encounters an embedded interface
	// (or type constraint), it resolves the interface name in ifaceMap and recursively
	// collects from the embedded interface. The visited map tracks interfaces currently
	// being traversed to prevent infinite recursion in case of cyclic or repeated embedding.
	var collect func(itype *ast.InterfaceType, visited map[string]bool)
	collect = func(itype *ast.InterfaceType, visited map[string]bool) {
		if itype == nil || itype.Methods == nil {
			return
		}
		for _, field := range itype.Methods.List {
			if len(field.Names) == 0 { // embedded interface or union
				embeddedName := identName(field.Type)
				if embeddedName != "" && !visited[embeddedName] {
					if ei, ok := ifaceMap[embeddedName]; ok {
						visited[embeddedName] = true
						collect(ei, visited)
					}
				}
				continue
			}
			ftype, ok := field.Type.(*ast.FuncType)
			if !ok {
				continue
			}
			if !hasComment(field.Doc) && !hasComment(field.Comment) {
				continue
			}
			// There should only be one name, but just to play it safe, loop.
			for _, name := range field.Names {
				if name.IsExported() {
					methods[interfaceMethod{name.Name, sigString(ftype)}] = true
				}
			}
		}
	}

	// Second pass: iterate over all collected interfaces and initiate method collection
	// only for top-level exported interfaces. Methods from unexported interfaces will
	// only be included if they were embedded within one of these exported interfaces.
	visited := make(map[string]bool)
	for name, itype := range ifaceMap {
		if ast.IsExported(name) && !visited[name] {
			visited[name] = true
			collect(itype, visited)
		}
	}
	return methods
}

// CollectSymbols visits files looking for exported symbols that need
// documentation. It calls add(id, true) for a symbol if it has documentation,
// and add(id, false) if it does not, where id is the *ast.Ident of the symbol.
//
// This signature is overkill for production use, where we just want to count.
// But it's useful for tests, to compare sets of symbols.
//
// This function accepts various forms of documentation, such as trailing line
// comments or group-level comments, to capture a broad signal of documented
// API surface. It does not enforce standard Go documentation formatting
// (e.g., "Name does...").
func CollectSymbols(files []*ast.File, add func(id *ast.Ident, has bool)) {
	for _, file := range files {
		if file != nil && file.Doc != nil && dochtml.IsDeprecated(file.Doc.Text()) {
			return
		}
	}

	ifaceMethods := collectInterfaceMethods(files)

	// specDoc finds the doc comment for a spec. Typically this will be doc itself,
	// but if absent:
	// - for consts and vars, we use the comment on the enclosing GenDecl (d.Doc)
	// - for types, we only use the GenDecl comment if this is a single-spec declaration
	//   (e.g. `type T struct{}`),
	// If both comments are absent, comment is a trailing line comment on the same
	// line, which we generously accept.
	specDoc := func(doc, comment *ast.CommentGroup, d *ast.GenDecl) *ast.CommentGroup {
		if doc != nil {
			return doc
		}
		if d.Doc != nil && (d.Tok != token.TYPE || len(d.Specs) == 1) {
			return d.Doc
		}
		return comment
	}

	// Walk the top-level declarations of every file.
	for _, file := range files {
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				// If a method, both the method and the receiver must be exported.
				if !d.Name.IsExported() {
					continue
				}
				if d.Recv != nil {
					recvName := recvTypeName(d.Recv)
					if !ast.IsExported(recvName) {
						continue
					}
					m := interfaceMethod{name: d.Name.Name, signature: sigString(d.Type)}
					if conventionalMethods[m] || ifaceMethods[m] {
						continue
					}
				}
				add(d.Name, hasComment(d.Doc))
			case *ast.GenDecl:
				if d.Tok == token.IMPORT {
					continue
				}
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						if s.Name.IsExported() {
							doc := specDoc(s.Doc, s.Comment, d)
							add(s.Name, hasComment(doc))
						}
					case *ast.ValueSpec:
						for _, name := range s.Names {
							if name.IsExported() {
								doc := specDoc(s.Doc, s.Comment, d)
								add(name, hasComment(doc))
							}
						}
					}
				}
			}
		}
	}
}

// recvTypeName extracts the type name of the receiver from a receiver field list,
// handling pointer receivers and generic type instantiations (e.g., *T or T[P]).
// The receiver type is the first one in the list.
// It returns "" if it cannot find a receiver type.
func recvTypeName(recv *ast.FieldList) string {
	if recv == nil || len(recv.List) == 0 {
		return ""
	}
	return identName(recv.List[0].Type)
}

// identName extracts the name of an identifier from an expression,
// handling pointer expressions (*T) and generic type instantiations (T[P] or T[P1, P2]).
func identName(expr ast.Expr) string {
	if ptr, ok := expr.(*ast.StarExpr); ok {
		expr = ptr.X
	}
	switch x := expr.(type) {
	case *ast.IndexExpr:
		expr = x.X
	case *ast.IndexListExpr:
		expr = x.X
	}
	if ident, ok := expr.(*ast.Ident); ok {
		return ident.Name
	}
	return ""
}

// hasComment reports whether the comment group actually contains a non-empty comment.
func hasComment(doc *ast.CommentGroup) bool {
	return doc != nil && strings.TrimSpace(doc.Text()) != ""
}

// An interfaceMethod is a method from an interface.
type interfaceMethod struct {
	name      string
	signature string
}

// conventionalMethods maps common, standard method names like String and Error
// to their signatures. These methods are often undocumented, and that's fine.
var conventionalMethods = map[interfaceMethod]bool{
	{"String", "() string"}:               true, // fmt.Stringer
	{"Error", "() string"}:                true, // error
	{"Unwrap", "() error"}:                true, // for errors.Unwrap
	{"Len", "() int"}:                     true, // sort.Interface
	{"Less", "(int, int) bool"}:           true, // sort.Interface
	{"Swap", "(int, int)"}:                true, // sort.Interface
	{"Read", "([]byte) (int, error)"}:     true, // io.Reader
	{"Close", "() error"}:                 true, // io.ReadCloser
	{"Write", "([]byte) (int, error)"}:    true, // io.Writer
	{"MarshalJSON", "() ([]byte, error)"}: true, // json.Marshaler
	{"UnmarshalJSON", "([]byte) error"}:   true, // json.Unmarshaler
}

// sigString returns a string representation of a function signature
// without parameter or return names (e.g., "(int, int) bool").
func sigString(ft *ast.FuncType) string {
	if ft == nil {
		return ""
	}
	paramTypes := fieldListTypes(ft.Params)
	resTypes := fieldListTypes(ft.Results)

	var buf strings.Builder
	buf.WriteString("(")
	buf.WriteString(strings.Join(paramTypes, ", "))
	buf.WriteString(")")

	if len(resTypes) == 1 {
		buf.WriteString(" ")
		buf.WriteString(resTypes[0])
	} else if len(resTypes) > 1 {
		buf.WriteString(" (")
		buf.WriteString(strings.Join(resTypes, ", "))
		buf.WriteString(")")
	}
	return buf.String()
}

func fieldListTypes(fl *ast.FieldList) []string {
	if fl == nil {
		return nil
	}
	var types []string
	for _, field := range fl.List {
		n := len(field.Names)
		if n == 0 {
			n = 1
		}
		tstr := nodeString(field.Type)
		for i := 0; i < n; i++ {
			types = append(types, tstr)
		}
	}
	return types
}

// nodeString returns a string for node.
func nodeString(node ast.Node) string {
	var buf bytes.Buffer
	printer.Fprint(&buf, token.NewFileSet(), node)
	return buf.String()
}
