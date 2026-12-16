// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package evals

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"golang.org/x/pkgsite/internal"
	"golang.org/x/pkgsite/internal/godoc"
	"golang.org/x/pkgsite/internal/licenses"
	"golang.org/x/pkgsite/internal/stdlib"
	"golang.org/x/pkgsite/internal/testing/fakedatasource"
	"golang.org/x/pkgsite/internal/testing/sample"
	"golang.org/x/tools/txtar"
)

func TestFetch(t *testing.T) {
	ctx := t.Context()

	mit := &licenses.Metadata{Types: []string{"MIT"}, FilePath: "LICENSE"}
	mitLicense := &licenses.License{
		Metadata: mit,
		Contents: []byte("MIT License"),
	}

	tests := []struct {
		name              string
		modulePath        string
		version           string
		isRedistributable bool
		licenses          []*licenses.License
		docFiles          map[string]string
		downloads         *internal.ModuleDownloads
		want              []Eval
	}{
		{
			name:              "no license, untagged pseudo version",
			version:           "v0.0.0-20260101120000-abcdef123456",
			isRedistributable: false,
			licenses:          nil,
			want: []Eval{
				{
					Type:  License,
					Score: 0,
					Value: "no license",
				},
				{
					Type:  ModuleVersion,
					Score: 0,
					Value: "untagged",
				},
				{
					Type:  DocCoverage,
					Score: 1,
					Value: "10%",
				},
				{
					Type:  ImporterRank,
					Score: 0,
					Value: "no importers",
				},
				{
					Type:  BreakingReleases,
					Score: 0,
					Value: "too few versions",
				},
				{
					Type:  DownloadRank,
					Score: 0,
					Value: "unknown",
				},
			},
		},
		{
			name:              "no license, prerelease",
			version:           "v1.2.3-alpha",
			isRedistributable: false,
			licenses:          nil,
			want: []Eval{
				{
					Type:  License,
					Score: 0,
					Value: "no license",
				},
				{
					Type:  ModuleVersion,
					Score: 1,
					Value: "tagged, unstable",
				},
				{
					Type:  DocCoverage,
					Score: 1,
					Value: "10%",
				},
				{
					Type:  ImporterRank,
					Score: 0,
					Value: "no importers",
				},
				{
					Type:  BreakingReleases,
					Score: 0,
					Value: "too few versions",
				},
				{
					Type:  DownloadRank,
					Score: 0,
					Value: "unknown",
				},
			},
		},
		{
			name:              "non-redistributable license, unstable v0 tagged version",
			version:           "v0.1.0",
			isRedistributable: false,
			licenses:          []*licenses.License{mitLicense},
			want: []Eval{
				{
					Type:  License,
					Score: 1,
					Value: "non-redistributable license",
				},
				{
					Type:  ModuleVersion,
					Score: 1,
					Value: "tagged, unstable",
				},
				{
					Type:  DocCoverage,
					Score: 1,
					Value: "10%",
				},
				{
					Type:  ImporterRank,
					Score: 0,
					Value: "no importers",
				},
				{
					Type:  BreakingReleases,
					Score: 0,
					Value: "too few versions",
				},
				{
					Type:  DownloadRank,
					Score: 0,
					Value: "unknown",
				},
			},
		},
		{
			name:              "redistributable license, stable v1 tagged version",
			version:           "v1.2.3",
			isRedistributable: true,
			licenses:          []*licenses.License{mitLicense},
			want: []Eval{
				{
					Type:  License,
					Score: 2,
					Value: "redistributable license",
				},
				{
					Type:  ModuleVersion,
					Score: 2,
					Value: "tagged, stable",
				},
				{
					Type:  DocCoverage,
					Score: 1,
					Value: "10%",
				},
				{
					Type:  ImporterRank,
					Score: 0,
					Value: "no importers",
				},
				{
					Type:  BreakingReleases,
					Score: 0,
					Value: "too few versions",
				},
				{
					Type:  DownloadRank,
					Score: 0,
					Value: "unknown",
				},
			},
		},
		{
			name:              "no documentation comments",
			version:           "v1.2.3",
			isRedistributable: true,
			licenses:          []*licenses.License{mitLicense},
			docFiles: map[string]string{
				"foo.go": `package foo
func Bar() {}
`,
			},
			want: []Eval{
				{
					Type:  License,
					Score: 2,
					Value: "redistributable license",
				},
				{
					Type:  ModuleVersion,
					Score: 2,
					Value: "tagged, stable",
				},
				{
					Type:  DocCoverage,
					Score: 0,
					Value: "no comments",
				},
				{
					Type:  ImporterRank,
					Score: 0,
					Value: "no importers",
				},
				{
					Type:  BreakingReleases,
					Score: 0,
					Value: "too few versions",
				},
				{
					Type:  DownloadRank,
					Score: 0,
					Value: "unknown",
				},
			},
		},
		{
			name:              "redistributable license, stable version, documentation, downloads",
			version:           "v1.2.3",
			isRedistributable: true,
			licenses:          []*licenses.License{mitLicense},
			docFiles: map[string]string{
				"foo.go": `// Package foo provides foo.
package foo

// Bar does bar.
func Bar() {}

func Baz() {}
`,
			},
			downloads: &internal.ModuleDownloads{
				Downloads30d: 12345,
				Rank:         15,
				Weekly: []internal.WeeklyDownloads{
					{WeekStart: time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC), Downloads: 3000},
					{WeekStart: time.Date(2026, 10, 19, 0, 0, 0, 0, time.UTC), Downloads: 4500},
				},
			},
			want: []Eval{
				{
					Type:  License,
					Score: 2,
					Value: "redistributable license",
				},
				{
					Type:  ModuleVersion,
					Score: 2,
					Value: "tagged, stable",
				},
				{
					Type:  DocCoverage,
					Score: 3,
					Value: "55%",
				},
				{
					Type:  ImporterRank,
					Score: 0,
					Value: "no importers",
				},
				{
					Type:  BreakingReleases,
					Score: 0,
					Value: "too few versions",
				},
				{
					Type:  DownloadRank,
					Score: 5,
					Value: "15",
				},
			},
		},
		{
			name:              "standard library package",
			modulePath:        stdlib.ModulePath,
			version:           "v1.22.0",
			isRedistributable: true,
			licenses:          []*licenses.License{mitLicense},
			want: []Eval{
				{
					Type:  License,
					Score: 2,
					Value: "redistributable license",
				},
				{
					Type:  ModuleVersion,
					Score: 2,
					Value: "tagged, stable",
				},
				{
					Type:  DocCoverage,
					Score: 1,
					Value: "10%",
				},
				{
					Type:  ImporterRank,
					Score: 0,
					Value: "no importers",
				},
				{
					Type:  BreakingReleases,
					Score: 0,
					Value: "too few versions",
				},
				{
					Type:  DownloadRank,
					Score: 0,
					Value: "N/A",
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fds := fakedatasource.New()
			modPath := tt.modulePath
			if modPath == "" {
				modPath = sample.ModulePath
			}
			mod := sample.Module(modPath, tt.version, sample.Suffix)
			mod.IsRedistributable = tt.isRedistributable
			mod.Licenses = tt.licenses
			for _, u := range mod.Units {
				u.IsRedistributable = tt.isRedistributable
				u.LicenseContents = tt.licenses
				if tt.docFiles != nil {
					docPkg := parseTestPackage(t, tt.docFiles)
					src, err := docPkg.Encode(ctx)
					if err != nil {
						t.Fatal(err)
					}
					u.Documentation = []*internal.Documentation{
						{
							GOOS:     internal.All,
							GOARCH:   internal.All,
							Synopsis: "synopsis",
							Source:   src,
						},
					}
				}
			}
			fds.MustInsertModule(t, mod)
			if tt.downloads != nil {
				fds.SetModuleDownloads(modPath, tt.downloads)
			}

			unitPath := modPath + "/" + sample.Suffix
			if modPath == stdlib.ModulePath {
				unitPath = sample.Suffix
			}
			um := &internal.UnitMeta{
				Path:       unitPath,
				Name:       sample.Suffix,
				ModuleInfo: mod.ModuleInfo,
			}

			got, gotDownloads, err := Fetch(ctx, fds, um)
			if err != nil {
				t.Fatalf("Fetch() error = %v", err)
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("Fetch() mismatch (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff(tt.downloads, gotDownloads); diff != "" {
				t.Errorf("Fetch() downloads mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestEvalDownloadRank(t *testing.T) {
	testCases := []struct {
		name string
		md   *internal.ModuleDownloads
		want Eval
	}{
		{
			name: "nil downloads",
			md:   nil,
			want: Eval{Type: DownloadRank, Score: 0, Value: "unknown"},
		},
		{
			name: "zero downloads",
			md:   &internal.ModuleDownloads{Downloads30d: 0},
			want: Eval{Type: DownloadRank, Score: 0, Value: "unknown"},
		},
		{
			name: "unknown rank",
			md:   &internal.ModuleDownloads{Downloads30d: 100, Rank: 0},
			want: Eval{Type: DownloadRank, Score: 0, Value: "unknown"},
		},
		{
			name: "negative rank",
			md:   &internal.ModuleDownloads{Downloads30d: 100, Rank: -1},
			want: Eval{Type: DownloadRank, Score: 0, Value: "unknown"},
		},
		{
			name: "rank 1",
			md:   &internal.ModuleDownloads{Downloads30d: 50000, Rank: 1},
			want: Eval{Type: DownloadRank, Score: 5, Value: "1"},
		},
		{
			name: "rank 100",
			md:   &internal.ModuleDownloads{Downloads30d: 10000, Rank: 100},
			want: Eval{Type: DownloadRank, Score: 5, Value: "100"},
		},
		{
			name: "rank 101",
			md:   &internal.ModuleDownloads{Downloads30d: 9000, Rank: 101},
			want: Eval{Type: DownloadRank, Score: 4, Value: "101"},
		},
		{
			name: "rank 1000",
			md:   &internal.ModuleDownloads{Downloads30d: 5000, Rank: 1000},
			want: Eval{Type: DownloadRank, Score: 4, Value: "1,000"},
		},
		{
			name: "rank 1001",
			md:   &internal.ModuleDownloads{Downloads30d: 4000, Rank: 1001},
			want: Eval{Type: DownloadRank, Score: 3, Value: "1,001"},
		},
		{
			name: "rank 10000",
			md:   &internal.ModuleDownloads{Downloads30d: 1000, Rank: 10000},
			want: Eval{Type: DownloadRank, Score: 3, Value: "10,000"},
		},
		{
			name: "rank 10001",
			md:   &internal.ModuleDownloads{Downloads30d: 900, Rank: 10001},
			want: Eval{Type: DownloadRank, Score: 2, Value: "10,001"},
		},
		{
			name: "rank 100000",
			md:   &internal.ModuleDownloads{Downloads30d: 100, Rank: 100000},
			want: Eval{Type: DownloadRank, Score: 2, Value: "100,000"},
		},
		{
			name: "rank 100001",
			md:   &internal.ModuleDownloads{Downloads30d: 50, Rank: 100001},
			want: Eval{Type: DownloadRank, Score: 1, Value: "100,001"},
		},
		{
			name: "rank 250000",
			md:   &internal.ModuleDownloads{Downloads30d: 5, Rank: 250000},
			want: Eval{Type: DownloadRank, Score: 1, Value: "250,000"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := evalDownloadRank(tc.md)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("evalDownloadRank(%+v) mismatch (-want +got):\n%s", tc.md, diff)
			}
		})
	}
}

func TestComputeReusesPrefetchedCountsAndBuildContext(t *testing.T) {
	ctx := t.Context()
	fds := fakedatasource.New()

	encodeDoc := func(src string) []byte {
		t.Helper()
		b, err := parseTestPackage(t, map[string]string{"p.go": src}).Encode(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	// Insert v1.0.0 and v1.1.0 with distinct linux/amd64 and windows/amd64 docs:
	// linux/amd64 is compatible, windows/amd64 removes WinOnly (breaking).
	for _, ver := range []struct {
		v      string
		linSrc string
		winSrc string
	}{
		{"v1.0.0", "package p\nfunc Keep() {}\n", "package p\nfunc WinOnly() {}\n"},
		{"v1.1.0", "package p\nfunc Keep() {}\n", "package p\n"},
	} {
		mod := sample.Module("m.com", ver.v, "p")
		for _, u := range mod.Units {
			if u.Path == "m.com/p" {
				u.Documentation = []*internal.Documentation{
					{GOOS: "linux", GOARCH: "amd64", Source: encodeDoc(ver.linSrc)},
					{GOOS: "windows", GOARCH: "amd64", Source: encodeDoc(ver.winSrc)},
				}
			}
		}
		fds.MustInsertModule(t, mod)
	}

	// Add an importer so GetImporterRank returns rank 1.
	imp := sample.Module("imp.com", "v1.0.0", "q")
	imp.Packages()[0].Imports = []string{"m.com/p"}
	fds.MustInsertModule(t, imp)

	um, err := fds.GetUnitMeta(ctx, "m.com/p", "m.com", "v1.1.0")
	if err != nil {
		t.Fatal(err)
	}
	bc := internal.BuildContext{GOOS: "windows", GOARCH: "amd64"}
	u, err := fds.GetUnit(ctx, um, internal.WithLicenses|internal.WithDocsSource, bc)
	if err != nil {
		t.Fatal(err)
	}

	// Pass a DataSource whose GetImportedByCounts fails, to verify prefetched
	// counts are reused without calling GetImportedByCounts again.
	ds := failingCountsDataSource{fds}
	prefetched := &internal.ImportedByCounts{
		Modules:          1,
		ModulesUpdatedAt: time.Now(),
	}
	got, _, err := Compute(ctx, ds, u, bc, prefetched)
	if err != nil {
		t.Fatalf("Compute() error = %v", err)
	}
	want := []Eval{
		{Type: License, Score: 2, Value: "redistributable license"},
		{Type: ModuleVersion, Score: 2, Value: "tagged, stable"},
		{Type: DocCoverage, Score: 0, Value: "no comments"},
		{Type: ImporterRank, Score: 5, Value: "1"},
		{Type: BreakingReleases, Score: 1, Value: "1 of 1"},
		{Type: DownloadRank, Score: 0, Value: "unknown"},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Compute() mismatch (-want +got):\n%s", diff)
	}
}

// failingCountsDataSource is a DataSource whose GetImportedByCounts always fails.
type failingCountsDataSource struct {
	internal.DataSource
}

func (failingCountsDataSource) GetImportedByCounts(context.Context, string, string) (internal.ImportedByCounts, error) {
	return internal.ImportedByCounts{}, errors.New("GetImportedByCounts failed")
}

func TestComputeUnavailable(t *testing.T) {
	ctx := t.Context()
	fds := fakedatasource.New()
	mod := sample.Module("m.com", "v1.0.0", "p")
	fds.MustInsertModule(t, mod)
	imp := sample.Module("imp.com", "v1.0.0", "q")
	imp.Packages()[0].Imports = []string{"m.com/p"}
	fds.MustInsertModule(t, imp)

	um, err := fds.GetUnitMeta(ctx, "m.com/p", "m.com", "v1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	getUnit := func(t *testing.T) *internal.Unit {
		t.Helper()
		u, err := fds.GetUnit(ctx, um, internal.WithLicenses|internal.WithDocsSource, internal.BuildContext{})
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	// find returns the evaluation of type typ.
	find := func(t *testing.T, es []Eval, typ *Type) Eval {
		t.Helper()
		for _, e := range es {
			if e.Type == typ {
				return e
			}
		}
		t.Fatalf("no %s eval", typ.Name)
		return Eval{}
	}

	t.Run("importer rank", func(t *testing.T) {
		got, _, err := Compute(ctx, failingRankDataSource{fds}, getUnit(t), internal.BuildContext{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 6 {
			t.Fatalf("got %d evals, want 6", len(got))
		}
		want := Eval{Type: ImporterRank, Value: "unavailable"}
		if diff := cmp.Diff(want, find(t, got, ImporterRank)); diff != "" {
			t.Errorf("mismatch (-want +got):\n%s", diff)
		}
		// The other evaluations are unaffected.
		if e := find(t, got, License); e.Value == "unavailable" {
			t.Errorf("license eval is unavailable")
		}
	})

	t.Run("imported-by counts", func(t *testing.T) {
		// With no prefetched counts, Compute calls GetImportedByCounts, which fails.
		got, _, err := Compute(ctx, failingCountsDataSource{fds}, getUnit(t), internal.BuildContext{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		want := Eval{Type: ImporterRank, Value: "unavailable"}
		if diff := cmp.Diff(want, find(t, got, ImporterRank)); diff != "" {
			t.Errorf("mismatch (-want +got):\n%s", diff)
		}
		if e := find(t, got, License); e.Value == "unavailable" {
			t.Errorf("license eval is unavailable")
		}
	})

	t.Run("undecodable documentation", func(t *testing.T) {
		u := getUnit(t)
		u.Documentation = []*internal.Documentation{{
			GOOS:   internal.All,
			GOARCH: internal.All,
			Source: []byte("not an encoded package"),
		}}
		got, _, err := Compute(ctx, fds, u, internal.BuildContext{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		want := Eval{Type: DocCoverage, Value: "unavailable"}
		if diff := cmp.Diff(want, find(t, got, DocCoverage)); diff != "" {
			t.Errorf("mismatch (-want +got):\n%s", diff)
		}
		if e := find(t, got, ImporterRank); e.Value == "unavailable" {
			t.Errorf("importer rank eval is unavailable")
		}
	})

	t.Run("downloads", func(t *testing.T) {
		got, md, err := Compute(ctx, failingDownloadsDataSource{fds}, getUnit(t), internal.BuildContext{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if md != nil {
			t.Errorf("got downloads %+v, want nil", md)
		}
		want := Eval{Type: DownloadRank, Value: "unavailable"}
		if diff := cmp.Diff(want, find(t, got, DownloadRank)); diff != "" {
			t.Errorf("mismatch (-want +got):\n%s", diff)
		}
		if e := find(t, got, License); e.Value == "unavailable" {
			t.Errorf("license eval is unavailable")
		}
	})
}

// failingDownloadsDataSource is a data source whose GetModuleDownloads always fails.
type failingDownloadsDataSource struct {
	*fakedatasource.FakeDataSource
}

func (failingDownloadsDataSource) GetModuleDownloads(context.Context, string) (*internal.ModuleDownloads, error) {
	return nil, errors.New("GetModuleDownloads failed")
}

// failingRankDataSource is a DataSource whose GetImporterRank always fails.
type failingRankDataSource struct {
	internal.DataSource
}

func (failingRankDataSource) GetImporterRank(context.Context, string) (int, error) {
	return 0, errors.New("GetImporterRank failed")
}

func TestComputeImporterRank(t *testing.T) {
	ctx := t.Context()
	fds := fakedatasource.New()

	// Module m.com has packages a, b and c.
	// a is imported by two modules, b by one, and c by none.
	mod := sample.Module("m.com", sample.VersionString, "a", "b", "c")
	fds.MustInsertModule(t, mod)
	imp1 := sample.Module("imp1.com", sample.VersionString, "p")
	imp1.Packages()[0].Imports = []string{"m.com/a", "m.com/b"}
	fds.MustInsertModule(t, imp1)
	imp2 := sample.Module("imp2.com", sample.VersionString, "p")
	imp2.Packages()[0].Imports = []string{"m.com/a"}
	fds.MustInsertModule(t, imp2)

	unitMeta := func(path, name string) *internal.UnitMeta {
		return &internal.UnitMeta{Path: path, Name: name, ModuleInfo: mod.ModuleInfo}
	}

	for _, test := range []struct {
		name           string
		ds             internal.DataSource
		um             *internal.UnitMeta
		wantNumModules int
		wantRank       int
	}{
		{"most imported", fds, unitMeta("m.com/a", "a"), 2, 1},
		{"less imported", fds, unitMeta("m.com/b", "b"), 1, 2},
		{"no importers", fds, unitMeta("m.com/c", "c"), 0, 0},
		{"not a package", fds, unitMeta("m.com", ""), -1, 0},
		{"unknown count", unknownCountsDataSource{fds}, unitMeta("m.com/a", "a"), -1, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			gotNumModules, gotRank, err := computeImporterRank(ctx, test.ds, test.um, nil)
			if err != nil {
				t.Fatal(err)
			}
			if gotNumModules != test.wantNumModules || gotRank != test.wantRank {
				t.Errorf("got (%d, %d), want (%d, %d)",
					gotNumModules, gotRank, test.wantNumModules, test.wantRank)
			}
		})
	}
}

// unknownCountsDataSource is a DataSource whose imported-by counts
// have never been computed.
type unknownCountsDataSource struct {
	internal.DataSource
}

func (unknownCountsDataSource) GetImportedByCounts(context.Context, string, string) (internal.ImportedByCounts, error) {
	return internal.ImportedByCounts{}, nil
}

func TestEvalImporterRank(t *testing.T) {
	tests := []struct {
		numModules int
		rank       int
		wantScore  int
		wantValue  string
	}{
		{-1, 0, 0, "unknown"},
		{-1, 5, 0, "unknown"},
		{0, 0, 0, "no importers"},
		{3, 0, 0, "unknown"},
		{3, -1, 0, "unknown"},
		{3, 1, 5, "1"},
		{3, 100, 5, "100"},
		{3, 101, 4, "101"},
		{3, 1000, 4, "1,000"},
		{3, 1001, 3, "1,001"},
		{3, 10000, 3, "10,000"},
		{3, 10001, 2, "10,001"},
		{3, 100000, 2, "100,000"},
		{3, 100001, 1, "100,001"},
		{3, 250000, 1, "250,000"},
	}
	for _, tc := range tests {
		got := evalImporterRank(tc.numModules, tc.rank)
		want := Eval{
			Type:  ImporterRank,
			Score: tc.wantScore,
			Value: tc.wantValue,
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("evalImporterRank(%d, %d) mismatch (-want +got):\n%s", tc.numModules, tc.rank, diff)
		}
	}
}

func TestEvalBreakingReleases(t *testing.T) {
	tests := []struct {
		breaking  int
		releases  int
		wantScore int
		wantValue string
	}{
		{0, -1, 0, "not applicable"},
		{0, 0, 0, "too few versions"},
		{0, 1, 5, "0 of 1"},
		{0, 10, 5, "0 of 10"},
		{1, 10, 4, "1 of 10"}, // 10%
		{1, 4, 4, "1 of 4"},   // exactly a quarter
		{2, 10, 4, "2 of 10"}, // 20%
		{3, 10, 3, "3 of 10"}, // 30%
		{1, 2, 3, "1 of 2"},   // exactly half
		{5, 10, 3, "5 of 10"}, // exactly half
		{6, 10, 2, "6 of 10"}, // 60%
		{3, 4, 2, "3 of 4"},   // 75%
		{9, 10, 2, "9 of 10"}, // 90%
		{1, 1, 1, "1 of 1"},   // every release breaks
		{10, 10, 1, "10 of 10"},
	}
	for _, tc := range tests {
		got := evalBreakingReleases(breakingReleases{breaking: tc.breaking, releases: tc.releases})
		want := Eval{
			Type:  BreakingReleases,
			Score: tc.wantScore,
			Value: tc.wantValue,
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("evalBreakingReleases(%d, %d) mismatch (-want +got):\n%s", tc.breaking, tc.releases, diff)
		}
	}

	got := evalBreakingReleases(breakingReleases{exempt: true})
	want := Eval{Type: BreakingReleases, Score: 0, Value: "exempt"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("evalBreakingReleases(exempt) mismatch (-want +got):\n%s", diff)
	}
}

func TestComputeBreakingReleases(t *testing.T) {
	ctx := t.Context()
	defaultBC := internal.BuildContext{}

	// newPkgModule returns a module at modPath@ver whose package at suffix has
	// documentation built from files. It does not insert the module.
	newPkgModule := func(t *testing.T, modPath, ver, suffix string, files map[string]string) *internal.Module {
		t.Helper()
		mod := sample.Module(modPath, ver, suffix)
		docPkg := parseTestPackage(t, files)
		encoded, err := docPkg.Encode(ctx)
		if err != nil {
			t.Fatal(err)
		}
		pkgPath := modPath + "/" + suffix
		if suffix == "" {
			pkgPath = modPath
		}
		for _, u := range mod.Units {
			if u.Path == pkgPath {
				u.Documentation = []*internal.Documentation{{
					GOOS:   internal.All,
					GOARCH: internal.All,
					Source: encoded,
				}}
			}
		}
		return mod
	}
	// insertPkg inserts a module at modPath@ver whose package at suffix has
	// the single source file src.
	insertPkg := func(t *testing.T, fds *fakedatasource.FakeDataSource, modPath, ver, suffix, src string) *internal.Module {
		t.Helper()
		mod := newPkgModule(t, modPath, ver, suffix, map[string]string{"p.go": src})
		fds.MustInsertModule(t, mod)
		return mod
	}
	// insertPkgNoGoMod is like insertPkg, but the module version has no go.mod file.
	insertPkgNoGoMod := func(t *testing.T, fds *fakedatasource.FakeDataSource, modPath, ver, suffix, src string) *internal.Module {
		t.Helper()
		mod := newPkgModule(t, modPath, ver, suffix, map[string]string{"p.go": src})
		mod.HasGoMod = false
		fds.MustInsertModule(t, mod)
		return mod
	}
	// insertRetractedPkg is like insertPkg, but the module version is retracted.
	insertRetractedPkg := func(t *testing.T, fds *fakedatasource.FakeDataSource, modPath, ver, suffix, src string) *internal.Module {
		t.Helper()
		mod := newPkgModule(t, modPath, ver, suffix, map[string]string{"p.go": src})
		mod.Retracted = true
		fds.MustInsertModule(t, mod)
		return mod
	}

	t.Run("not applicable", func(t *testing.T) {
		fds := fakedatasource.New()
		mod := sample.Module("m.com", "v1.0.0", "p")
		fds.MustInsertModule(t, mod)
		for _, tc := range []struct {
			name string
			um   *internal.UnitMeta
		}{
			{"directory", &internal.UnitMeta{Path: "m.com", Name: "", ModuleInfo: mod.ModuleInfo}},
			{"command", &internal.UnitMeta{Path: "m.com/cmd", Name: "main", ModuleInfo: mod.ModuleInfo}},
			{"internal mid", &internal.UnitMeta{Path: "m.com/internal/p", Name: "p", ModuleInfo: mod.ModuleInfo}},
			{"internal leaf", &internal.UnitMeta{Path: "m.com/p/internal", Name: "internal", ModuleInfo: mod.ModuleInfo}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got, err := computeBreakingReleases(ctx, fds, tc.um, defaultBC, nil)
				if err != nil {
					t.Fatal(err)
				}
				if got != (breakingReleases{breaking: 0, releases: -1}) {
					t.Errorf("got %+v, want %+v", got, breakingReleases{breaking: 0, releases: -1})
				}
			})
		}
	})

	t.Run("ignores v0 prerelease and pseudo versions", func(t *testing.T) {
		fds := fakedatasource.New()
		insertPkg(t, fds, "m.com", "v0.1.0", "p", "package p\nfunc Removed() {}\n")
		insertPkg(t, fds, "m.com", "v0.2.0", "p", "package p\n")
		insertPkg(t, fds, "m.com", "v1.0.0-alpha.1", "p", "package p\nfunc Alpha() {}\n")
		insertPkg(t, fds, "m.com", "v0.0.0-20260101120000-abcdef123456", "p", "package p\nfunc Pseudo() {}\n")
		mod := insertPkg(t, fds, "m.com", "v1.0.0", "p", "package p\nfunc Stable() {}\n")

		um := &internal.UnitMeta{Path: "m.com/p", Name: "p", ModuleInfo: mod.ModuleInfo}
		got, err := computeBreakingReleases(ctx, fds, um, defaultBC, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got != (breakingReleases{breaking: 0, releases: 0}) {
			t.Errorf("got %+v, want %+v", got, breakingReleases{breaking: 0, releases: 0})
		}
	})

	t.Run("counts only breaking changes", func(t *testing.T) {
		fds := fakedatasource.New()
		// v1.0.0 -> v1.1.0:
		//   Break1 removed (breaking)
		//   Break2 signature changed (breaking)
		//   CallCompat adds variadic param (call-compatible, ignored)
		//   ExemptSym has implementation detail comment (exempt, ignored)
		//   XXX_Proto protobuf symbol (exempt, ignored)
		insertPkg(t, fds, "m.com", "v1.0.0", "p", `package p
func Break1() {}
func Break2(int) {}
func CallCompat(int) {}
// ExemptSym is an implementation detail.
func ExemptSym(int) {}
var XXX_Proto int
`)
		insertPkg(t, fds, "m.com", "v1.1.0", "p", `package p
func Break2(string) {}
func CallCompat(int, ...string) {}
func ExemptSym(string) {}
var XXX_Proto string
func Added() {}
`)
		// v1.1.0 -> v1.2.0:
		//   Added removed (breaking)
		mod := insertPkg(t, fds, "m.com", "v1.2.0", "p", `package p
func Break2(string) {}
func CallCompat(int, ...string) {}
func ExemptSym(string) {}
var XXX_Proto string
`)
		um := &internal.UnitMeta{Path: "m.com/p", Name: "p", ModuleInfo: mod.ModuleInfo}
		got, err := computeBreakingReleases(ctx, fds, um, defaultBC, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got != (breakingReleases{breaking: 2, releases: 2}) {
			t.Errorf("got %+v, want %+v", got, breakingReleases{breaking: 2, releases: 2})
		}

		// Verify end-to-end eval via Fetch (also exercising currentDocPkg reuse).
		// Both releases break => score 1.
		gotEvals, _, err := Fetch(ctx, fds, um)
		if err != nil {
			t.Fatal(err)
		}
		gotEval := findEval(t, gotEvals, BreakingReleases)
		wantEval := Eval{Type: BreakingReleases, Score: 1, Value: "2 of 2"}
		if diff := cmp.Diff(wantEval, gotEval); diff != "" {
			t.Errorf("breaking eval mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("currentDocPkg is used for the current version", func(t *testing.T) {
		fds := fakedatasource.New()
		insertPkg(t, fds, "m.com", "v1.0.0", "p", "package p\nfunc A() {}\n")
		// The stored documentation for v1.1.0 is compatible with v1.0.0, but
		// the documentation passed as currentDocPkg is not.
		mod := insertPkg(t, fds, "m.com", "v1.1.0", "p", "package p\nfunc A() {}\n")
		um := &internal.UnitMeta{Path: "m.com/p", Name: "p", ModuleInfo: mod.ModuleInfo}
		current := parseTestPackage(t, map[string]string{"p.go": "package p\n"})
		got, err := computeBreakingReleases(ctx, fds, um, defaultBC, current)
		if err != nil {
			t.Fatal(err)
		}
		if got != (breakingReleases{breaking: 1, releases: 1}) {
			t.Errorf("got %+v, want %+v", got, breakingReleases{breaking: 1, releases: 1})
		}
	})

	t.Run("main package in earlier version", func(t *testing.T) {
		fds := fakedatasource.New()
		// v1.0.0 was a command. Its test file, which isMainPackage must skip,
		// is in a different package.
		fds.MustInsertModule(t, newPkgModule(t, "m.com", "v1.0.0", "p", map[string]string{
			"main.go":      "package main\nfunc main() {}\n",
			"main_test.go": "package main_test\n",
		}))
		insertPkg(t, fds, "m.com", "v1.1.0", "p", "package p\nfunc A() {}\n")
		mod := insertPkg(t, fds, "m.com", "v1.2.0", "p", "package p\n")
		um := &internal.UnitMeta{Path: "m.com/p", Name: "p", ModuleInfo: mod.ModuleInfo}
		got, err := computeBreakingReleases(ctx, fds, um, defaultBC, nil)
		if err != nil {
			t.Fatal(err)
		}
		// v1.0.0 -> v1.1.0 is not compared; v1.1.0 -> v1.2.0 removes A.
		if got != (breakingReleases{breaking: 1, releases: 1}) {
			t.Errorf("got %+v, want %+v", got, breakingReleases{breaking: 1, releases: 1})
		}
	})

	t.Run("undecodable documentation is skipped", func(t *testing.T) {
		fds := fakedatasource.New()
		insertPkg(t, fds, "m.com", "v1.0.0", "p", "package p\nfunc A() {}\n")
		garbage := newPkgModule(t, "m.com", "v1.1.0", "p", map[string]string{"p.go": "package p\n"})
		for _, u := range garbage.Units {
			if u.Path == "m.com/p" {
				u.Documentation[0].Source = []byte("not an encoded package")
			}
		}
		fds.MustInsertModule(t, garbage)
		mod := insertPkg(t, fds, "m.com", "v1.2.0", "p", "package p\n")
		um := &internal.UnitMeta{Path: "m.com/p", Name: "p", ModuleInfo: mod.ModuleInfo}
		got, err := computeBreakingReleases(ctx, fds, um, defaultBC, nil)
		if err != nil {
			t.Fatal(err)
		}
		// v1.1.0 is treated like a version without documentation, so
		// neither transition around it is compared.
		if got != (breakingReleases{breaking: 0, releases: 0}) {
			t.Errorf("got %+v, want %+v", got, breakingReleases{breaking: 0, releases: 0})
		}
	})

	t.Run("datasource error is unavailable", func(t *testing.T) {
		fds := fakedatasource.New()
		insertPkg(t, fds, "m.com", "v1.0.0", "p", "package p\nfunc A() {}\n")
		mod := insertPkg(t, fds, "m.com", "v1.1.0", "p", "package p\n")
		um := &internal.UnitMeta{Path: "m.com/p", Name: "p", ModuleInfo: mod.ModuleInfo}
		ds := failingUnitDataSource{DataSource: fds, version: "v1.0.0"}
		if _, err := computeBreakingReleases(ctx, ds, um, defaultBC, nil); err == nil {
			t.Error("computeBreakingReleases succeeded, want error")
		}
		// Fetch degrades the eval instead of failing.
		gotEvals, _, err := Fetch(ctx, ds, um)
		if err != nil {
			t.Fatal(err)
		}
		gotEval := findEval(t, gotEvals, BreakingReleases)
		wantEval := Eval{Type: BreakingReleases, Score: 0, Value: "unavailable"}
		if diff := cmp.Diff(wantEval, gotEval); diff != "" {
			t.Errorf("breaking eval mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("exempt package", func(t *testing.T) {
		fds := fakedatasource.New()
		insertPkg(t, fds, "m.com", "v1.0.0", "p", "// Package p is experimental.\npackage p\nfunc Gone() {}\n")
		mod := insertPkg(t, fds, "m.com", "v1.1.0", "p", "// Package p is experimental.\npackage p\n")
		um := &internal.UnitMeta{Path: "m.com/p", Name: "p", ModuleInfo: mod.ModuleInfo}
		got, err := computeBreakingReleases(ctx, fds, um, defaultBC, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got != (breakingReleases{exempt: true}) {
			t.Errorf("got %+v, want %+v", got, breakingReleases{exempt: true})
		}
	})

	t.Run("exemption of earlier version ignored", func(t *testing.T) {
		fds := fakedatasource.New()
		modOld := insertPkg(t, fds, "m.com", "v1.0.0", "p", "// Package p is experimental.\npackage p\nfunc Gone() {}\n")
		modLatest := insertPkg(t, fds, "m.com", "v1.1.0", "p", "package p\n")
		// Viewing either the latest version or the older exempt version checks
		// exemption against the latest breakable version (v1.1.0).
		for _, mod := range []*internal.Module{modLatest, modOld} {
			um := &internal.UnitMeta{Path: "m.com/p", Name: "p", ModuleInfo: mod.ModuleInfo}
			got, err := computeBreakingReleases(ctx, fds, um, defaultBC, nil)
			if err != nil {
				t.Fatal(err)
			}
			// The old version's package is exempt, so its removed symbol is not a
			// breaking change, but the package is scored normally because v1.1.0
			// is not exempt.
			if got != (breakingReleases{breaking: 0, releases: 1}) {
				t.Errorf("um.Version=%s: got %+v, want %+v", mod.Version, got, breakingReleases{breaking: 0, releases: 1})
			}
		}
	})

	t.Run("exemption checked on latest version when viewing older version", func(t *testing.T) {
		fds := fakedatasource.New()
		modOld := insertPkg(t, fds, "m.com", "v1.0.0", "p", "package p\nfunc Gone() {}\n")
		insertPkg(t, fds, "m.com", "v1.1.0", "p", "// Package p is experimental.\npackage p\n")
		um := &internal.UnitMeta{Path: "m.com/p", Name: "p", ModuleInfo: modOld.ModuleInfo}
		got, err := computeBreakingReleases(ctx, fds, um, defaultBC, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got != (breakingReleases{exempt: true}) {
			t.Errorf("got %+v, want %+v", got, breakingReleases{exempt: true})
		}
	})

	t.Run("private path exempt", func(t *testing.T) {
		fds := fakedatasource.New()
		insertPkg(t, fds, "m.com", "v1.0.0", "private/p", "package p\nfunc Gone() {}\n")
		mod := insertPkg(t, fds, "m.com", "v1.1.0", "private/p", "package p\n")
		um := &internal.UnitMeta{Path: "m.com/private/p", Name: "p", ModuleInfo: mod.ModuleInfo}
		got, err := computeBreakingReleases(ctx, fds, um, defaultBC, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got != (breakingReleases{exempt: true}) {
			t.Errorf("got %+v, want %+v", got, breakingReleases{exempt: true})
		}
	})

	t.Run("no comparable versions takes precedence over exempt and unavailable", func(t *testing.T) {
		fds := fakedatasource.New()
		// The module has not adopted go.mod, so the +incompatible version is
		// live, but there is no same-major pair to compare.
		insertPkgNoGoMod(t, fds, "m.com", "v1.0.0", "p", "package p\nfunc Gone() {}\n")
		mod := insertPkgNoGoMod(t, fds, "m.com", "v2.0.0+incompatible", "p", "// Package p is experimental.\npackage p\n")
		um := &internal.UnitMeta{Path: "m.com/p", Name: "p", ModuleInfo: mod.ModuleInfo}
		// The latest version is exempt, and loading it fails. Neither matters,
		// because no version is loaded when there is nothing to compare.
		for _, ds := range []internal.DataSource{
			fds,
			failingUnitDataSource{DataSource: fds, version: "v2.0.0+incompatible"},
		} {
			got, err := computeBreakingReleases(ctx, ds, um, defaultBC, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got != (breakingReleases{}) {
				t.Errorf("%T: got %+v, want %+v", ds, got, breakingReleases{})
			}
		}
	})

	t.Run("internalize not treated as internal", func(t *testing.T) {
		fds := fakedatasource.New()
		insertPkg(t, fds, "m.com", "v1.0.0", "internalize", "package internalize\nfunc Gone() {}\n")
		mod := insertPkg(t, fds, "m.com", "v1.1.0", "internalize", "package internalize\n")
		um := &internal.UnitMeta{Path: "m.com/internalize", Name: "internalize", ModuleInfo: mod.ModuleInfo}
		got, err := computeBreakingReleases(ctx, fds, um, defaultBC, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got != (breakingReleases{breaking: 1, releases: 1}) {
			t.Errorf("got %+v, want %+v", got, breakingReleases{breaking: 1, releases: 1})
		}
	})

	t.Run("ignores different major version module", func(t *testing.T) {
		fds := fakedatasource.New()
		modV1 := insertPkg(t, fds, "m.com", "v1.0.0", "p", "package p\nfunc Keep() {}\n")
		insertPkg(t, fds, "m.com/v2", "v2.0.0", "p", "package p\nfunc OnlyV2() {}\n")
		um := &internal.UnitMeta{Path: "m.com/p", Name: "p", ModuleInfo: modV1.ModuleInfo}
		got, err := computeBreakingReleases(ctx, fds, um, defaultBC, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got != (breakingReleases{breaking: 0, releases: 0}) {
			t.Errorf("got %+v, want %+v", got, breakingReleases{breaking: 0, releases: 0})
		}
	})

	t.Run("skips cross-major incompatible transition", func(t *testing.T) {
		fds := fakedatasource.New()
		insertPkg(t, fds, "m.com", "v1.0.0", "p", "package p\nfunc A() {}\n")
		mod := insertPkg(t, fds, "m.com", "v2.0.0+incompatible", "p", "package p\n")
		um := &internal.UnitMeta{Path: "m.com/p", Name: "p", ModuleInfo: mod.ModuleInfo}
		got, err := computeBreakingReleases(ctx, fds, um, defaultBC, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got != (breakingReleases{breaking: 0, releases: 0}) {
			t.Errorf("got %+v, want %+v", got, breakingReleases{breaking: 0, releases: 0})
		}
	})

	t.Run("compares incompatible versions within same major", func(t *testing.T) {
		fds := fakedatasource.New()
		// The module has not adopted go.mod, so the +incompatible versions
		// are live.
		insertPkgNoGoMod(t, fds, "m.com", "v1.0.0", "p", "package p\nfunc V1A() {}\n")
		insertPkgNoGoMod(t, fds, "m.com", "v1.1.0", "p", "package p\nfunc V1B() {}\n")
		insertPkgNoGoMod(t, fds, "m.com", "v2.0.0+incompatible", "p", "package p\nfunc V2A() {}\n")
		insertPkgNoGoMod(t, fds, "m.com", "v2.1.0+incompatible", "p", "package p\nfunc V2B() {}\n")
		mod := insertPkgNoGoMod(t, fds, "m.com", "v3.0.0+incompatible", "p", "package p\n")
		um := &internal.UnitMeta{Path: "m.com/p", Name: "p", ModuleInfo: mod.ModuleInfo}
		got, err := computeBreakingReleases(ctx, fds, um, defaultBC, nil)
		if err != nil {
			t.Fatal(err)
		}
		// Compares v1.0.0->v1.1.0 (V1A removed) and v2.0.0+incompatible->v2.1.0+incompatible (V2A removed).
		// Skips v1.1.0->v2.0.0+incompatible and v2.1.0+incompatible->v3.0.0+incompatible.
		if got != (breakingReleases{breaking: 2, releases: 2}) {
			t.Errorf("got %+v, want %+v", got, breakingReleases{breaking: 2, releases: 2})
		}
	})

	t.Run("ignores incompatible versions after go.mod adoption", func(t *testing.T) {
		fds := fakedatasource.New()
		// Pre-module tags, indexed as +incompatible and never retracted.
		insertPkgNoGoMod(t, fds, "m.com", "v2.0.0+incompatible", "p", "package p\nfunc V2A() {}\n")
		insertPkgNoGoMod(t, fds, "m.com", "v2.1.0+incompatible", "p", "package p\n")
		// The module then adopted go.mod at v1, so the +incompatible versions
		// are superseded even though they sort later.
		insertPkg(t, fds, "m.com", "v1.0.0", "p", "package p\nfunc Keep() {}\n")
		mod := insertPkg(t, fds, "m.com", "v1.1.0", "p", "package p\nfunc Keep() {}\n")
		um := &internal.UnitMeta{Path: "m.com/p", Name: "p", ModuleInfo: mod.ModuleInfo}
		got, err := computeBreakingReleases(ctx, fds, um, defaultBC, nil)
		if err != nil {
			t.Fatal(err)
		}
		// Only v1.0.0 -> v1.1.0 is compared; the breaking v2 transition is ignored.
		if got != (breakingReleases{breaking: 0, releases: 1}) {
			t.Errorf("got %+v, want %+v", got, breakingReleases{breaking: 0, releases: 1})
		}
	})

	t.Run("ignores all retracted v1 and incompatible versions", func(t *testing.T) {
		fds := fakedatasource.New()
		modV0 := insertPkg(t, fds, "m.com", "v0.37.2", "p", "package p\nfunc Live() {}\n")
		insertRetractedPkg(t, fds, "m.com", "v1.4.0", "p", "package p\nfunc A() {}\n")
		insertRetractedPkg(t, fds, "m.com", "v1.5.0", "p", "package p\n")
		insertRetractedPkg(t, fds, "m.com", "v2.0.0+incompatible", "p", "package p\nfunc B() {}\n")
		insertRetractedPkg(t, fds, "m.com", "v2.1.0+incompatible", "p", "package p\n")
		um := &internal.UnitMeta{Path: "m.com/p", Name: "p", ModuleInfo: modV0.ModuleInfo}
		got, err := computeBreakingReleases(ctx, fds, um, defaultBC, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got != (breakingReleases{breaking: 0, releases: 0}) {
			t.Errorf("got %+v, want %+v", got, breakingReleases{breaking: 0, releases: 0})
		}
	})

	t.Run("skips retracted middle version", func(t *testing.T) {
		fds := fakedatasource.New()
		insertPkg(t, fds, "m.com", "v1.0.0", "p", "package p\nfunc Keep() {}\n")
		insertRetractedPkg(t, fds, "m.com", "v1.1.0", "p", "package p\n")
		mod := insertPkg(t, fds, "m.com", "v1.2.0", "p", "package p\nfunc Keep() {}\n")
		um := &internal.UnitMeta{Path: "m.com/p", Name: "p", ModuleInfo: mod.ModuleInfo}
		got, err := computeBreakingReleases(ctx, fds, um, defaultBC, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got != (breakingReleases{breaking: 0, releases: 1}) {
			t.Errorf("got %+v, want %+v", got, breakingReleases{breaking: 0, releases: 1})
		}
	})

	t.Run("limits to last 11 breakable versions", func(t *testing.T) {
		fds := fakedatasource.New()
		var latest *internal.Module
		// 12 versions: v1.0.0 .. v1.11.0.
		// Each version defines only F<i>, replacing F<i-1>, so every release
		// breaks. Without the limit there would be 11 releases compared.
		for i := range 12 {
			ver := fmt.Sprintf("v1.%d.0", i)
			src := fmt.Sprintf("package p\nfunc F%d() {}\n", i)
			latest = insertPkg(t, fds, "m.com", ver, "p", src)
		}
		um := &internal.UnitMeta{Path: "m.com/p", Name: "p", ModuleInfo: latest.ModuleInfo}
		got, err := computeBreakingReleases(ctx, fds, um, defaultBC, nil)
		if err != nil {
			t.Fatal(err)
		}
		// Last 11 versions are v1.1.0 .. v1.11.0 (10 pairs, each breaking).
		if got != (breakingReleases{breaking: 10, releases: 10}) {
			t.Errorf("got %+v, want %+v", got, breakingReleases{breaking: 10, releases: 10})
		}
	})

	t.Run("missing documentation in middle version", func(t *testing.T) {
		fds := fakedatasource.New()
		insertPkg(t, fds, "m.com", "v1.0.0", "p", "package p\nfunc A() {}\n")
		noDoc := sample.Module("m.com", "v1.1.0", "p")
		for _, u := range noDoc.Units {
			if u.Path == "m.com/p" {
				u.Documentation = nil
			}
		}
		fds.MustInsertModule(t, noDoc)
		mod := insertPkg(t, fds, "m.com", "v1.2.0", "p", "package p\n")
		um := &internal.UnitMeta{Path: "m.com/p", Name: "p", ModuleInfo: mod.ModuleInfo}
		got, err := computeBreakingReleases(ctx, fds, um, defaultBC, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got != (breakingReleases{breaking: 0, releases: 0}) {
			t.Errorf("got %+v, want %+v", got, breakingReleases{breaking: 0, releases: 0})
		}
	})
}

func TestEvalDocCoverage(t *testing.T) {
	testCases := []struct {
		name    string
		summary docSummary
		want    Eval
	}{
		{
			name:    "no comments at all",
			summary: docSummary{packageHasDoc: false, numExportedSymbols: 10, numHaveDoc: 0},
			want:    Eval{Type: DocCoverage, Score: 0, Value: "no comments"},
		},
		{
			name:    "raw score non-zero but rounds to 0%",
			summary: docSummary{packageHasDoc: false, numExportedSymbols: 1000, numHaveDoc: 1},
			want:    Eval{Type: DocCoverage, Score: 1, Value: "0.1%"},
		},
		{
			name:    "raw score non-zero rounds to 1%",
			summary: docSummary{packageHasDoc: false, numExportedSymbols: 180, numHaveDoc: 2},
			want:    Eval{Type: DocCoverage, Score: 1, Value: "1%"},
		},
		{
			name:    "package doc only, no exported symbols documented",
			summary: docSummary{packageHasDoc: true, numExportedSymbols: 9, numHaveDoc: 0},
			want:    Eval{Type: DocCoverage, Score: 1, Value: "10%"},
		},
		{
			name:    "raw score 20.0%",
			summary: docSummary{packageHasDoc: true, numExportedSymbols: 90, numHaveDoc: 10},
			want:    Eval{Type: DocCoverage, Score: 1, Value: "20%"},
		},
		{
			name:    "raw score 40.0%",
			summary: docSummary{packageHasDoc: true, numExportedSymbols: 30, numHaveDoc: 10},
			want:    Eval{Type: DocCoverage, Score: 2, Value: "40%"},
		},
		{
			name:    "raw score 60.0%",
			summary: docSummary{packageHasDoc: true, numExportedSymbols: 18, numHaveDoc: 10},
			want:    Eval{Type: DocCoverage, Score: 3, Value: "60%"},
		},
		{
			name:    "raw score 60.1%",
			summary: docSummary{packageHasDoc: true, numExportedSymbols: 900, numHaveDoc: 501},
			want:    Eval{Type: DocCoverage, Score: 3, Value: "60%"},
		},
		{
			name:    "raw score 80.0%",
			summary: docSummary{packageHasDoc: true, numExportedSymbols: 9, numHaveDoc: 7},
			want:    Eval{Type: DocCoverage, Score: 4, Value: "80%"},
		},
		{
			name:    "100.0% coverage",
			summary: docSummary{packageHasDoc: true, numExportedSymbols: 5, numHaveDoc: 5},
			want:    Eval{Type: DocCoverage, Score: 5, Value: "100%"},
		},
		{
			name:    "no exported symbols, with package doc",
			summary: docSummary{packageHasDoc: true, numExportedSymbols: 0, numHaveDoc: 0},
			want:    Eval{Type: DocCoverage, Score: 5, Value: "100%"},
		},
		{
			name:    "no exported symbols, without package doc",
			summary: docSummary{packageHasDoc: false, numExportedSymbols: 0, numHaveDoc: 0},
			want:    Eval{Type: DocCoverage, Score: 0, Value: "no comments"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := evalDocCoverage(tc.summary)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("evalDocCoverage(%+v) mismatch (-want +got):\n%s", tc.summary, diff)
			}
		})
	}
}

func TestAgeString(t *testing.T) {
	testCases := []struct {
		d    time.Duration
		want string
	}{
		{0, "less than a day"},
		{12 * time.Hour, "less than a day"},
		{23*time.Hour + 59*time.Minute, "less than a day"},
		{day, "1 day"},
		{2 * day, "2 days"},
		{23 * day, "23 days"},
		{30 * day, "30 days"},
		{31 * day, "1 month"},
		{31*day + 1*day, "1 month, 1 day"},
		{31*day + 5*day, "1 month, 5 days"},
		{2 * month, "2 months"},
		{2*month + 1*day, "2 months, 1 day"},
		{2*month + 3*day, "2 months, 3 days"},
		{11*month + 23*day, "11 months, 23 days"},
		{year, "1 year"},
		{year + 1*day, "1 year"}, // 1 day is 0 months remainder
		{year + 1*month, "1 year, 1 month"},
		{year + 2*month + 5*day, "1 year, 2 months"},
		{2 * year, "2 years"},
		{2*year + 5*month, "2 years, 5 months"},
		{2*year + 1*month + 30*day, "2 years, 1 month"},
	}

	for _, tc := range testCases {
		t.Run(tc.want, func(t *testing.T) {
			got := ageString(tc.d)
			if got != tc.want {
				t.Errorf("ageString(%v) = %q, want %q", tc.d, got, tc.want)
			}
		})
	}
}

func TestSummarizeDocumentation(t *testing.T) {
	testCases := []struct {
		name string
		// The files of the package. If nil, read the txtar from testdata whose name
		// is the test case name, replacing spaces with underscores.
		files map[string]string
		want  docSummary
	}{
		{
			name:  "empty",
			files: map[string]string{},
			want:  docSummary{},
		},
		{
			name: "only test files ignored",
			files: map[string]string{
				"foo_test.go": `package foo
// TestSomething tests something.
func TestSomething(t *testing.T) {}`,
			},
			want: docSummary{},
		},
		{
			name: "main package ignored",
			files: map[string]string{
				"main.go": `package main
// Package main is executable.
func main() {}`,
			},
			want: docSummary{},
		},
		{
			name: "package does not have doc",
			files: map[string]string{
				"doc.go": `package mypkg`,
			},
			want: docSummary{
				packageHasDoc: false,
			},
		},
		{
			name:  "mixed doc and undoc",
			files: nil,
			want: docSummary{
				packageHasDoc:      true,
				numExportedSymbols: 8,
				numHaveDoc:         3,
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			files := tc.files
			if files == nil {
				files = readTxtar(t, strings.ReplaceAll(tc.name, " ", "_"))
			}
			pkg := parseTestPackage(t, files)
			got := summarizeDocumentation(pkg)
			if diff := cmp.Diff(tc.want, got, cmp.AllowUnexported(docSummary{})); diff != "" {
				t.Errorf("summarizeDocumentation() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestCollectSymbols(t *testing.T) {
	testCases := []struct {
		name string          // txtar filename
		want map[string]bool // exported symbol name -> has doc
	}{
		{
			name: "exported and unexported",
			want: map[string]bool{
				"ExportedFunc":       true,
				"ExportedType":       true,
				"ExportedMethod":     true,
				"UndocumentedMethod": false,
				"ExportedConst":      true,
				"UndocumentedConst":  false,
				"SingleGroupedType":  true,
				"ExportedVar":        true,
				"UndocumentedVar":    true,
				"NoDocVar":           false,
			},
		},
		{
			name: "mixed doc and undoc",
			want: map[string]bool{
				"ExportedWithDoc":    true,
				"ExportedNoDoc":      false,
				"ExportedType":       true,
				"UndocumentedMethod": false,
				"Config":             false,
				"DefaultTimeout":     false,
				"Helper":             true,
				"Less":               false,
			},
		},
		{
			name: "const and var groups",
			want: map[string]bool{
				"U1":  false,
				"U2":  false,
				"D1":  true,
				"D2":  true,
				"Vu1": false,
				"Vu2": false,
				"Vd1": true,
				"Vd2": true,
				"Vs1": true,
				"Vs2": true,
				"Vs3": true,
			},
		},
		{
			name: "collect interface methods",
			want: map[string]bool{
				"TopLevelFunc":      true,
				"TopLevelVar":       true,
				"EmptyInterface":    true,
				"ExportedInterface": true,
				"MyConcreteType":    true,
				"NoDocMethod":       true,
				"NoDocMethod2":      false,
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			pkg := parseTestPackage(t, readTxtar(t, strings.ReplaceAll(tc.name, " ", "_")))
			var files []*ast.File
			for _, f := range pkg.Files {
				files = append(files, f.AST)
			}

			got := make(map[string]bool)
			CollectSymbols(files, func(id *ast.Ident, has bool) {
				if id == nil {
					t.Errorf("CollectSymbols passed nil id")
				} else {
					got[id.Name] = has
				}
			})
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("CollectSymbols() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestCollectSymbolsDeprecatedPackage(t *testing.T) {
	testCases := []struct {
		name string
		src  string
		want map[string]bool
	}{
		{
			name: "deprecated package",
			src: `// Deprecated: use another package.
package foo

// Foo does something.
func Foo() {}
`,
			want: map[string]bool{},
		},
		{
			name: "deprecated not at start of paragraph",
			src: `// Package foo is active.
// Deprecated: this is not a new paragraph.
package foo

// Foo does something.
func Foo() {}
`,
			want: map[string]bool{"Foo": true},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "foo.go", tc.src, parser.ParseComments)
			if err != nil {
				t.Fatalf("parser.ParseFile: %v", err)
			}

			got := make(map[string]bool)
			CollectSymbols([]*ast.File{f}, func(id *ast.Ident, has bool) {
				got[id.Name] = has
			})

			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("CollectSymbols() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestSigString(t *testing.T) {
	testCases := []struct {
		src  string
		want string
	}{
		{"package p; func Foo(int, int) bool", "(int, int) bool"},
		{"package p; func Foo(x, y int) (z bool)", "(int, int) bool"},
		{"package p; func Foo()", "()"},
		{"package p; func Foo(a string, b, c int, d ...byte) (error, int)", "(string, int, int, ...byte) (error, int)"},
		{"package p; func Foo() (x, y int)", "() (int, int)"},
		{"package p; func Foo() (bool)", "() bool"},
	}
	for _, tc := range testCases {
		t.Run(tc.src, func(t *testing.T) {
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "p.go", tc.src, 0)
			if err != nil {
				t.Fatalf("parser.ParseFile(%q): %v", tc.src, err)
			}
			fd := f.Decls[0].(*ast.FuncDecl)
			got := sigString(fd.Type)
			if got != tc.want {
				t.Errorf("sigString(%q) = %q, want %q", tc.src, got, tc.want)
			}
		})
	}
}

func TestRecvTypeName(t *testing.T) {
	testCases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "value receiver",
			src:  "package p; func (t MyType) M() {}",
			want: "MyType",
		},
		{
			name: "pointer receiver",
			src:  "package p; func (t *MyType) M() {}",
			want: "MyType",
		},
		{
			name: "generic value receiver with single type parameter",
			src:  "package p; func (t MyType[P]) M() {}",
			want: "MyType",
		},
		{
			name: "generic pointer receiver with single type parameter",
			src:  "package p; func (t *MyType[P]) M() {}",
			want: "MyType",
		},
		{
			name: "generic value receiver with multiple type parameters",
			src:  "package p; func (t MyType[P1, P2]) M() {}",
			want: "MyType",
		},
		{
			name: "generic pointer receiver with multiple type parameters",
			src:  "package p; func (t *MyType[P1, P2]) M() {}",
			want: "MyType",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "p.go", tc.src, 0)
			if err != nil {
				t.Fatalf("parser.ParseFile: %v", err)
			}
			decl := f.Decls[0].(*ast.FuncDecl)
			got := recvTypeName(decl.Recv)
			if got != tc.want {
				t.Errorf("recvTypeName(%s) = %q, want %q", tc.src, got, tc.want)
			}
		})
	}
}

func TestCollectInterfaceMethods(t *testing.T) {
	pkg := parseTestPackage(t, readTxtar(t, "collect_interface_methods"))
	var files []*ast.File
	for _, f := range pkg.Files {
		files = append(files, f.AST)
	}

	got := collectInterfaceMethods(files)
	want := map[interfaceMethod]bool{
		{"DocumentedMethod", "(int) string"}:           true,
		{"UndocumentedMethod", "() error"}:             true,
		{"MethodInUnexportedInterface2", "(int) bool"}: true,
	}

	if diff := cmp.Diff(want, got, cmp.AllowUnexported(interfaceMethod{})); diff != "" {
		t.Errorf("collectInterfaceMethods() mismatch (-want +got):\n%s", diff)
	}
}

// readTxtar reads a txtar file into a map from internal txtar filename to contents.
// It assumes the file lives in testdata and has a ".txtar" extension.
func readTxtar(t *testing.T, txtarName string) map[string]string {
	filename := filepath.Join("testdata", txtarName+".txtar")
	data, err := os.ReadFile(filename)
	if err != nil {
		t.Fatalf("os.ReadFile(%q): %v", filename, err)
	}
	archive := txtar.Parse(data)
	files := make(map[string]string)
	for _, f := range archive.Files {
		files[f.Name] = string(f.Data)
	}
	return files
}

// failingUnitDataSource is a DataSource whose GetUnit fails for one version.
type failingUnitDataSource struct {
	internal.DataSource
	version string
}

func (ds failingUnitDataSource) GetUnit(ctx context.Context, um *internal.UnitMeta, fields internal.FieldSet, bc internal.BuildContext) (*internal.Unit, error) {
	if um.Version == ds.version {
		return nil, errors.New("datasource failure")
	}
	return ds.DataSource.GetUnit(ctx, um, fields, bc)
}

// parseTestPackage creates a godoc.Package with the given files. It removes the
// bodies of functions, encodes and then decodes the package, to simulate what the
// frontend actually observes. It returns the decoded package.
func parseTestPackage(t *testing.T, files map[string]string) *godoc.Package {
	if len(files) == 0 {
		return nil
	}
	t.Helper()
	fset := token.NewFileSet()
	docPkg := godoc.NewPackage(fset, nil)
	for name, src := range files {
		f, err := parser.ParseFile(fset, name, src, parser.ParseComments)
		if err != nil {
			t.Fatalf("parser.ParseFile(%q): %v", name, err)
		}
		docPkg.AddFile(f, true)
	}
	bytes, err := docPkg.Encode(context.Background())
	if err != nil {
		t.Fatalf("docPkg.Encode: %v", err)
	}
	decodedPkg, err := godoc.DecodePackage(bytes)
	if err != nil {
		t.Fatalf("godoc.DecodePackage: %v", err)
	}
	return decodedPkg
}

func findEval(t *testing.T, evals []Eval, typ *Type) Eval {
	t.Helper()
	for _, e := range evals {
		if e.Type == typ {
			return e
		}
	}
	t.Fatalf("eval %q not found in %+v", typ.Label, evals)
	return Eval{}
}
