// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"cloud.google.com/go/civil"
	"github.com/jackc/pgx/v5"
	"github.com/lib/pq"
	"golang.org/x/pkgsite/internal"
	"golang.org/x/pkgsite/internal/database"
	"golang.org/x/pkgsite/internal/derrors"
	"golang.org/x/pkgsite/internal/log"
	"golang.org/x/pkgsite/internal/middleware/stats"
)

const downloadHistoryWeeks = 52

// MinDownloadDate is the earliest date for which download counts are collected.
// It is a var for testing.
var MinDownloadDate = civil.Date{Year: 2025, Month: 11, Day: 1}

// failureRetryAge is the minimum age of a failed download state before it is retried.
const failureRetryAge = 18 * time.Hour

// ignoredModuleMinAge is the minimum age of a broken (4xx) version in
// module_version_states before a module path's download counts are ignored.
const ignoredModuleMinAge = 7 * 24 * time.Hour

// DownloadInfo holds daily download and unique IP counts for a module.
type DownloadInfo struct {
	ModulePath string
	Date       civil.Date
	Downloads  int64
	UniqueIPs  int64
}

// ModuleDownloadState holds a row from the module_download_states table.
type ModuleDownloadState struct {
	Date      civil.Date
	Status    int
	Error     string
	Tries     int
	UpdatedAt time.Time
}

// UpsertModuleDownloadState inserts or updates a row in module_download_states for date,
// setting tries to 1 on insert and incrementing tries on conflict.
// It returns a derrors.InvalidArgument error if date is invalid.
func (db *DB) UpsertModuleDownloadState(ctx context.Context, date civil.Date, status int, statusErr string) (err error) {
	defer derrors.WrapStack(&err, "UpsertModuleDownloadState(ctx, %s, %d, %q)", date, status, statusErr)

	if !date.IsValid() {
		return fmt.Errorf("invalid date %s: %w", date, derrors.InvalidArgument)
	}

	const query = `
		INSERT INTO module_download_states (date, status, error, tries, updated_at)
		VALUES ($1, $2, $3, 1, CURRENT_TIMESTAMP)
		ON CONFLICT (date) DO UPDATE SET
			status = EXCLUDED.status,
			error = EXCLUDED.error,
			tries = module_download_states.tries + 1,
			updated_at = CURRENT_TIMESTAMP
	`
	_, err = db.db.Exec(ctx, query, date.In(time.UTC), status, statusErr)
	return err
}

// GetModuleDownloadState returns the module_download_states row for date.
// It returns derrors.InvalidArgument if date is invalid and derrors.NotFound
// if no row exists for date.
func (db *DB) GetModuleDownloadState(ctx context.Context, date civil.Date) (_ *ModuleDownloadState, err error) {
	defer derrors.WrapStack(&err, "GetModuleDownloadState(ctx, %s)", date)

	if !date.IsValid() {
		return nil, fmt.Errorf("invalid date %s: %w", date, derrors.InvalidArgument)
	}

	var s ModuleDownloadState
	const query = `
		SELECT date, status, error, tries, updated_at
		FROM module_download_states
		WHERE date = $1
	`
	err = db.db.QueryRow(ctx, query, date.In(time.UTC)).Scan(&s.Date, &s.Status, &s.Error, &s.Tries, &s.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, derrors.NotFound
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// UpdateableDownloadDates returns the slice of dates eligible for download ingestion,
// ordered from most recent to oldest: all dates from MinDownloadDate through yesterday
// (today - 1 day) that are either missing from module_download_states or failed
// (status != 200 and not permanently failed) with updated_at older than failureRetryAge.
// It returns a derrors.InvalidArgument error if today is invalid.
func (db *DB) UpdateableDownloadDates(ctx context.Context, today civil.Date) (_ []civil.Date, err error) {
	defer derrors.WrapStack(&err, "UpdateableDownloadDates(ctx, %s)", today)

	if !today.IsValid() {
		return nil, fmt.Errorf("invalid date %s: %w", today, derrors.InvalidArgument)
	}

	const query = `
		SELECT d::date AS date
		FROM generate_series(
			$1::date,
			($2::date - INTERVAL '1 day')::date,
			INTERVAL '1 day'
		) AS d
		LEFT JOIN module_download_states s ON s.date = d::date
		WHERE s.date IS NULL
		   OR (s.status NOT IN (200, $4) AND s.updated_at < CURRENT_TIMESTAMP - make_interval(secs => $3))
		ORDER BY d DESC
	`
	return database.Collect1[civil.Date](ctx, db.db, query,
		MinDownloadDate.In(time.UTC),
		today.In(time.UTC),
		failureRetryAge.Seconds(),
		derrors.ToStatus(derrors.PermanentFailure),
	)
}

// LatestDownloadDate returns the most recent date with status 200 in
// module_download_states, and reports whether one exists.
func (db *DB) LatestDownloadDate(ctx context.Context) (_ civil.Date, _ bool, err error) {
	defer derrors.WrapStack(&err, "LatestDownloadDate(ctx)")

	var d civil.Date
	err = db.db.QueryRow(ctx, `
		SELECT date
		FROM module_download_states
		WHERE status = 200
		ORDER BY date DESC
		LIMIT 1
	`).Scan(&d)
	switch err {
	case nil:
		return d, true, nil
	case sql.ErrNoRows:
		return civil.Date{}, false, nil
	default:
		return civil.Date{}, false, err
	}
}

// UpdateModuleDownloads30d refreshes the module_downloads_30d materialized view concurrently.
func (db *DB) UpdateModuleDownloads30d(ctx context.Context) (err error) {
	defer derrors.WrapStack(&err, "UpdateModuleDownloads30d(ctx)")

	_, err = db.db.Exec(ctx, `REFRESH MATERIALIZED VIEW CONCURRENTLY module_downloads_30d`)
	return err
}

// ignoredModulePathsBatchSize is the maximum number of module paths queried
// per statement in IgnoredDownloadModulePaths.
const ignoredModulePathsBatchSize = 10000

// IgnoredDownloadModulePaths returns the subset of modulePaths whose download
// counts should be ignored because pkgsite is unlikely to ever serve them.
//
// Policy:
// Download counts must be recorded for modules pkgsite knows nothing about
// (they may be indexed later) and for modules that pkgsite has processed or may
// still process. A module path is ignored if and only if:
//   - it has no version in the modules table,
//   - it has no unprocessed (status = 0) or retryable (status >= 500) version
//     in module_version_states, and
//   - it has at least one broken (4xx) version in module_version_states whose
//     COALESCE(last_processed_at, created_at) is older than ignoredModuleMinAge
//     (7 days).
//
// COALESCE(last_processed_at, created_at) is used because excluded modules
// (status 403) inserted from the index via initialStatusAndReason are never
// processed and leave last_processed_at NULL.
//
// Query design:
// Directly aggregating all module_version_states rows for each input path is
// too slow at scale because persistently failing forks and wrong-case paths
// (491 AlternativeModule, 403 Excluded, 490 BadModule) can accumulate 10,000+
// versions in module_version_states, causing tens of thousands of random heap
// reads per batch. Instead, this method relies on three pkgsite invariants so
// that every per-module probe stops at the first matching row:
//
//  1. Unprocessed and retryable paths (pendingQuery, run once per call):
//     Using idx_module_version_states_status, we collect distinct module paths
//     with status = 0 or status >= 500, excluding 520 (ReprocessStatusOK) and
//     521 (ReprocessHasIncompletePackages). Excluding 520/521 keeps this scan
//     tiny even during a bulk reprocess of millions of good modules, while
//     those modules remain protected by step 2 because reprocessing does not
//     delete them from the modules table.
//  2. Existing modules (not_in_modules CTE, per batch):
//     InsertModule populates the modules table before UpdateModuleVersionState
//     writes status 200/290, and DeleteModule removes rows from modules when
//     versions are deleted or cleaned (493). Checking NOT EXISTS against
//     modules via idx_modules_module_path_text_pattern_ops (an Index Only Scan)
//     therefore eliminates all modules with a 200/290 (or 520/521) version
//     before touching module_version_states. MATERIALIZED ensures PostgreSQL
//     filters out existing modules before probing module_version_states_pkey.
//  3. Broken-version age check (EXISTS on module_version_states_pkey):
//     For the remaining candidate paths (absent from modules and having no
//     status = 0 or retryable >= 500 row), an EXISTS probe for a 4xx row older
//     than ignoredModuleMinAge stops on the very first qualifying row. Unknown
//     modules have no rows in module_version_states (not ignored), and newly
//     failing modules have no row older than ignoredModuleMinAge (not ignored).
func (db *DB) IgnoredDownloadModulePaths(ctx context.Context, modulePaths []string) (_ map[string]bool, err error) {
	defer derrors.WrapStack(&err, "IgnoredDownloadModulePaths(ctx, [%d paths])", len(modulePaths))

	ignored := map[string]bool{}
	if len(modulePaths) == 0 {
		return ignored, nil
	}

	// Step 1: collect all module paths that have an unprocessed (0) or
	// retryable (>= 500, excluding 520/521) version in module_version_states.
	// Using literal range bounds lets PostgreSQL apply exact histogram stats on
	// idx_module_version_states_status and skip bulk 520/521 reprocess rows.
	pending := map[string]bool{}
	const pendingQuery = `
		SELECT DISTINCT module_path
		FROM module_version_states
		WHERE status = 0
		   OR (status >= 500 AND status < 520)
		   OR status > 521
	`
	if err := db.db.RunQuery(ctx, pendingQuery, func(rows *sql.Rows) error {
		var modPath string
		if err := rows.Scan(&modPath); err != nil {
			return err
		}
		pending[modPath] = true
		return nil
	}); err != nil {
		return nil, err
	}

	candidates := make([]string, 0, len(modulePaths))
	seen := make(map[string]bool, len(modulePaths))
	for _, mp := range modulePaths {
		if pending[mp] || seen[mp] {
			continue
		}
		seen[mp] = true
		candidates = append(candidates, mp)
	}
	if len(candidates) == 0 {
		return ignored, nil
	}

	// Steps 2 & 3: eliminate paths present in modules, then check whether at
	// least one 4xx row in module_version_states is older than ignoredModuleMinAge.
	const batchQuery = `
		WITH not_in_modules AS MATERIALIZED (
			SELECT r.module_path
			FROM UNNEST($1::text[]) AS r(module_path)
			WHERE NOT EXISTS (
				SELECT 1 FROM modules m WHERE m.module_path = r.module_path
			)
		)
		SELECT n.module_path
		FROM not_in_modules n
		WHERE EXISTS (
			SELECT 1 FROM module_version_states mvs
			WHERE mvs.module_path = n.module_path
			  AND mvs.status >= 400 AND mvs.status < 500
			  AND COALESCE(mvs.last_processed_at, mvs.created_at) < CURRENT_TIMESTAMP - make_interval(secs => $2)
		)
	`
	collect := func(rows *sql.Rows) error {
		var modPath string
		if err := rows.Scan(&modPath); err != nil {
			return err
		}
		ignored[modPath] = true
		return nil
	}

	minAgeSecs := ignoredModuleMinAge.Seconds()
	for batch := range slices.Chunk(candidates, ignoredModulePathsBatchSize) {
		if err := db.db.RunQuery(ctx, batchQuery, collect, pq.Array(batch), minAgeSecs); err != nil {
			return nil, err
		}
	}
	return ignored, nil
}

// UpsertModuleDownloads inserts or updates download counts in module_downloads.
// Any module paths not already present in the paths table are inserted, and
// missing yearly partitions of module_downloads are created automatically.
// It returns a derrors.InvalidArgument error if any entry has an invalid date
// (or a year outside [1, 9998]) or if infos contains duplicate (ModulePath, Date) pairs.
func (db *DB) UpsertModuleDownloads(ctx context.Context, infos []DownloadInfo) (err error) {
	defer derrors.WrapStack(&err, "UpsertModuleDownloads(ctx, [%d infos])", len(infos))

	if len(infos) == 0 {
		return nil
	}

	type key struct {
		path string
		date civil.Date
	}
	seenKeys := make(map[key]bool, len(infos))
	seenPaths := make(map[string]bool, len(infos))
	seenYears := map[int]bool{}
	paths := make([]string, 0, len(infos))
	var years []int
	for _, info := range infos {
		if !info.Date.IsValid() || info.Date.Year < 1 || info.Date.Year > 9998 {
			return fmt.Errorf("invalid date %s for module %q: %w", info.Date, info.ModulePath, derrors.InvalidArgument)
		}
		k := key{info.ModulePath, info.Date}
		if seenKeys[k] {
			return fmt.Errorf("duplicate entry for module %q on %s: %w", info.ModulePath, info.Date, derrors.InvalidArgument)
		}
		seenKeys[k] = true
		if !seenPaths[info.ModulePath] {
			seenPaths[info.ModulePath] = true
			paths = append(paths, info.ModulePath)
		}
		if !seenYears[info.Date.Year] {
			seenYears[info.Date.Year] = true
			years = append(years, info.Date.Year)
		}
	}
	slices.Sort(years)

	// Ensure partitions exist before inserting paths or rows so a partition
	// creation error does not leave orphaned rows in paths.
	for _, year := range years {
		if err := db.ensureModuleDownloadsPartition(ctx, year); err != nil {
			return err
		}
	}

	// Insert paths first in a separate transaction so locks on the paths table
	// are released before CopyUpsert runs. Without RepeatableRead, upsertPaths
	// can fail to return paths inserted concurrently. For details, see
	// saveModule in insert_module.go and https://golang.org/cl/290269.
	var pathToID map[string]int
	err = db.db.Transact(ctx, sql.LevelRepeatableRead, func(tx *database.DB) error {
		var err error
		pathToID, err = upsertPaths(ctx, tx, paths)
		return err
	})
	if err != nil {
		return err
	}

	return db.db.Transact(ctx, sql.LevelDefault, func(tx *database.DB) error {
		// Reusing row across calls is safe because pgx's CopyFrom encodes each
		// row before requesting the next one.
		row := make([]any, 4)
		src := pgx.CopyFromSlice(len(infos), func(i int) ([]any, error) {
			info := infos[i]
			id, ok := pathToID[info.ModulePath]
			if !ok {
				return nil, fmt.Errorf("no ID for path %q; shouldn't happen", info.ModulePath)
			}
			row[0] = id
			// Pass time.Time to avoid pgx's slow driver.Valuer string fallback in binary COPY.
			row[1] = info.Date.In(time.UTC)
			row[2] = info.Downloads
			row[3] = info.UniqueIPs
			return row, nil
		})
		columns := []string{"module_path_id", "date", "downloads", "unique_ips"}
		conflictColumns := []string{"module_path_id", "date"}
		return tx.CopyUpsert(ctx, "module_downloads", columns, src, conflictColumns, "")
	})
}

// ensureModuleDownloadsPartition ensures that a yearly partition of
// module_downloads exists for year, covering [YYYY-01-01, (YYYY+1)-01-01).
//
// Checking pg_inherits first avoids acquiring any DDL lock on module_downloads
// on the common path where the partition already exists. When a new partition
// must be created, a transaction-scoped advisory lock serializes concurrent
// callers for the same year because PostgreSQL's CREATE TABLE IF NOT EXISTS can
// otherwise race on pg_type_typname_nsp_index.
func (db *DB) ensureModuleDownloadsPartition(ctx context.Context, year int) (err error) {
	defer derrors.WrapStack(&err, "ensureModuleDownloadsPartition(ctx, %d)", year)

	partName := fmt.Sprintf("module_downloads_%04d", year)
	exists, err := hasModuleDownloadsPartition(ctx, db.db, partName)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}

	return db.db.Transact(ctx, sql.LevelDefault, func(tx *database.DB) error {
		if err := lock(ctx, tx, partName); err != nil {
			return err
		}
		exists, err := hasModuleDownloadsPartition(ctx, tx, partName)
		if err != nil {
			return err
		}
		if exists {
			return nil
		}
		stmt := fmt.Sprintf(
			`CREATE TABLE IF NOT EXISTS %s PARTITION OF module_downloads FOR VALUES FROM ('%04d-01-01') TO ('%04d-01-01')`,
			partName, year, year+1,
		)
		if _, err := tx.Exec(ctx, stmt); err != nil {
			return err
		}
		log.Infof(ctx, "created partition %s of module_downloads", partName)
		return nil
	})
}

// hasModuleDownloadsPartition reports whether partName is an existing partition
// of module_downloads.
func hasModuleDownloadsPartition(ctx context.Context, db *database.DB, partName string) (bool, error) {
	var exists bool
	const query = `
		SELECT EXISTS (
			SELECT 1
			FROM pg_inherits i
			JOIN pg_class c ON c.oid = i.inhrelid
			WHERE i.inhparent = 'module_downloads'::regclass
			  AND c.relname = $1
		)
	`
	if err := db.QueryRow(ctx, query, partName).Scan(&exists); err != nil {
		return false, err
	}
	return exists, nil
}

// GetModuleDownloads returns the 30-day download total, rank, and
// weekly download counts for modulePath. When the module has downloads
// within downloadHistoryWeeks ending on the latest processed date,
// Weekly contains that many zero-padded rolling 7-day buckets ordered
// oldest to newest (including weeks before MinDownloadDate); otherwise
// Weekly is nil.
//
// If modulePath is empty, it returns an error wrapping derrors.InvalidArgument.
// If no download data is available, it returns an error wrapping derrors.NotFound.
func (db *DB) GetModuleDownloads(ctx context.Context, modulePath string) (_ *internal.ModuleDownloads, err error) {
	defer derrors.WrapStack(&err, "GetModuleDownloads(ctx, %q)", modulePath)
	defer stats.Elapsed(ctx, "GetModuleDownloads")()

	if modulePath == "" {
		return nil, fmt.Errorf("modulePath cannot be empty: %w", derrors.InvalidArgument)
	}

	var pathID int64
	err = db.db.QueryRow(ctx, `SELECT id FROM paths WHERE path = $1`, modulePath).Scan(&pathID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("no row in paths table: %w", derrors.NotFound)
	}
	if err != nil {
		return nil, err
	}

	endDate, ok, err := db.LatestDownloadDate(ctx)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("no download date: %w", derrors.NotFound)
	}

	res := &internal.ModuleDownloads{}

	// TODO: The rank subquery scans module_downloads_30d on every call. If this is
	// too slow on production data, precompute rank in the module_downloads_30d
	// materialized view using a window function.
	const query30d = `
		SELECT
			d.downloads_30d,
			1 + (SELECT COUNT(*) FROM module_downloads_30d WHERE downloads_30d > d.downloads_30d) AS rank
		FROM module_downloads_30d d
		WHERE d.module_path_id = $1
	`
	err = db.db.QueryRow(ctx, query30d, pathID).Scan(&res.Downloads30d, &res.Rank)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	const totalDays = downloadHistoryWeeks * 7
	startDate := endDate.AddDays(-(totalDays - 1))

	weekly := make([]internal.WeeklyDownloads, downloadHistoryWeeks)
	for i := range downloadHistoryWeeks {
		weekly[i].WeekStart = startDate.AddDays(i * 7).In(time.UTC)
	}

	const historyQuery = `
		SELECT date, downloads
		FROM module_downloads
		WHERE module_path_id = $1 AND date >= $2 AND date <= $3
	`
	hasHistory := false
	err = db.db.RunQuery(ctx, historyQuery, func(rows *sql.Rows) error {
		var (
			d  civil.Date
			dl int64
		)
		if err := rows.Scan(&d, &dl); err != nil {
			return err
		}
		dayOffset := d.DaysSince(startDate)
		if dayOffset >= 0 && dayOffset < totalDays {
			weekIdx := dayOffset / 7
			weekly[weekIdx].Downloads += dl
			if dl > 0 {
				hasHistory = true
			}
		}
		return nil
	}, pathID, startDate.In(time.UTC), endDate.In(time.UTC))
	if err != nil {
		return nil, err
	}
	if hasHistory {
		res.Weekly = weekly
	}
	if res.Rank == 0 && len(res.Weekly) == 0 {
		return nil, fmt.Errorf("no rank or weekly data: %w", derrors.NotFound)
	}
	return res, nil
}
