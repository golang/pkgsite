// Copyright 2023 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package internal

import (
	"context"
	"time"
)

// PostgresDB provides an interface satisfied by *(internal/postgres.DB) so that
// packages in pkgsite can use the database if it exists without needing a
// dependency on the database driver packages.
type PostgresDB interface {
	DataSource

	IsExcluded(ctx context.Context, path, version string) bool
	GetImportedBy(ctx context.Context, pkgPath, modulePath string, start string, limit int) (paths []string, err error)
	GetImportedByCounts(ctx context.Context, pkgPath, modulePath string) (ImportedByCounts, error)
	GetLatestMajorPathForV1Path(ctx context.Context, v1path string) (_ string, _ int, err error)
	GetStdlibPathsWithSuffix(ctx context.Context, suffix string) (paths []string, err error)
	GetSymbolHistory(ctx context.Context, packagePath, modulePath string) (_ *SymbolHistory, err error)
	GetVersionMap(ctx context.Context, modulePath, requestedVersion string) (_ *VersionMap, err error)
	GetVersionMaps(ctx context.Context, paths []string, requestedVersion string) (_ []*VersionMap, err error)
	InsertModule(ctx context.Context, m *Module, lmv *LatestModuleVersions) (isLatest bool, err error)
	UpsertVersionMap(ctx context.Context, vm *VersionMap) (err error)
	GetVersionsForPath(ctx context.Context, path string) ([]*ModuleInfo, error)
	// GetModuleDownloads returns download statistics for the given module.
	// If modulePath is empty, it returns an error wrapping derrors.InvalidArgument.
	// If no download data is available, it returns an error wrapping derrors.NotFound.
	GetModuleDownloads(ctx context.Context, modulePath string) (*ModuleDownloads, error)
}

// WeeklyDownloads holds the download count for a rolling 7-day period starting
// at WeekStart (midnight UTC).
type WeeklyDownloads struct {
	WeekStart time.Time
	Downloads int64
}

// ModuleDownloads holds download statistics for a module.
// The underlying data is best-effort. Some days in the past may
// be missing; these are counted as zeroes.
// Processing may lag, so the last few days may be missing.
type ModuleDownloads struct {
	// Downloads30d is the total downloads in the last 30 days.
	// This is calculated periodically and may lag Weekly.
	// TODO(jba): display this somewhere.
	Downloads30d int64
	// Rank is the 1-based rank of the module by 30-day downloads (0 if unranked).
	// This is also calculated periodically and may lag Weekly.
	// Tied modules share the higher rank.
	Rank int
	// Weekly holds 7-day download buckets ordered oldest to newest, zero-padded
	// (including for weeks before collection began).
	// The last bucket ends on the latest date on which downloads were ingested, inclusive.
	Weekly []WeeklyDownloads
}

// ImportedByCounts contains counts of packages and modules that import a particular package,
// along with the times they were last updated in the DB. A zero time means the count was never
// updated.
type ImportedByCounts struct {
	Packages          int
	PackagesUpdatedAt time.Time
	Modules           int
	ModulesUpdatedAt  time.Time
}
