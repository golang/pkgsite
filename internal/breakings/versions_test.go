// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package breakings

import (
	"context"
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"
	"golang.org/x/pkgsite/internal"
	"golang.org/x/pkgsite/internal/testing/fakedatasource"
	"golang.org/x/pkgsite/internal/testing/sample"
	"golang.org/x/pkgsite/internal/version"
)

// errDataSource is a DataSource whose GetPathVersions method always fails
// with err.
type errDataSource struct {
	internal.DataSource
	err error
}

func (ds errDataSource) GetPathVersions(context.Context, string, string, int, ...version.Type) ([]*internal.ModuleInfo, string, error) {
	return nil, "", ds.err
}

func TestIsInternal(t *testing.T) {
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"", false},
		{"internal", true},
		{"example.com/m", false},
		{"example.com/m/internal", true},
		{"example.com/m/internal/p", true},
		{"example.com/m/a/internal/b", true},
		{"example.com/m/internals", false},
		{"example.com/m/internalize/p", false},
		{"example.com/m/notinternal/p", false},
		{"example.com/m/myinternal", false},
	} {
		if got := IsInternal(tc.path); got != tc.want {
			t.Errorf("IsInternal(%q) = %t, want %t", tc.path, got, tc.want)
		}
	}
}

func TestSameMajor(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"", "", false},
		{"not-semver", "not-semver", false},
		{"v1.0.0", "not-semver", false},
		{"v1.0.0", "v1.2.3", true},
		{"v1.0.0", "v2.0.0", false},
		{"v1.0.0", "v2.0.0+incompatible", false},
		{"v2.0.0+incompatible", "v2.1.0+incompatible", true},
		{"v2.0.0+incompatible", "v3.0.0+incompatible", false},
	} {
		if got := SameMajor(tc.a, tc.b); got != tc.want {
			t.Errorf("SameMajor(%q, %q) = %t, want %t", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestHasSameMajorNeighbor(t *testing.T) {
	versions := []string{"v1.0.0", "v1.1.0", "v2.0.0+incompatible", "v3.0.0+incompatible", "v3.1.0+incompatible"}
	want := []bool{true, true, false, true, true}
	for i, w := range want {
		if got := HasSameMajorNeighbor(versions, i); got != w {
			t.Errorf("HasSameMajorNeighbor(%v, %d) = %t, want %t", versions, i, got, w)
		}
	}
	if got := HasSameMajorNeighbor([]string{"v1.0.0"}, 0); got {
		t.Errorf("HasSameMajorNeighbor([v1.0.0], 0) = true, want false")
	}
}

func TestHasComparableVersions(t *testing.T) {
	for _, tc := range []struct {
		vers []string
		want bool
	}{
		{nil, false},
		{[]string{"v1.0.0"}, false},
		{[]string{"v1.0.0", "v2.0.0+incompatible", "v3.0.0+incompatible"}, false},
		{[]string{"v1.0.0", "v1.1.0"}, true},
		{[]string{"v1.0.0", "v2.0.0+incompatible", "v2.1.0+incompatible"}, true},
		{[]string{"v1.3.0", "v2.0.0+incompatible", "v2.1.0+incompatible"}, true},
	} {
		if got := HasComparableVersions(tc.vers); got != tc.want {
			t.Errorf("HasComparableVersions(%v) = %t, want %t", tc.vers, got, tc.want)
		}
	}
}

func TestFilterBreakableVersions(t *testing.T) {
	const modPath = "example.com/m"

	makeInfos := func(modPath string, lmv *internal.LatestModuleVersions, infos []*internal.ModuleInfo) []*internal.ModuleInfo {
		res := make([]*internal.ModuleInfo, len(infos))
		for i, mi := range infos {
			c := *mi
			if c.ModulePath == "" {
				c.ModulePath = modPath
			}
			if lmv != nil {
				lmv.PopulateModuleInfo(&c)
			}
			res[i] = &c
		}
		return res
	}
	versNoGoMod := func(vs ...string) []*internal.ModuleInfo {
		res := make([]*internal.ModuleInfo, len(vs))
		for i, v := range vs {
			res[i] = &internal.ModuleInfo{ModulePath: modPath, Version: v}
		}
		return res
	}

	t.Run("basic filtering sorting and dedup", func(t *testing.T) {
		infos := []*internal.ModuleInfo{
			{ModulePath: modPath, Version: ""},
			{ModulePath: modPath, Version: "not-semver"},
			{ModulePath: modPath, Version: "v0.1.0"},
			{ModulePath: modPath, Version: "v0.37.2"},
			{ModulePath: modPath, Version: "v3.0.0+incompatible"},
			{ModulePath: modPath, Version: "v1.2.0"},
			{ModulePath: modPath, Version: "v1.0.0"},
			{ModulePath: modPath, Version: "v1.1.0", Retracted: true},
			{ModulePath: modPath, Version: "v1.2.0"},
			{ModulePath: modPath, Version: "v1.3.0-beta.1"},
			{ModulePath: modPath, Version: "v2.5.0+incompatible", Retracted: true},
			{ModulePath: modPath, Version: "v3.1.0-rc.1+incompatible"},
			{ModulePath: modPath, Version: "v4.0.0-pre"},
			{ModulePath: "example.com/m/v2", Version: "v2.0.0", HasGoMod: true},
		}
		nrel, got := filterBreakableVersions(infos, modPath)
		if nrel != 8 {
			t.Errorf("numRelease = %d, want 8", nrel)
		}
		want := []string{"v1.0.0", "v1.2.0", "v3.0.0+incompatible"}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("filterBreakableVersions mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("go.mod adoption at v1 drops incompatible", func(t *testing.T) {
		infos := []*internal.ModuleInfo{
			{ModulePath: modPath, Version: "v2.0.0+incompatible", HasGoMod: false},
			{ModulePath: modPath, Version: "v2.1.0+incompatible", HasGoMod: false},
			{ModulePath: modPath, Version: "v1.0.0", HasGoMod: false},
			{ModulePath: modPath, Version: "v1.1.0", HasGoMod: true},
		}
		nrel, got := filterBreakableVersions(infos, modPath)
		if nrel != len(infos) {
			t.Errorf("numRelease = %d, want %d", nrel, len(infos))
		}
		want := []string{"v1.0.0", "v1.1.0"}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("filterBreakableVersions mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("go.mod adoption at v0 drops incompatible", func(t *testing.T) {
		infos := []*internal.ModuleInfo{
			{ModulePath: modPath, Version: "v0.37.2", HasGoMod: true},
			{ModulePath: modPath, Version: "v2.0.0+incompatible", HasGoMod: false},
			{ModulePath: modPath, Version: "v2.1.0+incompatible", HasGoMod: false},
		}
		nrel, got := filterBreakableVersions(infos, modPath)
		if nrel != len(infos) {
			t.Errorf("numRelease = %d, want %d", nrel, len(infos))
		}
		if got != nil {
			t.Errorf("filterBreakableVersions = %v, want nil", got)
		}
	})

	t.Run("retracted go.mod release does not drop incompatible", func(t *testing.T) {
		infos := []*internal.ModuleInfo{
			{ModulePath: modPath, Version: "v1.0.0", HasGoMod: false},
			{ModulePath: modPath, Version: "v1.1.0", HasGoMod: true, Retracted: true},
			{ModulePath: modPath, Version: "v2.0.0+incompatible", HasGoMod: false},
		}
		_, got := filterBreakableVersions(infos, modPath)
		want := []string{"v1.0.0", "v2.0.0+incompatible"}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("filterBreakableVersions mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("invalid and prerelease with go.mod do not drop incompatible", func(t *testing.T) {
		infos := []*internal.ModuleInfo{
			{ModulePath: modPath, Version: "not-semver", HasGoMod: true},
			{ModulePath: modPath, Version: "v1.1.0-beta.1", HasGoMod: true},
			{ModulePath: modPath, Version: "v1.0.0", HasGoMod: false},
			{ModulePath: modPath, Version: "v2.0.0+incompatible", HasGoMod: false},
		}
		_, got := filterBreakableVersions(infos, modPath)
		want := []string{"v1.0.0", "v2.0.0+incompatible"}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("filterBreakableVersions mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("no compatible versions keeps incompatible", func(t *testing.T) {
		infos := []*internal.ModuleInfo{
			{ModulePath: modPath, Version: "v2.1.0+incompatible", HasGoMod: false},
			{ModulePath: modPath, Version: "v2.0.0+incompatible", HasGoMod: false},
		}
		_, got := filterBreakableVersions(infos, modPath)
		want := []string{"v2.0.0+incompatible", "v2.1.0+incompatible"}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("filterBreakableVersions mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("retractions via LatestModuleVersions", func(t *testing.T) {
		goMod := `module example.com/m

retract (
	v1.1.0 // bad release
	[v1.4.0, v1.5.2]
	[v2.0.0-alpha.1+incompatible, v2.9.9+incompatible]
)
`
		lmv, err := internal.NewLatestModuleVersions(modPath, "v1.5.2", "v1.2.0", "v1.2.0", []byte(goMod))
		if err != nil {
			t.Fatal(err)
		}
		raw := versNoGoMod(
			"",
			"not-semver",
			"v0.1.0",
			"v0.37.2",
			"v1.0.0",
			"v1.1.0",
			"v1.2.0",
			"v1.2.0",
			"v1.3.0-beta.1",
			"v1.4.0",
			"v1.5.2",
			"v2.0.0+incompatible",
			"v2.5.0+incompatible",
			"v3.0.0+incompatible",
			"v3.1.0-rc.1+incompatible",
			"v4.0.0-pre",
		)
		infos := append(makeInfos(modPath, lmv, raw), &internal.ModuleInfo{
			ModulePath: "example.com/m/v2",
			Version:    "v2.0.0",
			HasGoMod:   true,
		})
		nrel, got := filterBreakableVersions(infos, modPath)
		if nrel != 11 {
			t.Errorf("numRelease = %d, want 11", nrel)
		}
		want := []string{"v1.0.0", "v1.2.0", "v3.0.0+incompatible"}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("go.mod adoption with LatestModuleVersions", func(t *testing.T) {
		goMod := `module example.com/m

retract v1.1.0
`
		lmv, err := internal.NewLatestModuleVersions(modPath, "v1.2.0", "v1.2.0", "v1.2.0", []byte(goMod))
		if err != nil {
			t.Fatal(err)
		}
		raw := []*internal.ModuleInfo{
			{Version: "v1.0.0", HasGoMod: false},
			{Version: "v1.1.0", HasGoMod: true},
			{Version: "v1.2.0", HasGoMod: true},
			{Version: "v2.0.0+incompatible", HasGoMod: false},
			{Version: "v2.1.0+incompatible", HasGoMod: false},
		}
		nrel, got := filterBreakableVersions(makeInfos(modPath, lmv, raw), modPath)
		if nrel != len(raw) {
			t.Errorf("numRelease = %d, want %d", nrel, len(raw))
		}
		want := []string{"v1.0.0", "v1.2.0"}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("nil lmv", func(t *testing.T) {
		infos := makeInfos(modPath, nil, versNoGoMod("v0.1.0", "v2.0.0+incompatible", "v1.0.0"))
		nrel, got := filterBreakableVersions(infos, modPath)
		if nrel != 3 {
			t.Errorf("numRelease = %d, want 3", nrel)
		}
		want := []string{"v1.0.0", "v2.0.0+incompatible"}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("all retracted", func(t *testing.T) {
		goMod := `module k8s.io/client-go

retract (
	[v1.4.0, v1.5.2]
	[v2.0.0-alpha.1+incompatible, v12.0.0+incompatible]
)
`
		lmv, err := internal.NewLatestModuleVersions("k8s.io/client-go", "v1.5.2", "v0.37.2", "v0.37.2", []byte(goMod))
		if err != nil {
			t.Fatal(err)
		}
		raw := []*internal.ModuleInfo{
			{Version: "v0.37.2"},
			{Version: "v1.4.0"},
			{Version: "v1.5.0"},
			{Version: "v1.5.2"},
			{Version: "v2.0.0+incompatible"},
			{Version: "v11.0.0+incompatible"},
		}
		if _, got := filterBreakableVersions(makeInfos("k8s.io/client-go", lmv, raw), "k8s.io/client-go"); len(got) != 0 {
			t.Errorf("filterBreakableVersions(k8s.io/client-go) = %v, want empty", got)
		}

		rawWithLive := append(raw,
			&internal.ModuleInfo{Version: "v13.0.0+incompatible"},
			&internal.ModuleInfo{Version: "v1.3.0"},
		)
		_, got := filterBreakableVersions(makeInfos("k8s.io/client-go", lmv, rawWithLive), "k8s.io/client-go")
		want := []string{"v1.3.0", "v13.0.0+incompatible"}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("mismatch (-want +got):\n%s", diff)
		}
		if HasComparableVersions(got) {
			t.Errorf("HasComparableVersions(%v) = true, want false", got)
		}

		// When v0.37.2 has a go.mod file and no higher compatible version is
		// live, superseded +incompatible versions are dropped even if un-retracted.
		rawWithGoModV0 := []*internal.ModuleInfo{
			{Version: "v0.37.2", HasGoMod: true},
			{Version: "v1.4.0", HasGoMod: false},
			{Version: "v13.0.0+incompatible", HasGoMod: false},
		}
		if _, got := filterBreakableVersions(makeInfos("k8s.io/client-go", lmv, rawWithGoModV0), "k8s.io/client-go"); len(got) != 0 {
			t.Errorf("filterBreakableVersions(with go.mod v0) = %v, want empty", got)
		}
	})
}

func TestBreakableVersions(t *testing.T) {
	ctx := t.Context()
	fds := fakedatasource.New()

	insert := func(modPath, ver string, hasGoMod, retracted bool, suffixes ...string) {
		t.Helper()
		m := sample.Module(modPath, ver, suffixes...)
		m.HasGoMod = hasGoMod
		m.Retracted = retracted
		fds.MustInsertModule(t, m)
	}

	insert("m.com", "v0.1.0", true, false, "p")
	insert("m.com", "v1.0.0-alpha.1", true, false, "p")
	insert("m.com", "v1.0.0", true, false, "p")
	insert("m.com", "v1.1.0", true, true, "p")
	insert("m.com", "v1.2.0", true, false, "p", "q")
	insert("m.com", "v2.0.0+incompatible", false, false, "p")
	insert("m.com/v2", "v2.0.0", true, false, "p")

	for _, tc := range []struct {
		name             string
		path, modulePath string
		wantNumRelease   int
		want             []string
	}{
		{
			// Querying the module path sees all 5 release versions of m.com
			// (v0.1.0, v1.0.0, v1.1.0, v1.2.0, v2.0.0+incompatible), with
			// v1.0.0 and v1.2.0 breakable (v2.0.0+incompatible dropped due to
			// HasGoMod on v1.2.0).
			name:           "module path",
			path:           "m.com",
			modulePath:     "m.com",
			wantNumRelease: 5,
			want:           []string{"v1.0.0", "v1.2.0"},
		},
		{
			// Querying a package added in v1.2.0 sees only that release version.
			name:           "package added later",
			path:           "m.com/q",
			modulePath:     "m.com",
			wantNumRelease: 1,
			want:           []string{"v1.2.0"},
		},
		{
			// A path that is in no module has no versions.
			name:       "missing path",
			path:       "missing.com/p",
			modulePath: "missing.com",
		},
		{
			// A package that is missing from an existing module has no versions.
			name:       "missing package",
			path:       "m.com/missing",
			modulePath: "m.com",
		},
		{
			// The path exists, but none of its versions belong to the module.
			name:       "missing module",
			path:       "m.com/p",
			modulePath: "missing.com",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nrel, got, err := BreakableVersions(ctx, fds, tc.path, tc.modulePath)
			if err != nil {
				t.Fatal(err)
			}
			if nrel != tc.wantNumRelease {
				t.Errorf("numRelease = %d, want %d", nrel, tc.wantNumRelease)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("mismatch (-want +got):\n%s", diff)
			}
		})
	}

	t.Run("data source error", func(t *testing.T) {
		wantErr := errors.New("GetPathVersions failed")
		nrel, got, err := BreakableVersions(ctx, errDataSource{err: wantErr}, "m.com/p", "m.com")
		if !errors.Is(err, wantErr) {
			t.Errorf("err = %v, want %v", err, wantErr)
		}
		if nrel != 0 || got != nil {
			t.Errorf("got (%d, %v), want (0, nil)", nrel, got)
		}
	})
}
