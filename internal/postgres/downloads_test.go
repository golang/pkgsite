// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package postgres

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/civil"
	"github.com/google/go-cmp/cmp"
	"golang.org/x/pkgsite/internal"
	"golang.org/x/pkgsite/internal/derrors"
	"golang.org/x/pkgsite/internal/testing/sample"
	"golang.org/x/sync/errgroup"
)

func TestUpsertModuleDownloadState(t *testing.T) {
	t.Parallel()
	testDB, release := acquire(t)
	defer release()
	ctx := t.Context()

	date := civil.Date{Year: 2026, Month: 10, Day: 20}

	// Insert initial error state.
	if err := testDB.UpsertModuleDownloadState(ctx, date, 500, "initial failure"); err != nil {
		t.Fatal(err)
	}

	type stateRow struct {
		Date   civil.Date
		Status int
		Error  string
		Tries  int
	}
	readState := func(d civil.Date) stateRow {
		t.Helper()
		var r stateRow
		const q = `SELECT date, status, error, tries FROM module_download_states WHERE date = $1`
		if err := testDB.db.QueryRow(ctx, q, d).Scan(&r.Date, &r.Status, &r.Error, &r.Tries); err != nil {
			t.Fatal(err)
		}
		return r
	}

	got := readState(date)
	want := stateRow{Date: date, Status: 500, Error: "initial failure", Tries: 1}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("mismatch after insert (-want +got):\n%s", diff)
	}

	// Update existing state to 200 OK.
	if err := testDB.UpsertModuleDownloadState(ctx, date, 200, ""); err != nil {
		t.Fatal(err)
	}
	got = readState(date)
	want = stateRow{Date: date, Status: 200, Error: "", Tries: 2}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("mismatch after update (-want +got):\n%s", diff)
	}

	// Reject invalid dates.
	for _, bad := range []civil.Date{{}, {Year: 2026, Month: 2, Day: 30}} {
		if err := testDB.UpsertModuleDownloadState(ctx, bad, 200, ""); !errors.Is(err, derrors.InvalidArgument) {
			t.Errorf("UpsertModuleDownloadState(%v): got %v, want InvalidArgument", bad, err)
		}
	}
}

func TestModuleDownloadTries(t *testing.T) {
	t.Parallel()
	testDB, release := acquire(t)
	defer release()
	ctx := t.Context()

	date := civil.Date{Year: 2026, Month: 10, Day: 20}

	// Missing date returns 0.
	got, err := testDB.ModuleDownloadTries(ctx, date)
	if err != nil {
		t.Fatal(err)
	}
	if got != 0 {
		t.Errorf("missing date: got %d, want 0", got)
	}

	for i := range 3 {
		want := i + 1
		if err := testDB.UpsertModuleDownloadState(ctx, date, 500, "err"); err != nil {
			t.Fatal(err)
		}
		got, err := testDB.ModuleDownloadTries(ctx, date)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("after %d upserts: got %d, want %d", want, got, want)
		}
	}

	// Reject invalid dates.
	for _, bad := range []civil.Date{{}, {Year: 2026, Month: 2, Day: 30}} {
		if _, err := testDB.ModuleDownloadTries(ctx, bad); !errors.Is(err, derrors.InvalidArgument) {
			t.Errorf("ModuleDownloadTries(%v): got %v, want InvalidArgument", bad, err)
		}
	}
}

func TestUpdateableDownloadDates(t *testing.T) {
	t.Parallel()
	testDB, release := acquire(t)
	defer release()
	ctx := t.Context()

	d1 := civil.Date{Year: 2025, Month: 11, Day: 1}
	d2 := civil.Date{Year: 2025, Month: 11, Day: 2}
	d3 := civil.Date{Year: 2025, Month: 11, Day: 3}
	d4 := civil.Date{Year: 2025, Month: 11, Day: 4}
	d5 := civil.Date{Year: 2025, Month: 11, Day: 5}
	d6 := civil.Date{Year: 2025, Month: 11, Day: 6}
	d7 := civil.Date{Year: 2025, Month: 11, Day: 7}
	d8 := civil.Date{Year: 2025, Month: 11, Day: 8}
	d9 := civil.Date{Year: 2025, Month: 11, Day: 9}
	d10 := civil.Date{Year: 2025, Month: 11, Day: 10}
	d11 := civil.Date{Year: 2025, Month: 11, Day: 11}
	today := civil.Date{Year: 2025, Month: 11, Day: 12}

	// Reject invalid date.
	if _, err := testDB.UpdateableDownloadDates(ctx, civil.Date{}); !errors.Is(err, derrors.InvalidArgument) {
		t.Errorf("UpdateableDownloadDates(zero): got %v, want InvalidArgument", err)
	}

	// When today <= MinDownloadDate, no dates are eligible.
	got, err := testDB.UpdateableDownloadDates(ctx, d1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("today == MinDownloadDate: got %v, want empty", got)
	}

	// When the table is empty, dates start at MinDownloadDate (2025-11-01),
	// returned most recent first.
	got, err = testDB.UpdateableDownloadDates(ctx, civil.Date{Year: 2025, Month: 11, Day: 3})
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]civil.Date{d2, d1}, got); diff != "" {
		t.Errorf("empty table mismatch (-want +got):\n%s", diff)
	}

	// d1: missing (before earliest entry) -> should be returned.
	// d2: succeeded (status = 200) -> should not be returned.
	if err := testDB.UpsertModuleDownloadState(ctx, d2, 200, ""); err != nil {
		t.Fatal(err)
	}
	// d3: missing (gap between entries) -> should be returned.
	// d4: failed recently (< 18h ago) -> should not be returned.
	if err := testDB.UpsertModuleDownloadState(ctx, d4, 500, "recent failure"); err != nil {
		t.Fatal(err)
	}
	// d5: failed (status = 500) > 18h ago -> should be returned.
	if err := testDB.UpsertModuleDownloadState(ctx, d5, 500, "old failure"); err != nil {
		t.Fatal(err)
	}
	// d6: missing export (status = 404) > 18h ago -> should be returned.
	if err := testDB.UpsertModuleDownloadState(ctx, d6, 404, "not found"); err != nil {
		t.Fatal(err)
	}
	// d7: succeeded (status = 200) -> should not be returned.
	if err := testDB.UpsertModuleDownloadState(ctx, d7, 200, ""); err != nil {
		t.Fatal(err)
	}
	// d8: missing (gap) -> should be returned.
	// d9: permanently failed (status = 590) > 18h ago -> should not be returned.
	if err := testDB.UpsertModuleDownloadState(ctx, d9, derrors.ToStatus(derrors.PermanentFailure), "permanent failure"); err != nil {
		t.Fatal(err)
	}
	// d10: failed 17h ago (< 18h ago) -> should not be returned.
	if err := testDB.UpsertModuleDownloadState(ctx, d10, 500, "17h old failure"); err != nil {
		t.Fatal(err)
	}
	// d11: missing (after latest entry) -> should be returned.
	const backdate = `
		UPDATE module_download_states
		SET updated_at = CURRENT_TIMESTAMP - make_interval(hours => $2)
		WHERE date = $1
	`
	for _, d := range []civil.Date{d5, d6, d9} {
		if _, err := testDB.db.Exec(ctx, backdate, d, 19); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := testDB.db.Exec(ctx, backdate, d10, 17); err != nil {
		t.Fatal(err)
	}

	got, err = testDB.UpdateableDownloadDates(ctx, today)
	if err != nil {
		t.Fatal(err)
	}
	want := []civil.Date{d11, d8, d6, d5, d3, d1}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("UpdateableDownloadDates mismatch (-want +got):\n%s", diff)
	}
}

func TestLatestDownloadDate(t *testing.T) {
	t.Parallel()
	testDB, release := acquire(t)
	defer release()
	ctx := t.Context()

	if d, ok, err := testDB.LatestDownloadDate(ctx); err != nil || ok {
		t.Fatalf("empty table: got (%v, %v, %v), want (_, false, nil)", d, ok, err)
	}

	d1 := civil.Date{Year: 2026, Month: 10, Day: 19}
	d2 := civil.Date{Year: 2026, Month: 10, Day: 20}
	d3 := civil.Date{Year: 2026, Month: 10, Day: 21}

	if err := testDB.UpsertModuleDownloadState(ctx, d3, 500, "failed"); err != nil {
		t.Fatal(err)
	}
	if d, ok, err := testDB.LatestDownloadDate(ctx); err != nil || ok {
		t.Fatalf("only failures: got (%v, %v, %v), want (_, false, nil)", d, ok, err)
	}

	if err := testDB.UpsertModuleDownloadState(ctx, d1, 200, ""); err != nil {
		t.Fatal(err)
	}
	if err := testDB.UpsertModuleDownloadState(ctx, d2, 200, ""); err != nil {
		t.Fatal(err)
	}
	got, ok, err := testDB.LatestDownloadDate(ctx)
	if err != nil || !ok || got != d2 {
		t.Errorf("got (%v, %v, %v), want (%v, true, nil)", got, ok, err, d2)
	}
}

func TestUpdateModuleDownloads30d(t *testing.T) {
	t.Parallel()
	testDB, release := acquire(t)
	defer release()
	ctx := t.Context()

	latest := civil.Date{Year: 2026, Month: 10, Day: 20}
	inWindow := latest.AddDays(-29)
	beforeWindow := latest.AddDays(-30)

	if err := testDB.UpsertModuleDownloads(ctx, []DownloadInfo{
		{ModulePath: "example.com/a", Date: beforeWindow, Downloads: 1000, UniqueIPs: 100},
		{ModulePath: "example.com/a", Date: inWindow, Downloads: 10, UniqueIPs: 1},
		{ModulePath: "example.com/a", Date: latest, Downloads: 20, UniqueIPs: 2},
		{ModulePath: "example.com/b", Date: beforeWindow, Downloads: 50, UniqueIPs: 5},
	}); err != nil {
		t.Fatal(err)
	}
	if err := testDB.UpsertModuleDownloadState(ctx, latest, 200, ""); err != nil {
		t.Fatal(err)
	}
	if err := testDB.UpdateModuleDownloads30d(ctx); err != nil {
		t.Fatal(err)
	}

	const q = `
		SELECT p.path, v.downloads_30d
		FROM module_downloads_30d v
		JOIN paths p ON p.id = v.module_path_id
	`
	got := map[string]int64{}
	err := testDB.db.RunQuery(ctx, q, func(rows *sql.Rows) error {
		var p string
		var n int64
		if err := rows.Scan(&p, &n); err != nil {
			return err
		}
		got[p] = n
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{"example.com/a": 30}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("module_downloads_30d mismatch (-want +got):\n%s", diff)
	}
}

func TestUpsertModuleDownloads(t *testing.T) {
	t.Parallel()
	testDB, release := acquire(t)
	defer release()
	ctx := t.Context()

	d1 := civil.Date{Year: 2026, Month: 10, Day: 20}
	d2 := civil.Date{Year: 2026, Month: 10, Day: 21}

	initial := []DownloadInfo{
		{ModulePath: "example.com/a", Date: d1, Downloads: 100, UniqueIPs: 10},
		{ModulePath: "example.com/b", Date: d1, Downloads: 50, UniqueIPs: 5},
		{ModulePath: "example.com/a", Date: d2, Downloads: 200, UniqueIPs: 20},
	}
	if err := testDB.UpsertModuleDownloads(ctx, initial); err != nil {
		t.Fatal(err)
	}

	// Upsert again to update example.com/a on d1 and insert example.com/c on d2.
	update := []DownloadInfo{
		{ModulePath: "example.com/a", Date: d1, Downloads: 150, UniqueIPs: 15},
		{ModulePath: "example.com/c", Date: d2, Downloads: 75, UniqueIPs: 8},
	}
	if err := testDB.UpsertModuleDownloads(ctx, update); err != nil {
		t.Fatal(err)
	}

	const q = `
		SELECT p.path, md.date, md.downloads, md.unique_ips
		FROM module_downloads md
		JOIN paths p ON p.id = md.module_path_id
		ORDER BY p.path, md.date
	`
	var got []DownloadInfo
	err := testDB.db.RunQuery(ctx, q, func(rows *sql.Rows) error {
		var info DownloadInfo
		if err := rows.Scan(&info.ModulePath, &info.Date, &info.Downloads, &info.UniqueIPs); err != nil {
			return err
		}
		got = append(got, info)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	want := []DownloadInfo{
		{ModulePath: "example.com/a", Date: d1, Downloads: 150, UniqueIPs: 15},
		{ModulePath: "example.com/a", Date: d2, Downloads: 200, UniqueIPs: 20},
		{ModulePath: "example.com/b", Date: d1, Downloads: 50, UniqueIPs: 5},
		{ModulePath: "example.com/c", Date: d2, Downloads: 75, UniqueIPs: 8},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("UpsertModuleDownloads mismatch (-want +got):\n%s", diff)
	}

	// Reject invalid dates and duplicate (ModulePath, Date) pairs.
	invalid := []DownloadInfo{
		{ModulePath: "example.com/bad", Date: civil.Date{Year: 2026, Month: 2, Day: 30}},
	}
	if err := testDB.UpsertModuleDownloads(ctx, invalid); !errors.Is(err, derrors.InvalidArgument) {
		t.Errorf("UpsertModuleDownloads(invalid date): got %v, want InvalidArgument", err)
	}
	dups := []DownloadInfo{
		{ModulePath: "example.com/dup", Date: d1, Downloads: 1, UniqueIPs: 1},
		{ModulePath: "example.com/dup", Date: d1, Downloads: 2, UniqueIPs: 2},
	}
	if err := testDB.UpsertModuleDownloads(ctx, dups); !errors.Is(err, derrors.InvalidArgument) {
		t.Errorf("UpsertModuleDownloads(duplicate): got %v, want InvalidArgument", err)
	}
}

func TestGetModuleDownloads(t *testing.T) {
	t.Parallel()
	testDB, release := acquire(t)
	defer release()
	ctx := t.Context()

	day1 := civil.Date{Year: 2026, Month: 10, Day: 1}
	day2 := civil.Date{Year: 2026, Month: 10, Day: 2}

	if err := testDB.UpsertModuleDownloads(ctx, []DownloadInfo{
		{ModulePath: "example.com/a", Date: day1, Downloads: 150},
		{ModulePath: "example.com/a2", Date: day1, Downloads: 400},
		{ModulePath: "example.com/b", Date: day1, Downloads: 50},
		{ModulePath: "example.com/a", Date: day2, Downloads: 250},
		{ModulePath: "example.com/b", Date: day2, Downloads: 30},
	}); err != nil {
		t.Fatal(err)
	}
	if err := testDB.UpsertModuleDownloadState(ctx, day1, 200, ""); err != nil {
		t.Fatal(err)
	}
	if err := testDB.UpsertModuleDownloadState(ctx, day2, 200, ""); err != nil {
		t.Fatal(err)
	}
	if err := testDB.UpdateModuleDownloads30d(ctx); err != nil {
		t.Fatal(err)
	}

	// Empty modulePath returns derrors.InvalidArgument.
	if _, err := testDB.GetModuleDownloads(ctx, ""); !errors.Is(err, derrors.InvalidArgument) {
		t.Errorf("GetModuleDownloads(\"\") err = %v, want InvalidArgument", err)
	}

	// Nonexistent module returns derrors.NotFound.
	if _, err := testDB.GetModuleDownloads(ctx, "example.com/nonexistent"); !errors.Is(err, derrors.NotFound) {
		t.Errorf("GetModuleDownloads(nonexistent) err = %v, want NotFound", err)
	}

	// Verify example.com/a (150 + 250 = 400 downloads, tied for rank 1).
	gotA, err := testDB.GetModuleDownloads(ctx, "example.com/a")
	if err != nil {
		t.Fatal(err)
	}
	if gotA.Downloads30d != 400 || gotA.Rank != 1 {
		t.Errorf("gotA = (%d, rank %d), want (400, rank 1)", gotA.Downloads30d, gotA.Rank)
	}
	if len(gotA.Weekly) != downloadHistoryWeeks {
		t.Fatalf("len(gotA.Weekly) = %d, want %d", len(gotA.Weekly), downloadHistoryWeeks)
	}
	wantStart := day2.AddDays(-(downloadHistoryWeeks*7 - 1))
	for i := range downloadHistoryWeeks {
		wantWeekStart := wantStart.AddDays(i * 7).In(time.UTC)
		if !gotA.Weekly[i].WeekStart.Equal(wantWeekStart) || gotA.Weekly[i].WeekStart.Location() != time.UTC {
			t.Errorf("Weekly[%d].WeekStart = %v, want %v", i, gotA.Weekly[i].WeekStart, wantWeekStart)
		}
		wantDL := int64(0)
		if i == downloadHistoryWeeks-1 {
			wantDL = 400
		}
		if gotA.Weekly[i].Downloads != wantDL {
			t.Errorf("Weekly[%d].Downloads = %d, want %d", i, gotA.Weekly[i].Downloads, wantDL)
		}
	}

	// Verify example.com/a2 (400 downloads, tied with example.com/a for rank 1).
	gotA2, err := testDB.GetModuleDownloads(ctx, "example.com/a2")
	if err != nil {
		t.Fatal(err)
	}
	if gotA2.Downloads30d != 400 || gotA2.Rank != 1 {
		t.Errorf("gotA2 = (%d, rank %d), want (400, rank 1)", gotA2.Downloads30d, gotA2.Rank)
	}

	// Verify example.com/b (50 + 30 = 80 downloads, rank 3 after the 2-way tie for rank 1).
	gotB, err := testDB.GetModuleDownloads(ctx, "example.com/b")
	if err != nil {
		t.Fatal(err)
	}
	if gotB.Downloads30d != 80 || gotB.Rank != 3 {
		t.Errorf("gotB = (%d, rank %d), want (80, rank 3)", gotB.Downloads30d, gotB.Rank)
	}

	// Advance 35 days so day1 and day2 fall outside the 30-day window.
	day37 := day2.AddDays(35)
	if err := testDB.UpsertModuleDownloads(ctx, []DownloadInfo{
		{ModulePath: "example.com/b", Date: day37, Downloads: 15},
	}); err != nil {
		t.Fatal(err)
	}
	if err := testDB.UpsertModuleDownloadState(ctx, day37, 200, ""); err != nil {
		t.Fatal(err)
	}
	if err := testDB.UpdateModuleDownloads30d(ctx); err != nil {
		t.Fatal(err)
	}

	gotAAfter, err := testDB.GetModuleDownloads(ctx, "example.com/a")
	if err != nil {
		t.Fatal(err)
	}
	if gotAAfter.Downloads30d != 0 || gotAAfter.Rank != 0 {
		t.Errorf("after 35 days, gotAAfter 30d = (%d, rank %d), want (0, 0)",
			gotAAfter.Downloads30d, gotAAfter.Rank)
	}
	// Historical weekly downloads (5 weeks ago) should still be present in Weekly.
	week5Ago := gotAAfter.Weekly[downloadHistoryWeeks-1-5]
	if week5Ago.Downloads != 400 {
		t.Errorf("week5Ago.Downloads = %d, want 400", week5Ago.Downloads)
	}

	gotBAfter, err := testDB.GetModuleDownloads(ctx, "example.com/b")
	if err != nil {
		t.Fatal(err)
	}
	if gotBAfter.Downloads30d != 15 || gotBAfter.Rank != 1 {
		t.Errorf("after 35 days, gotBAfter 30d = (%d, rank %d), want (15, rank 1)",
			gotBAfter.Downloads30d, gotBAfter.Rank)
	}
}

func TestGetModuleDownloadsNotFound(t *testing.T) {
	t.Parallel()
	testDB, release := acquire(t)
	defer release()
	ctx := t.Context()

	checkNotFound := func(name, modulePath, wantSubstr string) {
		t.Helper()
		got, err := testDB.GetModuleDownloads(ctx, modulePath)
		if !errors.Is(err, derrors.NotFound) {
			t.Fatalf("%s: got (%+v, %v), want derrors.NotFound", name, got, err)
		}
		if !strings.Contains(err.Error(), wantSubstr) {
			t.Errorf("%s: got error %q, want substring %q", name, err, wantSubstr)
		}
	}

	// Path absent from paths table.
	checkNotFound("missing path", "example.com/missing", "no row in paths table")

	// Path exists, but module_download_states has no status-200 row.
	latest := civil.Date{Year: 2026, Month: 10, Day: 2}
	tooOld := latest.AddDays(-downloadHistoryWeeks * 7) // 2025-10-03, just before the 52-week window
	if err := testDB.UpsertModuleDownloads(ctx, []DownloadInfo{
		{ModulePath: "example.com/a", Date: latest, Downloads: 100},
		{ModulePath: "example.com/zero", Date: latest, Downloads: 0},
		{ModulePath: "example.com/old", Date: tooOld, Downloads: 50},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := testDB.db.Exec(ctx, `INSERT INTO paths (path) VALUES ($1)`, "example.com/nodata"); err != nil {
		t.Fatal(err)
	}

	checkNotFound("no state rows", "example.com/a", "no download date")

	if err := testDB.UpsertModuleDownloadState(ctx, latest, 500, "failed"); err != nil {
		t.Fatal(err)
	}
	checkNotFound("only failed state row", "example.com/a", "no download date")

	// Record a successful download date and refresh the 30d view.
	if err := testDB.UpsertModuleDownloadState(ctx, latest, 200, ""); err != nil {
		t.Fatal(err)
	}
	if err := testDB.UpdateModuleDownloads30d(ctx); err != nil {
		t.Fatal(err)
	}

	// Paths exist and a latest download date exists, but the module has neither rank nor weekly data.
	checkNotFound("no download rows", "example.com/nodata", "no rank or weekly data")
	checkNotFound("zero downloads", "example.com/zero", "no rank or weekly data")
	checkNotFound("downloads older than 52 weeks", "example.com/old", "no rank or weekly data")
}

// TestGetModuleDownloadsBucketBoundaries verifies weekly bucket boundary placement
// for GetModuleDownloads: a row just before startDate is excluded, startDate falls
// on the first day of bucket 0, endDate-7 on the last day of the second-to-last
// bucket, and endDate-6 and endDate on the first and last days of the final bucket.
func TestGetModuleDownloadsBucketBoundaries(t *testing.T) {
	t.Parallel()
	testDB, release := acquire(t)
	defer release()
	ctx := t.Context()

	endDate := civil.Date{Year: 2026, Month: 10, Day: 2}
	startDate := endDate.AddDays(-(downloadHistoryWeeks*7 - 1))

	if err := testDB.UpsertModuleDownloads(ctx, []DownloadInfo{
		{ModulePath: "example.com/bounds", Date: startDate.AddDays(-1), Downloads: 999},
		{ModulePath: "example.com/bounds", Date: startDate, Downloads: 11},
		{ModulePath: "example.com/bounds", Date: endDate.AddDays(-7), Downloads: 22},
		{ModulePath: "example.com/bounds", Date: endDate.AddDays(-6), Downloads: 33},
		{ModulePath: "example.com/bounds", Date: endDate, Downloads: 44},
	}); err != nil {
		t.Fatal(err)
	}
	if err := testDB.UpsertModuleDownloadState(ctx, endDate, 200, ""); err != nil {
		t.Fatal(err)
	}
	if err := testDB.UpdateModuleDownloads30d(ctx); err != nil {
		t.Fatal(err)
	}

	got, err := testDB.GetModuleDownloads(ctx, "example.com/bounds")
	if err != nil {
		t.Fatal(err)
	}
	wantWeekly := make([]internal.WeeklyDownloads, downloadHistoryWeeks)
	for i := range downloadHistoryWeeks {
		wantWeekly[i].WeekStart = startDate.AddDays(i * 7).In(time.UTC)
	}
	wantWeekly[0].Downloads = 11
	wantWeekly[downloadHistoryWeeks-2].Downloads = 22
	wantWeekly[downloadHistoryWeeks-1].Downloads = 33 + 44

	want := &internal.ModuleDownloads{
		Downloads30d: 22 + 33 + 44,
		Rank:         1,
		Weekly:       wantWeekly,
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("GetModuleDownloads mismatch (-want +got):\n%s", diff)
	}
}

func TestIgnoredDownloadModulePaths(t *testing.T) {
	t.Parallel()
	testDB, release := acquire(t)
	defer release()
	ctx := t.Context()

	// Empty input returns an empty map.
	got, err := testDB.IgnoredDownloadModulePaths(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("empty input: got %v, want empty", got)
	}

	// insertMVS inserts a module_version_states row. A negative lastProcessedDays
	// leaves last_processed_at NULL (matching index-excluded 403 and unprocessed rows).
	insertMVS := func(modPath, ver string, status, lastProcessedDays, createdDays int) {
		t.Helper()
		var lastProcessed any
		if lastProcessedDays >= 0 {
			lastProcessed = time.Now().Add(-time.Duration(lastProcessedDays) * 24 * time.Hour)
		}
		createdAt := time.Now().Add(-time.Duration(createdDays) * 24 * time.Hour)
		const q = `
			INSERT INTO module_version_states
				(module_path, version, status, sort_version, incompatible, last_processed_at, created_at)
			VALUES ($1, $2, $3, $2, false, $4, $5)
		`
		if _, err := testDB.db.Exec(ctx, q, modPath, ver, status, lastProcessed, createdAt); err != nil {
			t.Fatal(err)
		}
	}

	// In modules table alongside an old 4xx version -> kept.
	testDB.MustInsertModule(t, sample.Module("example.com/inmodules", "v1.0.0", ""))
	insertMVS("example.com/inmodules", "v1.0.0", 200, 10, 10)
	insertMVS("example.com/inmodules", "v0.9.0", 490, 10, 10)

	// In modules table undergoing bulk reprocessing (520/521) with an old 4xx -> kept.
	testDB.MustInsertModule(t, sample.Module("example.com/reprocessing", "v1.0.0", ""))
	insertMVS("example.com/reprocessing", "v1.0.0", derrors.ToStatus(derrors.ReprocessStatusOK), 10, 10)
	insertMVS("example.com/reprocessing", "v0.9.0", 493, 10, 10)

	// Old 4xx plus an unprocessed (status = 0) version -> kept.
	insertMVS("example.com/haszero", "v1.0.0", 491, 10, 10)
	insertMVS("example.com/haszero", "v1.1.0", 0, -1, 1)

	// Old 4xx plus a retryable 5xx version (both < 520 and > 521) -> kept.
	insertMVS("example.com/has500", "v1.0.0", 491, 10, 10)
	insertMVS("example.com/has500", "v1.1.0", 500, 10, 10)
	insertMVS("example.com/has550", "v1.0.0", 491, 10, 10)
	insertMVS("example.com/has550", "v1.1.0", derrors.ToStatus(derrors.ProxyTimedOut), 10, 10)

	// Only retryable 500 (> 7 days old) -> kept.
	insertMVS("example.com/only500", "v1.0.0", 500, 10, 10)

	// All 4xx, but processed within the last 7 days -> kept.
	insertMVS("example.com/recent4xx", "v1.0.0", 491, 6, 10)

	// 403 Excluded with NULL last_processed_at and created_at within 7 days -> kept.
	insertMVS("example.com/recent403null", "v1.0.0", 403, -1, 6)

	// All 4xx with at least one version processed > 7 days ago (even with a newer 4xx) -> ignored.
	insertMVS("example.com/old4xx", "v1.0.0", 491, 8, 8)
	insertMVS("example.com/old4xx", "v1.1.0", 490, 1, 1)

	// 403 Excluded with NULL last_processed_at and created_at > 7 days ago -> ignored.
	insertMVS("example.com/old403null", "v1.0.0", 403, -1, 8)

	// All 493 Cleaned > 7 days ago and absent from modules -> ignored.
	insertMVS("example.com/cleaned", "v1.0.0", 493, 8, 8)

	// Broken module not present in input slice -> must not appear in result.
	insertMVS("example.com/unrequested", "v1.0.0", 490, 10, 10)

	got, err = testDB.IgnoredDownloadModulePaths(ctx, []string{
		"example.com/unknown", // absent from both tables -> kept
		"example.com/inmodules",
		"example.com/reprocessing",
		"example.com/haszero",
		"example.com/has500",
		"example.com/has550",
		"example.com/only500",
		"example.com/recent4xx",
		"example.com/recent403null",
		"example.com/old4xx",
		"example.com/old4xx", // duplicate input path
		"example.com/old403null",
		"example.com/cleaned",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"example.com/old4xx":     true,
		"example.com/old403null": true,
		"example.com/cleaned":    true,
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("IgnoredDownloadModulePaths mismatch (-want +got):\n%s", diff)
	}
}

func TestUpsertModuleDownloadsCreatesPartition(t *testing.T) {
	t.Parallel()
	testDB, release := acquire(t)
	defer release()
	ctx := t.Context()

	dropTestPartitions := func() {
		// Drop extra partitions before release() returns testDB to the pool so
		// repeated test runs start with only the migration-created partitions.
		const q = `DROP TABLE IF EXISTS module_downloads_2027, module_downloads_2028, module_downloads_2029`
		if _, err := testDB.db.Exec(ctx, q); err != nil {
			t.Errorf("dropping test partitions: %v", err)
		}
	}
	dropTestPartitions()
	defer dropTestPartitions()

	checkPartition := func(name string, want bool) {
		t.Helper()
		got, err := hasModuleDownloadsPartition(ctx, testDB.db, name)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("hasModuleDownloadsPartition(%q) = %v, want %v", name, got, want)
		}
	}

	checkPartition("module_downloads_2026", true)
	checkPartition("module_downloads_2027", false)
	checkPartition("module_downloads_2028", false)
	checkPartition("module_downloads_2029", false)

	// Upsert spanning an existing partition (2026) and two missing ones (2027, 2028).
	d2026 := civil.Date{Year: 2026, Month: 12, Day: 31}
	d2027 := civil.Date{Year: 2027, Month: 1, Day: 1}
	d2028 := civil.Date{Year: 2028, Month: 6, Day: 15}
	if err := testDB.UpsertModuleDownloads(ctx, []DownloadInfo{
		{ModulePath: "example.com/a", Date: d2026, Downloads: 100, UniqueIPs: 10},
		{ModulePath: "example.com/a", Date: d2027, Downloads: 200, UniqueIPs: 20},
		{ModulePath: "example.com/a", Date: d2028, Downloads: 300, UniqueIPs: 30},
	}); err != nil {
		t.Fatal(err)
	}
	checkPartition("module_downloads_2027", true)
	checkPartition("module_downloads_2028", true)

	// Updating an existing row in the newly created partition exercises both
	// the existing-partition fast path and the inherited PRIMARY KEY upsert.
	if err := testDB.UpsertModuleDownloads(ctx, []DownloadInfo{
		{ModulePath: "example.com/a", Date: d2027, Downloads: 250, UniqueIPs: 25},
	}); err != nil {
		t.Fatal(err)
	}

	// Verify 30-day aggregation works across the 2026/2027 partition boundary.
	if err := testDB.UpsertModuleDownloadState(ctx, d2027, 200, ""); err != nil {
		t.Fatal(err)
	}
	if err := testDB.UpdateModuleDownloads30d(ctx); err != nil {
		t.Fatal(err)
	}
	gotDL, err := testDB.GetModuleDownloads(ctx, "example.com/a")
	if err != nil {
		t.Fatal(err)
	}
	if gotDL.Downloads30d != 350 {
		t.Errorf("Downloads30d across year boundary = %d, want 350", gotDL.Downloads30d)
	}

	// Concurrent upserts for the same missing year must not race on CREATE TABLE.
	d2029 := civil.Date{Year: 2029, Month: 3, Day: 1}
	const numConcurrent = 8
	var g errgroup.Group
	for i := range numConcurrent {
		g.Go(func() error {
			return testDB.UpsertModuleDownloads(ctx, []DownloadInfo{
				{
					ModulePath: fmt.Sprintf("example.com/concurrent%d", i),
					Date:       d2029,
					Downloads:  int64(i + 1),
					UniqueIPs:  1,
				},
			})
		})
	}
	if err := g.Wait(); err != nil {
		t.Fatalf("concurrent partition creation failed: %v", err)
	}
	checkPartition("module_downloads_2029", true)

	var count2029 int
	if err := testDB.db.QueryRow(ctx, `SELECT count(*) FROM module_downloads_2029`).Scan(&count2029); err != nil {
		t.Fatal(err)
	}
	if count2029 != numConcurrent {
		t.Errorf("module_downloads_2029 row count = %d, want %d", count2029, numConcurrent)
	}

	// Reject years outside [1, 9998].
	for _, bad := range []civil.Date{
		{Year: 0, Month: 1, Day: 1},
		{Year: -1, Month: 1, Day: 1},
		{Year: 9999, Month: 1, Day: 1},
	} {
		err := testDB.UpsertModuleDownloads(ctx, []DownloadInfo{
			{ModulePath: "example.com/badyear", Date: bad, Downloads: 1, UniqueIPs: 1},
		})
		if !errors.Is(err, derrors.InvalidArgument) {
			t.Errorf("UpsertModuleDownloads(year=%d): got %v, want InvalidArgument", bad.Year, err)
		}
	}
}
