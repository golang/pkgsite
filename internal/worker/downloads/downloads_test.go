// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package downloads

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"cloud.google.com/go/civil"
	"github.com/google/go-cmp/cmp"
	"golang.org/x/pkgsite/internal/derrors"
	"golang.org/x/pkgsite/internal/postgres"
	"golang.org/x/pkgsite/internal/testing/sample"
	"golang.org/x/pkgsite/internal/worker/downloads/fakestorage"
	"google.golang.org/api/googleapi"
)

var testDB *postgres.DB

func TestMain(m *testing.M) {
	postgres.RunDBTests("discovery_downloads_test", m, &testDB)
}

func TestRecords(t *testing.T) {
	date := civil.Date{Year: 2026, Month: 10, Day: 20}
	got, err := collectRecords(t, os.DirFS("testdata"), date)
	if err != nil {
		t.Fatal(err)
	}
	want := []inputRecord{
		{modulePath: "example.com/b", zipCount: 50, zipUniqueIPs: 5},
		{modulePath: "example.com/a", zipCount: 300, zipUniqueIPs: 30},
		{modulePath: "example.com/c", zipCount: 75, zipUniqueIPs: 8},
	}
	if diff := cmp.Diff(want, got, cmp.AllowUnexported(inputRecord{})); diff != "" {
		t.Errorf("records mismatch (-want +got):\n%s", diff)
	}
}

func TestReadDownloadInfo(t *testing.T) {
	date := civil.Date{Year: 2026, Month: 10, Day: 20}
	got, err := readDownloadInfo(t.Context(), os.DirFS("testdata"), date)
	if err != nil {
		t.Fatal(err)
	}
	want := []postgres.DownloadInfo{
		{ModulePath: "example.com/a", Date: date, Downloads: 300, UniqueIPs: 30},
		{ModulePath: "example.com/b", Date: date, Downloads: 50, UniqueIPs: 5},
		{ModulePath: "example.com/c", Date: date, Downloads: 75, UniqueIPs: 8},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("readDownloadInfo mismatch (-want +got):\n%s", diff)
	}
}

func TestRecordsErrors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		date    civil.Date
		wantErr string
	}{
		{
			name:    "missing shard",
			date:    civil.Date{Year: 2026, Month: 10, Day: 22},
			wantErr: "got 1 shards, want 2",
		},
		{
			name:    "bad header",
			date:    civil.Date{Year: 2026, Month: 10, Day: 23},
			wantErr: "got header [wrong header columns]",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := collectRecords(t, os.DirFS("testdata"), tc.date)
			if err == nil {
				t.Fatalf("got nil, want error containing %q", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("got error %q, want substring %q", err, tc.wantErr)
			}
		})
	}
}

const validHeader = "module,version,mod_count,zip_count,mod_unique_ips,zip_unique_ips\n"

func TestReadDownloadInfoEdgeCases(t *testing.T) {
	date := civil.Date{Year: 2026, Month: 10, Day: 20}
	dir := "date=2026-10-20/"

	t.Run("header only shard", func(t *testing.T) {
		fsys := fstest.MapFS{
			dir + "counts-00000-of-00001.csv": {Data: []byte(validHeader)},
		}
		got, err := readDownloadInfo(t.Context(), fsys, date)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 0 {
			t.Errorf("got %v, want empty slice", got)
		}
	})

	t.Run("non-csv files ignored", func(t *testing.T) {
		fsys := fstest.MapFS{
			dir + "_SUCCESS":                  {Data: nil},
			dir + "notes.txt":                 {Data: []byte("ignore me")},
			dir + "subdir":                    {Mode: fs.ModeDir},
			dir + "counts-00000-of-00001.csv": {Data: []byte(validHeader + "example.com/a,,1,10,1,2\n")},
		}
		got, err := readDownloadInfo(t.Context(), fsys, date)
		if err != nil {
			t.Fatal(err)
		}
		want := []postgres.DownloadInfo{{ModulePath: "example.com/a", Date: date, Downloads: 10, UniqueIPs: 2}}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("readDownloadInfo mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("only non-empty versions skipped", func(t *testing.T) {
		fsys := fstest.MapFS{
			dir + "counts-00000-of-00001.csv": {
				Data: []byte(validHeader +
					"example.com/a,v1.0.0,1,10,1,2\n" +
					"example.com/b, ,1,20,1,3\n"),
			},
		}
		got, err := readDownloadInfo(t.Context(), fsys, date)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 0 {
			t.Errorf("got %v, want empty slice", got)
		}
	})

	t.Run("uses empty-version row without summing versioned rows", func(t *testing.T) {
		fsys := fstest.MapFS{
			dir + "counts-00000-of-00002.csv": {
				Data: []byte(validHeader +
					"example.com/z,,1,42,1,7\n" +
					"example.com/a,v1.0.0,20,bad,5,bad\n" +
					"example.com/a,v1.1.0,30,200,8,20\n"),
			},
			dir + "counts-00001-of-00002.csv": {
				Data: []byte(validHeader +
					"example.com/a,,50,300,11,25\n"),
			},
		}
		got, err := readDownloadInfo(t.Context(), fsys, date)
		if err != nil {
			t.Fatal(err)
		}
		want := []postgres.DownloadInfo{
			{ModulePath: "example.com/a", Date: date, Downloads: 300, UniqueIPs: 25},
			{ModulePath: "example.com/z", Date: date, Downloads: 42, UniqueIPs: 7},
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("readDownloadInfo mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("canceled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		fsys := fstest.MapFS{
			dir + "counts-00000-of-00001.csv": {Data: []byte(validHeader)},
		}
		if _, err := readDownloadInfo(ctx, fsys, date); !errors.Is(err, context.Canceled) {
			t.Errorf("got %v, want context.Canceled", err)
		}
	})
}

func TestReadRecordsMapFSErrors(t *testing.T) {
	date := civil.Date{Year: 2026, Month: 10, Day: 20}
	dir := "date=2026-10-20/"

	for _, tc := range []struct {
		name    string
		fsys    fs.FS
		wantErr string
	}{
		{
			name:    "missing directory",
			fsys:    fstest.MapFS{},
			wantErr: "date=2026-10-20",
		},
		{
			name: "empty directory",
			fsys: fstest.MapFS{
				"date=2026-10-20": {Mode: fs.ModeDir},
			},
			wantErr: "no CSV shards",
		},
		{
			name: "unexpected csv filename",
			fsys: fstest.MapFS{
				dir + "other.csv": {Data: []byte(validHeader)},
			},
			wantErr: `unexpected shard filename "other.csv"`,
		},
		{
			name: "extra csv file",
			fsys: fstest.MapFS{
				dir + "counts-00000-of-00001.csv": {Data: []byte(validHeader)},
				dir + "extra.csv":                 {Data: []byte(validHeader)},
			},
			wantErr: "got 2 shards, want 1",
		},
		{
			name: "mismatched shard sequence",
			fsys: fstest.MapFS{
				dir + "counts-00000-of-00002.csv": {Data: []byte(validHeader)},
				dir + "counts-00002-of-00002.csv": {Data: []byte(validHeader)},
			},
			wantErr: `want "counts-00001-of-00002.csv"`,
		},
		{
			name: "empty shard file",
			fsys: fstest.MapFS{
				dir + "counts-00000-of-00001.csv": {Data: nil},
			},
			wantErr: "reading header: EOF",
		},
		{
			name: "wrong header right width",
			fsys: fstest.MapFS{
				dir + "counts-00000-of-00001.csv": {
					Data: []byte("module,version,mod_count,zip_count,mod_unique_ips,wrong\n"),
				},
			},
			wantErr: "got header [module version mod_count zip_count mod_unique_ips wrong]",
		},
		{
			name: "wrong field count in data row",
			fsys: fstest.MapFS{
				dir + "counts-00000-of-00001.csv": {
					Data: []byte(validHeader + "example.com/a,v1.0.0,1,2\n"),
				},
			},
			wantErr: "wrong number of fields",
		},
		{
			name: "empty module path",
			fsys: fstest.MapFS{
				dir + "counts-00000-of-00001.csv": {
					Data: []byte(validHeader + ",,1,2,3,4\n"),
				},
			},
			wantErr: ":2: empty module path",
		},
		{
			name: "non-integer zip count",
			fsys: fstest.MapFS{
				dir + "counts-00000-of-00001.csv": {
					Data: []byte(validHeader + "example.com/a,,1,abc,1,2\n"),
				},
			},
			wantErr: `:2: invalid zip_count "abc"`,
		},
		{
			name: "negative zip count",
			fsys: fstest.MapFS{
				dir + "counts-00000-of-00001.csv": {
					Data: []byte(validHeader + "example.com/a,,1,-5,1,2\n"),
				},
			},
			wantErr: ":2: negative zip_count -5",
		},
		{
			name: "negative unique ips",
			fsys: fstest.MapFS{
				dir + "counts-00000-of-00001.csv": {
					Data: []byte(validHeader + "example.com/a,,1,5,1,-1\n"),
				},
			},
			wantErr: ":2: negative zip_unique_ips -1",
		},
		{
			name: "physical line number after multiline quoted field",
			fsys: fstest.MapFS{
				dir + "counts-00000-of-00001.csv": {
					Data: []byte(validHeader + "example.com/a,\"v1\n.0.0\",1,5,1,2\nexample.com/b,,1,bad,1,2\n"),
				},
			},
			wantErr: ":4: invalid zip_count",
		},
		{
			name: "duplicate module path in same shard",
			fsys: fstest.MapFS{
				dir + "counts-00000-of-00001.csv": {
					Data: []byte(validHeader +
						"example.com/a,,1,10,1,2\n" +
						"example.com/b,,1,20,1,3\n" +
						"example.com/a,,1,30,1,4\n"),
				},
			},
			wantErr: `2026-10-20: duplicate module path "example.com/a"`,
		},
		{
			name: "duplicate module path across shards",
			fsys: fstest.MapFS{
				dir + "counts-00000-of-00002.csv": {
					Data: []byte(validHeader + "example.com/a,,1,10,1,2\n"),
				},
				dir + "counts-00001-of-00002.csv": {
					Data: []byte(validHeader + "example.com/a,,1,30,1,4\n"),
				},
			},
			wantErr: `2026-10-20: duplicate module path "example.com/a"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := readDownloadInfo(t.Context(), tc.fsys, date)
			if err == nil {
				t.Fatalf("got nil, want error containing %q", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("got error %q, want substring %q", err, tc.wantErr)
			}
		})
	}
}

func TestUpdateDownloadInfoForDate(t *testing.T) {
	ctx := t.Context()
	defer postgres.ResetTestDB(testDB, t)
	fsys := os.DirFS("testdata")
	today := civil.Date{Year: 2026, Month: 10, Day: 28}

	// Successful run for 2026-10-20.
	dOk := civil.Date{Year: 2026, Month: 10, Day: 20}
	if err := updateDownloadInfoForDate(ctx, testDB, fsys, dOk, today); err != nil {
		t.Fatal(err)
	}

	gotInfos := readDBDownloads(t)
	wantInfos := []postgres.DownloadInfo{
		{ModulePath: "example.com/a", Date: dOk, Downloads: 300, UniqueIPs: 30},
		{ModulePath: "example.com/b", Date: dOk, Downloads: 50, UniqueIPs: 5},
		{ModulePath: "example.com/c", Date: dOk, Downloads: 75, UniqueIPs: 8},
	}
	if diff := cmp.Diff(wantInfos, gotInfos); diff != "" {
		t.Errorf("module_downloads mismatch (-want +got):\n%s", diff)
	}

	status, errMsg := readDBState(t, dOk)
	if status != http.StatusOK || errMsg != "" {
		t.Errorf("state(%s) = (%d, %q), want (%d, \"\")", dOk, status, errMsg, http.StatusOK)
	}

	// Failing run for 2026-10-22 (missing shard -> 500).
	dFail := civil.Date{Year: 2026, Month: 10, Day: 22}
	if err := updateDownloadInfoForDate(ctx, testDB, fsys, dFail, today); err == nil {
		t.Fatal("got nil, want error for missing shard")
	}
	status, errMsg = readDBState(t, dFail)
	if status != http.StatusInternalServerError || errMsg == "" {
		t.Errorf("state(%s) = (%d, %q), want (%d, non-empty)", dFail, status, errMsg, http.StatusInternalServerError)
	}

	// Missing date directory (fs.ErrNotExist -> 404).
	dMissing := civil.Date{Year: 2026, Month: 10, Day: 25}
	if err := updateDownloadInfoForDate(ctx, testDB, fsys, dMissing, today); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing date: got %v, want fs.ErrNotExist", err)
	}
	status, errMsg = readDBState(t, dMissing)
	if status != http.StatusNotFound || errMsg == "" {
		t.Errorf("state(%s) = (%d, %q), want (%d, non-empty)", dMissing, status, errMsg, http.StatusNotFound)
	}

	// Header-only shard ("no download records" -> 404).
	dEmpty := civil.Date{Year: 2026, Month: 10, Day: 26}
	emptyFS := fstest.MapFS{
		"date=2026-10-26/counts-00000-of-00001.csv": {Data: []byte(validHeader)},
	}
	if err := updateDownloadInfoForDate(ctx, testDB, emptyFS, dEmpty, today); err == nil {
		t.Fatal("got nil, want error for header-only shard")
	}
	status, errMsg = readDBState(t, dEmpty)
	if status != http.StatusNotFound || errMsg == "" {
		t.Errorf("state(%s) = (%d, %q), want (%d, non-empty)", dEmpty, status, errMsg, http.StatusNotFound)
	}

	// Canceled context must not record a state row.
	dCancel := civil.Date{Year: 2026, Month: 10, Day: 27}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := updateDownloadInfoForDate(cctx, testDB, fsys, dCancel, today); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: got %v, want context.Canceled", err)
	}
	var count int
	if err := testDB.Underlying().QueryRow(ctx, `SELECT count(*) FROM module_download_states WHERE date = $1`, dCancel).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Errorf("canceled date %s wrote %d state rows, want 0", dCancel, count)
	}
}

func TestErrorStatus(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want int
	}{
		{
			name: "fs.ErrNotExist",
			err:  &fs.PathError{Op: "open", Path: "x", Err: fs.ErrNotExist},
			want: http.StatusNotFound,
		},
		{
			name: "googleapi 403",
			err:  &fs.PathError{Op: "open", Path: "x", Err: &googleapi.Error{Code: http.StatusForbidden}},
			want: http.StatusForbidden,
		},
		{
			name: "googleapi 503",
			err:  fmt.Errorf("wrapped: %w", &googleapi.Error{Code: http.StatusServiceUnavailable}),
			want: http.StatusServiceUnavailable,
		},
		{
			name: "googleapi 200 ignored",
			err:  &googleapi.Error{Code: http.StatusOK},
			want: http.StatusInternalServerError,
		},
		{
			name: "derrors.InvalidArgument",
			err:  fmt.Errorf("bad: %w", derrors.InvalidArgument),
			want: http.StatusBadRequest,
		},
		{
			name: "generic error",
			err:  errors.New("boom"),
			want: http.StatusInternalServerError,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := errorStatus(tc.err); got != tc.want {
				t.Errorf("errorStatus(%v) = %d, want %d", tc.err, got, tc.want)
			}
		})
	}
}

func TestUpdateHTTPError(t *testing.T) {
	ctx := t.Context()
	defer postgres.ResetTestDB(testDB, t)

	today := civil.DateOf(time.Now().In(pst))
	yesterday := today.AddDays(-1)
	twoDaysAgo := today.AddDays(-2)
	seedSucceededRange(t, postgres.MinDownloadDate, twoDaysAgo)

	memFS := fstest.MapFS{
		"sub/dir/date=" + yesterday.String() + "/counts-00000-of-00001.csv": &fstest.MapFile{
			Data: []byte(validHeader + "example.com/a,,10,123,2,45\n"),
		},
	}
	baseHandler := fakestorage.NewHandler("my-bucket", memFS)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/my-bucket/") {
			http.Error(w, "Access denied", http.StatusForbidden)
			return
		}
		baseHandler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	t.Setenv("STORAGE_EMULATOR_HOST", srv.URL)

	if err := Update(ctx, testDB, "gs://my-bucket/sub/dir"); err == nil {
		t.Fatal("got nil, want 403 error")
	}

	status, errMsg := readDBState(t, yesterday)
	if status != http.StatusForbidden {
		t.Errorf("state(%s) status = %d, want %d", yesterday, status, http.StatusForbidden)
	}
	if !strings.Contains(errMsg, "403") {
		t.Errorf("state(%s) error = %q, want substring \"403\"", yesterday, errMsg)
	}
}

func TestUpdateDownloadInfoPermanentFailure(t *testing.T) {
	ctx := t.Context()
	defer postgres.ResetTestDB(testDB, t)

	permStatus := derrors.ToStatus(derrors.PermanentFailure)
	d := civil.Date{Year: 2026, Month: 10, Day: 1}
	emptyFS := fstest.MapFS{}

	// Even when already >= maxRetryDays old (e.g. during backfill), the initial
	// attempt and first minRetries-1 retries must stay retriable (404), not 590.
	for attempt := range minRetries {
		if err := updateDownloadInfoForDate(ctx, testDB, emptyFS, d, d.AddDays(maxRetryDays)); err == nil {
			t.Fatalf("attempt %d: got nil, want error", attempt+1)
		}
		status, errMsg := readDBState(t, d)
		if status != http.StatusNotFound || !strings.Contains(errMsg, "file does not exist") {
			t.Errorf("attempt %d (day+30): state = (%d, %q), want (%d, containing \"file does not exist\")",
				attempt+1, status, errMsg, http.StatusNotFound)
		}
	}

	// On the minRetries-th retry (try minRetries+1), mark as permanently failed (590)
	// while keeping the last error text.
	if err := updateDownloadInfoForDate(ctx, testDB, emptyFS, d, d.AddDays(maxRetryDays)); err == nil {
		t.Fatal("got nil, want error")
	}
	status, errMsg := readDBState(t, d)
	if status != permStatus || !strings.Contains(errMsg, "file does not exist") {
		t.Errorf("final retry (day+30): state = (%d, %q), want (%d, containing \"file does not exist\")",
			status, errMsg, permStatus)
	}

	// Backdate updated_at past failureRetryAge and seed all other dates as succeeded;
	// updateDownloadInfo should skip the permanently failed date.
	seedSucceededRange(t, postgres.MinDownloadDate, d.AddDays(-1))
	seedSucceededRange(t, d.AddDays(1), d.AddDays(maxRetryDays-1))
	if _, err := testDB.Underlying().Exec(ctx,
		`UPDATE module_download_states SET updated_at = CURRENT_TIMESTAMP - INTERVAL '19 hours' WHERE date = $1`, d); err != nil {
		t.Fatal(err)
	}
	if err := updateDownloadInfo(ctx, testDB, emptyFS, d.AddDays(maxRetryDays)); err != nil {
		t.Fatalf("updateDownloadInfo unexpectedly retried permanently failed date: %v", err)
	}
	var tries int
	if err := testDB.Underlying().QueryRow(ctx, `SELECT tries FROM module_download_states WHERE date = $1`, d).Scan(&tries); err != nil {
		t.Fatal(err)
	}
	if tries != minRetries+1 {
		t.Errorf("tries = %d, want %d (should not have retried)", tries, minRetries+1)
	}

	// A date < maxRetryDays old stays retriable even after minRetries+1 failures,
	// then becomes permanently failed once it reaches maxRetryDays.
	dYoung := civil.Date{Year: 2026, Month: 11, Day: 5}
	for attempt := range minRetries + 1 {
		if err := updateDownloadInfoForDate(ctx, testDB, emptyFS, dYoung, dYoung.AddDays(maxRetryDays-1)); err == nil {
			t.Fatalf("dYoung attempt %d: got nil, want error", attempt+1)
		}
		status, errMsg = readDBState(t, dYoung)
		if status != http.StatusNotFound || !strings.Contains(errMsg, "file does not exist") {
			t.Errorf("dYoung attempt %d (day+29): state = (%d, %q), want (%d, containing \"file does not exist\")",
				attempt+1, status, errMsg, http.StatusNotFound)
		}
	}
	if err := updateDownloadInfoForDate(ctx, testDB, emptyFS, dYoung, dYoung.AddDays(maxRetryDays)); err == nil {
		t.Fatal("dYoung day+30: got nil, want error")
	}
	status, errMsg = readDBState(t, dYoung)
	if status != permStatus || !strings.Contains(errMsg, "file does not exist") {
		t.Errorf("dYoung day+30: state = (%d, %q), want (%d, containing \"file does not exist\")",
			status, errMsg, permStatus)
	}

	// A date >= 30 days old that succeeds still records 200 OK.
	dOldOk := civil.Date{Year: 2026, Month: 10, Day: 20}
	if err := updateDownloadInfoForDate(ctx, testDB, os.DirFS("testdata"), dOldOk, dOldOk.AddDays(maxRetryDays+5)); err != nil {
		t.Fatal(err)
	}
	status, errMsg = readDBState(t, dOldOk)
	if status != http.StatusOK || errMsg != "" {
		t.Errorf("old success state = (%d, %q), want (%d, \"\")", status, errMsg, http.StatusOK)
	}
}

func TestUpdateDownloadInfoFilterIgnoredModules(t *testing.T) {
	ctx := t.Context()
	defer postgres.ResetTestDB(testDB, t)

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
		if _, err := testDB.Underlying().Exec(ctx, q, modPath, ver, status, lastProcessed, createdAt); err != nil {
			t.Fatal(err)
		}
	}

	// Kept: in modules table.
	testDB.MustInsertModule(t, sample.Module("example.com/good", "v1.0.0", ""))
	insertMVS("example.com/good", "v1.0.0", 200, 10, 10)
	// Kept: unknown (absent from both modules and module_version_states).
	// Kept: broken 491, but only 2 days old.
	insertMVS("example.com/recent491", "v1.0.0", 491, 2, 2)
	// Kept: old 490 plus retryable 500.
	insertMVS("example.com/has500", "v1.0.0", 490, 10, 10)
	insertMVS("example.com/has500", "v1.1.0", 500, 10, 10)

	// Ignored: old 491 (> 7 days).
	insertMVS("example.com/broken491", "v1.0.0", 491, 10, 10)
	// Ignored: index-excluded 403 with NULL last_processed_at and created_at > 7 days.
	insertMVS("example.com/excluded403", "v1.0.0", 403, -1, 10)

	d20 := civil.Date{Year: 2026, Month: 10, Day: 20}
	d21 := civil.Date{Year: 2026, Month: 10, Day: 21}
	today := civil.Date{Year: 2026, Month: 10, Day: 22}
	fsys := fstest.MapFS{
		"date=2026-10-20/counts-00000-of-00001.csv": {
			Data: []byte(validHeader +
				"example.com/good,,1,100,1,10\n" +
				"example.com/unknown,,1,110,1,11\n" +
				"example.com/recent491,,1,120,1,12\n" +
				"example.com/has500,,1,130,1,13\n" +
				"example.com/broken491,,1,200,1,20\n" +
				"example.com/excluded403,,1,210,1,21\n"),
		},
		"date=2026-10-21/counts-00000-of-00001.csv": {
			Data: []byte(validHeader +
				"example.com/broken491,,1,50,1,5\n" +
				"example.com/excluded403,,1,60,1,6\n"),
		},
	}

	var logBuf syncBuffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(origOut) })

	if err := updateDownloadInfoForDate(ctx, testDB, fsys, d20, today); err != nil {
		t.Fatal(err)
	}

	wantInfos := []postgres.DownloadInfo{
		{ModulePath: "example.com/good", Date: d20, Downloads: 100, UniqueIPs: 10},
		{ModulePath: "example.com/has500", Date: d20, Downloads: 130, UniqueIPs: 13},
		{ModulePath: "example.com/recent491", Date: d20, Downloads: 120, UniqueIPs: 12},
		{ModulePath: "example.com/unknown", Date: d20, Downloads: 110, UniqueIPs: 11},
	}
	if diff := cmp.Diff(wantInfos, readDBDownloads(t)); diff != "" {
		t.Errorf("module_downloads mismatch (-want +got):\n%s", diff)
	}
	// Ignored modules should not be inserted into the paths table.
	var ignoredPathCount int
	if err := testDB.Underlying().QueryRow(ctx,
		`SELECT count(*) FROM paths WHERE path IN ('example.com/broken491', 'example.com/excluded403')`).Scan(&ignoredPathCount); err != nil {
		t.Fatal(err)
	}
	if ignoredPathCount != 0 {
		t.Errorf("ignored modules inserted %d rows into paths, want 0", ignoredPathCount)
	}

	wantSummaryLog := "download info for 2026-10-20: processing 4, ignoring 2"
	if !strings.Contains(logBuf.String(), wantSummaryLog) {
		t.Errorf("logs missing %q:\n%s", wantSummaryLog, logBuf.String())
	}

	// Date where every CSV module is ignored still succeeds with status 200.
	logBuf.Reset()
	if err := updateDownloadInfoForDate(ctx, testDB, fsys, d21, today); err != nil {
		t.Fatal(err)
	}
	status, errMsg := readDBState(t, d21)
	if status != http.StatusOK || errMsg != "" {
		t.Errorf("all-ignored date state = (%d, %q), want (%d, \"\")", status, errMsg, http.StatusOK)
	}
	wantAllIgnoredSummary := "download info for 2026-10-21: processing 0, ignoring 2"
	if !strings.Contains(logBuf.String(), wantAllIgnoredSummary) {
		t.Errorf("logs missing %q:\n%s", wantAllIgnoredSummary, logBuf.String())
	}
}

func TestUpdateDownloadInfo(t *testing.T) {
	ctx := t.Context()
	defer postgres.ResetTestDB(testDB, t)
	fsys := os.DirFS("testdata")

	// Seed state table with successful runs from MinDownloadDate through 2026-10-19
	// so only 2026-10-20 and 2026-10-21 are missing when today is 2026-10-22.
	seedSucceededRange(t, postgres.MinDownloadDate, civil.Date{Year: 2026, Month: 10, Day: 19})

	// With today = 2026-10-22, updateDownloadInfo should process 2026-10-20 and 2026-10-21.
	today := civil.Date{Year: 2026, Month: 10, Day: 22}
	if err := updateDownloadInfo(ctx, testDB, fsys, today); err != nil {
		t.Fatal(err)
	}

	d20 := civil.Date{Year: 2026, Month: 10, Day: 20}
	d21 := civil.Date{Year: 2026, Month: 10, Day: 21}

	gotInfos := readDBDownloads(t)
	wantInfos := []postgres.DownloadInfo{
		{ModulePath: "example.com/a", Date: d20, Downloads: 300, UniqueIPs: 30},
		{ModulePath: "example.com/a", Date: d21, Downloads: 400, UniqueIPs: 40},
		{ModulePath: "example.com/b", Date: d20, Downloads: 50, UniqueIPs: 5},
		{ModulePath: "example.com/b", Date: d21, Downloads: 150, UniqueIPs: 15},
		{ModulePath: "example.com/c", Date: d20, Downloads: 75, UniqueIPs: 8},
	}
	if diff := cmp.Diff(wantInfos, gotInfos); diff != "" {
		t.Errorf("module_downloads mismatch (-want +got):\n%s", diff)
	}

	for _, d := range []civil.Date{d20, d21} {
		status, errMsg := readDBState(t, d)
		if status != http.StatusOK || errMsg != "" {
			t.Errorf("state(%s) = (%d, %q), want (%d, \"\")", d, status, errMsg, http.StatusOK)
		}
	}

	want30d := map[string]int64{
		"example.com/a": 700,
		"example.com/b": 200,
		"example.com/c": 75,
	}
	if diff := cmp.Diff(want30d, readDBDownloads30d(t)); diff != "" {
		t.Errorf("module_downloads_30d mismatch (-want +got):\n%s", diff)
	}
}

func TestUpdateDownloadInfoLimit(t *testing.T) {
	ctx := t.Context()
	defer postgres.ResetTestDB(testDB, t)

	today := postgres.MinDownloadDate.AddDays(maxDatesPerRun + 2)
	memFS := fstest.MapFS{}
	for i := range maxDatesPerRun + 2 {
		d := postgres.MinDownloadDate.AddDays(i)
		name := "date=" + d.String() + "/counts-00000-of-00001.csv"
		memFS[name] = &fstest.MapFile{
			Data: []byte(validHeader + "example.com/a,,1,10,1,1\n"),
		}
	}

	if err := updateDownloadInfo(ctx, testDB, memFS, today); err != nil {
		t.Fatal(err)
	}

	// Only the maxDatesPerRun most recent dates should have been processed.
	got := readDBDownloads(t)
	if len(got) != maxDatesPerRun {
		t.Fatalf("got %d rows, want %d", len(got), maxDatesPerRun)
	}
	firstExpected := today.AddDays(-maxDatesPerRun)
	for i := range maxDatesPerRun {
		wantDate := firstExpected.AddDays(i)
		if got[i].Date != wantDate {
			t.Errorf("row %d date = %s, want %s", i, got[i].Date, wantDate)
		}
	}
}

func TestUpdateDownloadInfoOldBackfillSkipsRefresh(t *testing.T) {
	ctx := t.Context()
	defer postgres.ResetTestDB(testDB, t)

	latest := civil.Date{Year: 2026, Month: 10, Day: 20}
	oldGap := latest.AddDays(-30) // outside the 30-day window [latest-29, latest]

	// Populate state rows for all dates except oldGap.
	seedSucceededRange(t, postgres.MinDownloadDate, oldGap.AddDays(-1))
	seedSucceededRange(t, oldGap.AddDays(1), latest)
	if err := testDB.UpdateModuleDownloads30d(ctx); err != nil {
		t.Fatal(err)
	}
	// Insert a download row inside the 30-day window *without* refreshing the view.
	// If updateDownloadInfo skips the refresh (as expected), the view stays empty.
	if err := testDB.UpsertModuleDownloads(ctx, []postgres.DownloadInfo{
		{ModulePath: "example.com/marker", Date: latest, Downloads: 1, UniqueIPs: 1},
	}); err != nil {
		t.Fatal(err)
	}

	memFS := fstest.MapFS{
		"date=" + oldGap.String() + "/counts-00000-of-00001.csv": {
			Data: []byte(validHeader + "example.com/old,,1,50,1,5\n"),
		},
	}
	if err := updateDownloadInfo(ctx, testDB, memFS, latest.AddDays(1)); err != nil {
		t.Fatal(err)
	}
	status, errMsg := readDBState(t, oldGap)
	if status != http.StatusOK || errMsg != "" {
		t.Errorf("state(%s) = (%d, %q), want (%d, \"\")", oldGap, status, errMsg, http.StatusOK)
	}
	if got := readDBDownloads30d(t); len(got) != 0 {
		t.Errorf("module_downloads_30d unexpectedly refreshed: got %v, want empty", got)
	}
}

func TestUpdate(t *testing.T) {
	ctx := t.Context()
	defer postgres.ResetTestDB(testDB, t)

	today := civil.DateOf(time.Now().In(pst))
	yesterday := today.AddDays(-1)
	twoDaysAgo := today.AddDays(-2)

	// Seed MinDownloadDate through twoDaysAgo as succeeded so only yesterday is eligible.
	seedSucceededRange(t, postgres.MinDownloadDate, twoDaysAgo)

	memFS := fstest.MapFS{
		"sub/dir/date=" + yesterday.String() + "/counts-00000-of-00001.csv": &fstest.MapFile{
			Data: []byte(validHeader + "example.com/a,,10,123,2,45\n"),
		},
	}
	srv := fakestorage.NewServer("my-bucket", memFS)
	defer srv.Close()
	t.Setenv("STORAGE_EMULATOR_HOST", srv.URL)

	if err := Update(ctx, testDB, "gs://my-bucket/sub/dir"); err != nil {
		t.Fatal(err)
	}

	gotInfos := readDBDownloads(t)
	wantInfos := []postgres.DownloadInfo{
		{ModulePath: "example.com/a", Date: yesterday, Downloads: 123, UniqueIPs: 45},
	}
	if diff := cmp.Diff(wantInfos, gotInfos); diff != "" {
		t.Errorf("module_downloads mismatch (-want +got):\n%s", diff)
	}
}

func TestUpdateUsesPST(t *testing.T) {
	ctx := t.Context()
	defer postgres.ResetTestDB(testDB, t)

	// 2026-10-21 03:00 UTC is 2026-10-20 19:00 PST, so today in PST is 2026-10-20
	// and yesterday is 2026-10-19 (2026-10-20 must not be fetched yet).
	origNow := now
	t.Cleanup(func() { now = origNow })
	now = func() time.Time { return time.Date(2026, 10, 21, 3, 0, 0, 0, time.UTC) }

	d18 := civil.Date{Year: 2026, Month: 10, Day: 18}
	d19 := civil.Date{Year: 2026, Month: 10, Day: 19}
	seedSucceededRange(t, postgres.MinDownloadDate, d18)

	memFS := fstest.MapFS{
		"sub/dir/date=2026-10-19/counts-00000-of-00001.csv": &fstest.MapFile{
			Data: []byte(validHeader + "example.com/a,,10,123,2,45\n"),
		},
	}
	srv := fakestorage.NewServer("my-bucket", memFS)
	defer srv.Close()
	t.Setenv("STORAGE_EMULATOR_HOST", srv.URL)

	if err := Update(ctx, testDB, "gs://my-bucket/sub/dir"); err != nil {
		t.Fatal(err)
	}

	gotInfos := readDBDownloads(t)
	wantInfos := []postgres.DownloadInfo{
		{ModulePath: "example.com/a", Date: d19, Downloads: 123, UniqueIPs: 45},
	}
	if diff := cmp.Diff(wantInfos, gotInfos); diff != "" {
		t.Errorf("module_downloads mismatch (-want +got):\n%s", diff)
	}
}

func seedSucceededRange(t *testing.T, from, to civil.Date) {
	t.Helper()
	const seed = `
		INSERT INTO module_download_states (date, status, error, tries)
		SELECT d::date, $3, '', 1
		FROM generate_series($1::date, $2::date, INTERVAL '1 day') AS d
	`
	if _, err := testDB.Underlying().Exec(t.Context(), seed, from, to, http.StatusOK); err != nil {
		t.Fatal(err)
	}
}

func collectRecords(t *testing.T, fsys fs.FS, date civil.Date) ([]inputRecord, error) {
	t.Helper()
	var got []inputRecord
	for rec, err := range readRecords(t.Context(), fsys, date) {
		if err != nil {
			return nil, err
		}
		got = append(got, rec)
	}
	return got, nil
}

func readDBDownloads(t *testing.T) []postgres.DownloadInfo {
	t.Helper()
	const q = `
		SELECT p.path, md.date, md.downloads, md.unique_ips
		FROM module_downloads md
		JOIN paths p ON p.id = md.module_path_id
		ORDER BY p.path, md.date
	`
	var got []postgres.DownloadInfo
	err := testDB.Underlying().RunQuery(t.Context(), q, func(rows *sql.Rows) error {
		var info postgres.DownloadInfo
		if err := rows.Scan(&info.ModulePath, &info.Date, &info.Downloads, &info.UniqueIPs); err != nil {
			return err
		}
		got = append(got, info)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func readDBDownloads30d(t *testing.T) map[string]int64 {
	t.Helper()
	const q = `
		SELECT p.path, v.downloads_30d
		FROM module_downloads_30d v
		JOIN paths p ON p.id = v.module_path_id
	`
	got := map[string]int64{}
	err := testDB.Underlying().RunQuery(t.Context(), q, func(rows *sql.Rows) error {
		var path string
		var downloads int64
		if err := rows.Scan(&path, &downloads); err != nil {
			return err
		}
		got[path] = downloads
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func readDBState(t *testing.T, d civil.Date) (int, string) {
	t.Helper()
	var (
		status int
		errMsg string
	)
	const q = `SELECT status, error FROM module_download_states WHERE date = $1`
	if err := testDB.Underlying().QueryRow(t.Context(), q, d).Scan(&status, &errMsg); err != nil {
		t.Fatal(err)
	}
	return status, errMsg
}

// syncBuffer is a concurrency-safe bytes.Buffer for capturing global log output
// in tests while background goroutines (such as postgres.RunDBTests's poller)
// may also write to the standard logger.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *syncBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}
