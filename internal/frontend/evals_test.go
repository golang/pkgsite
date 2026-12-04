// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package frontend

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/safehtml/template"
	"golang.org/x/pkgsite/internal"
	"golang.org/x/pkgsite/internal/evals"
	"golang.org/x/pkgsite/internal/frontend/templates"
	"golang.org/x/pkgsite/internal/licenses"
	"golang.org/x/pkgsite/internal/testing/fakedatasource"
	"golang.org/x/pkgsite/internal/testing/sample"
	"golang.org/x/pkgsite/static"
)

func TestFetchEvalsDetails(t *testing.T) {
	ctx := t.Context()
	mitLicense := &licenses.License{
		Metadata: &licenses.Metadata{Types: []string{"MIT"}, FilePath: "LICENSE"},
		Contents: []byte("MIT License"),
	}
	um := &internal.UnitMeta{
		Path: sample.ModulePath + "/" + sample.Suffix,
		Name: sample.Suffix,
	}
	newDataSource := func(t *testing.T) *fakedatasource.FakeDataSource {
		fds := fakedatasource.New()
		mod := sample.Module(sample.ModulePath, "v1.2.3", sample.Suffix)
		mod.IsRedistributable = true
		mod.Licenses = []*licenses.License{mitLicense}
		for _, u := range mod.Units {
			u.IsRedistributable = true
			u.LicenseContents = []*licenses.License{mitLicense}
		}
		fds.MustInsertModule(t, mod)
		um.ModuleInfo = mod.ModuleInfo
		return fds
	}
	wantEvals := func(downloadRank evals.Eval) []evals.Eval {
		return []evals.Eval{
			{Type: evals.License, Score: 2, Value: "redistributable license"},
			{Type: evals.ModuleVersion, Score: 2, Value: "tagged, stable"},
			{Type: evals.DocCoverage, Score: 1, Value: "10%"},
			{Type: evals.ImporterRank, Score: 0, Value: "no importers"},
			{Type: evals.BreakingReleases, Score: 0, Value: "too few versions"},
			downloadRank,
		}
	}

	t.Run("no downloads", func(t *testing.T) {
		got, err := fetchEvalsDetails(ctx, newDataSource(t), um)
		if err != nil {
			t.Fatalf("fetchEvalsDetails() error = %v", err)
		}
		want := wantEvals(evals.Eval{Type: evals.DownloadRank, Score: 0, Value: "unknown"})
		if diff := cmp.Diff(want, got.Evals); diff != "" {
			t.Errorf("fetchEvalsDetails() mismatch (-want +got):\n%s", diff)
		}
		if got.Downloads30d != 0 || got.WeeklyDownloads != nil || got.DownloadsChart != nil {
			t.Errorf("got downloads (%d, %v, %+v), want none", got.Downloads30d, got.WeeklyDownloads, got.DownloadsChart)
		}
	})

	t.Run("downloads", func(t *testing.T) {
		fds := newDataSource(t)
		downloads := &internal.ModuleDownloads{
			Downloads30d: 12345,
			Rank:         15,
			Weekly: []internal.WeeklyDownloads{
				{WeekStart: time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC), Downloads: 3000},
				{WeekStart: time.Date(2026, 10, 19, 0, 0, 0, 0, time.UTC), Downloads: 4500},
			},
		}
		fds.SetModuleDownloads(sample.ModulePath, downloads)
		got, err := fetchEvalsDetails(ctx, fds, um)
		if err != nil {
			t.Fatalf("fetchEvalsDetails() error = %v", err)
		}
		want := wantEvals(evals.Eval{Type: evals.DownloadRank, Score: 5, Value: "15"})
		if diff := cmp.Diff(want, got.Evals); diff != "" {
			t.Errorf("fetchEvalsDetails() mismatch (-want +got):\n%s", diff)
		}
		if got.Downloads30d != downloads.Downloads30d {
			t.Errorf("got.Downloads30d = %d, want %d", got.Downloads30d, downloads.Downloads30d)
		}
		if diff := cmp.Diff(downloads.Weekly, got.WeeklyDownloads); diff != "" {
			t.Errorf("WeeklyDownloads mismatch (-want +got):\n%s", diff)
		}
		if got.DownloadsChart == nil || got.DownloadsChart.SVG.String() == "" {
			t.Errorf("expected non-empty DownloadsChart when WeeklyDownloads are present")
		}
	})
}

func TestMakeDownloadsChart(t *testing.T) {
	if got := makeDownloadsChart(nil); got != nil {
		t.Errorf("makeDownloadsChart(nil) = %+v, want nil", got)
	}

	d1 := time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC)
	d2 := time.Date(2026, 10, 19, 0, 0, 0, 0, time.UTC)
	d3 := time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC)

	tests := []struct {
		name      string
		weekly    []internal.WeeklyDownloads
		wantLine  string
		wantArea  string
		wantAria  string
		wantMax   string
		wantStart string
		wantEnd   string
	}{
		{
			name: "single week",
			weekly: []internal.WeeklyDownloads{
				{WeekStart: d1, Downloads: 1200},
			},
			wantLine:  "160.0,6.0",
			wantArea:  "160.0,6.0 160.0,74.0 160.0,74.0",
			wantAria:  "Weekly downloads over the past week, peak 1,200",
			wantMax:   "1,200",
			wantStart: "Oct 12, 2026",
		},
		{
			name: "three weeks",
			weekly: []internal.WeeklyDownloads{
				{WeekStart: d1, Downloads: 0},
				{WeekStart: d2, Downloads: 2000},
				{WeekStart: d3, Downloads: 4000},
			},
			wantLine:  "4.0,74.0 160.0,40.0 316.0,6.0",
			wantArea:  "4.0,74.0 160.0,40.0 316.0,6.0 316.0,74.0 4.0,74.0",
			wantAria:  "Weekly downloads over the past 3 weeks, peak 4,000",
			wantMax:   "4,000",
			wantStart: "Oct 12, 2026",
			wantEnd:   "Oct 26, 2026",
		},
		{
			name: "all zero and negative without dates",
			weekly: []internal.WeeklyDownloads{
				{Downloads: -5},
				{Downloads: 0},
			},
			wantLine: "4.0,74.0 316.0,74.0",
			wantArea: "4.0,74.0 316.0,74.0 316.0,74.0 4.0,74.0",
			wantAria: "Weekly downloads over the past 2 weeks, peak 0",
			wantMax:  "0",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := makeDownloadsChart(tc.weekly)
			if got == nil {
				t.Fatal("got nil, want non-nil downloadsChart")
			}
			if got.AriaLabel != tc.wantAria {
				t.Errorf("AriaLabel = %q, want %q", got.AriaLabel, tc.wantAria)
			}
			if got.MaxLabel != tc.wantMax {
				t.Errorf("MaxLabel = %q, want %q", got.MaxLabel, tc.wantMax)
			}
			if got.StartDate != tc.wantStart {
				t.Errorf("StartDate = %q, want %q", got.StartDate, tc.wantStart)
			}
			if got.EndDate != tc.wantEnd {
				t.Errorf("EndDate = %q, want %q", got.EndDate, tc.wantEnd)
			}
			svg := got.SVG.String()
			wantAreaAttr := `points="` + tc.wantArea + `"`
			if !strings.Contains(svg, wantAreaAttr) {
				t.Errorf("SVG missing area %s:\n%s", wantAreaAttr, svg)
			}
			wantLineAttr := `points="` + tc.wantLine + `"`
			if !strings.Contains(svg, wantLineAttr) {
				t.Errorf("SVG missing line %s:\n%s", wantLineAttr, svg)
			}
		})
	}
}

func TestRenderEvalsTemplate(t *testing.T) {
	tmpls, err := templates.ParsePageTemplates(template.TrustedFSFromEmbed(static.FS))
	if err != nil {
		t.Fatal(err)
	}
	tmpl := tmpls["unit/evals"]

	chart := makeDownloadsChart([]internal.WeeklyDownloads{
		{WeekStart: time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC), Downloads: 3000},
		{WeekStart: time.Date(2026, 10, 19, 0, 0, 0, 0, time.UTC), Downloads: 4500},
	})
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "evals", &evalsDetails{
		DownloadsChart: chart,
	}); err != nil {
		t.Fatal(err)
	}
	html := buf.String()
	for _, want := range []string{
		"Weekly downloads",
		`viewBox="0 0 320 80"`,
		`aria-label="Weekly downloads over the past 2 weeks, peak 4,500"`,
		`points="4.0,28.7 316.0,6.0 316.0,74.0 4.0,74.0"`,
		`points="4.0,28.7 316.0,6.0"`,
		"<span>4,500</span>",
		"<span>0</span>",
		"<span>Oct 12, 2026</span>",
		"<span>Oct 19, 2026</span>",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("rendered HTML missing %q:\n%s", want, html)
		}
	}
	if strings.Contains(html, "ZgotmplZ") {
		t.Errorf("rendered HTML contains ZgotmplZ:\n%s", html)
	}
}
