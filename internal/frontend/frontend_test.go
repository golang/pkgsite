// Copyright 2023 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package frontend

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/safehtml/template"
	"golang.org/x/pkgsite/internal"
	"golang.org/x/pkgsite/internal/api"
	"golang.org/x/pkgsite/internal/config"
	"golang.org/x/pkgsite/internal/cookie"
	"golang.org/x/pkgsite/internal/godoc"
	"golang.org/x/pkgsite/internal/testing/fakedatasource"
	"golang.org/x/pkgsite/internal/testing/sample"
	"golang.org/x/pkgsite/static"
	thirdparty "golang.org/x/pkgsite/third_party"
)

type testModule struct {
	path            string
	redistributable bool
	versions        []string
	packages        []testPackage
}

type testPackage struct {
	name           string
	suffix         string
	readmeContents string
	readmeFilePath string
	docs           []*internal.Documentation
}

func newTestServer(t *testing.T, cacher Cacher) (*Server, http.Handler) {
	t.Helper()

	s, err := NewServer(ServerConfig{
		DataSourceGetter: func(context.Context) internal.DataSource { return fakedatasource.New() },
		TemplateFS:       template.TrustedFSFromEmbed(static.FS),
		// Use the embedded FSs here to make sure they're tested.
		// Integration tests will use the actual directories.
		StaticFS:     static.FS,
		ThirdPartyFS: thirdparty.FS,
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	s.Install(mux.Handle, cacher, nil)

	return s, mux
}

func TestHTMLInjection(t *testing.T) {
	_, handler := newTestServer(t, nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("GET", "/<em>UHOH</em>", nil))
	if strings.Contains(w.Body.String(), "<em>") {
		t.Error("User input was rendered unescaped.")
	}
}

func mustRequest(urlPath string, t *testing.T) *http.Request {
	t.Helper()
	r, err := http.NewRequest(http.MethodGet, "http://localhost"+urlPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestDetailsTTL(t *testing.T) {
	tests := []struct {
		r    *http.Request
		want time.Duration
	}{
		{mustRequest("/host.com/module@v1.2.3/suffix", t), longTTL},
		{mustRequest("/host.com/module/suffix", t), shortTTL},
		{mustRequest("/host.com/module@v1.2.3/suffix?tab=overview", t), longTTL},
		{mustRequest("/host.com/module@v1.2.3/suffix?tab=versions", t), defaultTTL},
		{mustRequest("/host.com/module@v1.2.3/suffix?tab=importedby", t), defaultTTL},
		{
			func() *http.Request {
				r := mustRequest("/host.com/module@v1.2.3/suffix?tab=overview", t)
				r.Header.Set("user-agent",
					"Mozilla/5.0 (compatible; AhrefsBot/7.0; +http://ahrefs.com/robot/)")
				return r
			}(),
			tinyTTL,
		},
	}
	for _, test := range tests {
		if got := detailsTTL(test.r); got != test.want {
			t.Errorf("detailsTTL(%v) = %v, want %v", test.r, got, test.want)
		}
	}
}

func TestAPIDetailsTTL(t *testing.T) {
	tests := []struct {
		r    *http.Request
		want time.Duration
	}{
		{mustRequest("/v1/package/host.com/module?version=v1.2.3", t), longTTL},
		{mustRequest("/v1/module/host.com/module?version=v1.2.3", t), longTTL},
		{mustRequest("/v1/symbols/host.com/module?version=v1.2.3", t), longTTL},
		{mustRequest("/v1/packages/host.com/module?version=v1.2.3", t), longTTL},
		{mustRequest("/v1/package/host.com/module?version=latest", t), shortTTL},
		{mustRequest("/v1/package/host.com/module?version=master", t), shortTTL},
		{mustRequest("/v1/package/host.com/module?version=main", t), shortTTL},
		{mustRequest("/v1/package/net/http?version=dev.boringcrypto", t), shortTTL},
		{mustRequest("/v1/package/host.com/module", t), shortTTL},
		{mustRequest("/v1/versions/host.com/module?version=v1.2.3", t), shortTTL},
		{mustRequest("/v1/imported-by/host.com/module?version=v1.2.3", t), shortTTL},
		{
			func() *http.Request {
				r := mustRequest("/v1/package/host.com/module?version=v1.2.3", t)
				r.Header.Set("user-agent",
					"Mozilla/5.0 (compatible; AhrefsBot/7.0; +http://ahrefs.com/robot/)")
				return r
			}(),
			tinyTTL,
		},
	}
	for _, test := range tests {
		if got := apiDetailsTTL(test.r); got != test.want {
			t.Errorf("apiDetailsTTL(%v) = %v, want %v", test.r, got, test.want)
		}
	}
}

func TestSearchTTL(t *testing.T) {
	tests := []struct {
		isAPI bool
		path  string
		want  time.Duration
	}{
		{false, "/search?q=http", defaultTTL},
		{false, "/search?q=http&m=package", defaultTTL},
		{false, "/search?q=ListenAndServe&m=symbol", symbolSearchTTL},
		{false, "/search?q=New&m=symbol", slowSymbolSearchTTL},
		{true, "/v1/search?q=http", defaultTTL},
		{true, "/v1/search?q=http&symbol=+", defaultTTL},
		{true, "/v1/search?q=http&m=symbol", defaultTTL},
		{true, "/v1/search?q=http&symbol=ListenAndServe", symbolSearchTTL},
		{true, "/v1/search?q=http&symbol=New", slowSymbolSearchTTL},
		{true, "/v1/search?q=http&symbol=+New+", slowSymbolSearchTTL},
		{true, "/v1/search?symbol=client", slowSymbolSearchTTL},
	}
	for _, test := range tests {
		r := mustRequest(test.path, t)
		if got := searchTTL(test.isAPI)(r); got != test.want {
			t.Errorf("searchTTL(%t)(%q) = %v, want %v", test.isAPI, test.path, got, test.want)
		}
	}
}

type fakeCacher map[string][]byte

func (fc fakeCacher) Cache(string, func(*http.Request) time.Duration, []string) func(http.Handler) http.Handler {
	return func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if b, ok := fc[r.URL.String()]; ok {
				w.Write(b)
				return
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			maps.Copy(w.Header(), rec.Header())
			w.WriteHeader(rec.Code)
			w.Write(rec.Body.Bytes())
			if rec.Code == http.StatusOK {
				fc[r.URL.String()] = rec.Body.Bytes()
			}
		})
	}
}

func TestAPICache(t *testing.T) {
	cacher := make(fakeCacher)
	_, handler := newTestServer(t, cacher)

	t.Run("cache miss then hit preserves headers and body", func(t *testing.T) {
		for i := range 2 {
			if i == 1 {
				if _, ok := cacher["/v1/search?q=foo"]; !ok {
					t.Fatal("expected first request to populate cache")
				}
				cacher["/v1/search?q=foo"] = []byte("cached")
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest("GET", "/v1/search?q=foo", nil))
			if got, want := w.Code, http.StatusOK; got != want {
				t.Fatalf("req %d: got status %d, want %d", i, got, want)
			}
			if got, want := w.Header().Get("Content-Type"), "application/json"; got != want {
				t.Errorf("req %d: got Content-Type %q, want %q", i, got, want)
			}
			if got, want := w.Header().Get("Cache-Control"), "public, max-age=3600"; got != want {
				t.Errorf("req %d: got Cache-Control %q, want %q", i, got, want)
			}
			if i == 1 && w.Body.String() != "cached" {
				t.Errorf("got body %q, want %q", w.Body.String(), "cached")
			}
		}
	})

	t.Run("immutable version cache hit sets 3h Cache-Control", func(t *testing.T) {
		cacher["/v1/package/foo?version=v1.2.3"] = []byte("cached-pkg")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", "/v1/package/foo?version=v1.2.3", nil))
		if got, want := w.Code, http.StatusOK; got != want {
			t.Fatalf("got status %d, want %d", got, want)
		}
		if got, want := w.Header().Get("Content-Type"), "application/json"; got != want {
			t.Errorf("got Content-Type %q, want %q", got, want)
		}
		if got, want := w.Header().Get("Cache-Control"), "public, max-age=10800"; got != want {
			t.Errorf("got Cache-Control %q, want %q", got, want)
		}
		if got, want := w.Body.String(), "cached-pkg"; got != want {
			t.Errorf("got body %q, want %q", got, want)
		}
	})

	t.Run("mutable endpoint with version param cache hit sets 1h Cache-Control", func(t *testing.T) {
		cacher["/v1/imported-by/foo?version=v1.2.3"] = []byte("cached-importers")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", "/v1/imported-by/foo?version=v1.2.3", nil))
		if got, want := w.Code, http.StatusOK; got != want {
			t.Fatalf("got status %d, want %d", got, want)
		}
		if got, want := w.Header().Get("Content-Type"), "application/json"; got != want {
			t.Errorf("got Content-Type %q, want %q", got, want)
		}
		if got, want := w.Header().Get("Cache-Control"), "public, max-age=3600"; got != want {
			t.Errorf("got Cache-Control %q, want %q", got, want)
		}
		if got, want := w.Body.String(), "cached-importers"; got != want {
			t.Errorf("got body %q, want %q", got, want)
		}
	})

	t.Run("error response overwrites Cache-Control and is not cached", func(t *testing.T) {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", "/v1/search", nil))
		if got, want := w.Code, http.StatusBadRequest; got != want {
			t.Fatalf("got status %d, want %d", got, want)
		}
		if got, want := w.Header().Get("Cache-Control"), "public, max-age=600"; got != want {
			t.Errorf("got Cache-Control %q, want %q", got, want)
		}
		if _, ok := cacher["/v1/search"]; ok {
			t.Error("expected 400 error response not to be cached")
		}
	})
}

func TestTagRoute(t *testing.T) {
	mustRequest := func(url string) *http.Request {
		req, err := http.NewRequest("GET", url, nil)
		if err != nil {
			t.Fatal(err)
		}
		return req
	}
	tests := []struct {
		route string
		req   *http.Request
		want  string
	}{
		{"/pkg", mustRequest("http://localhost/pkg/foo?tab=versions"), "pkg-versions"},
		{"/", mustRequest("http://localhost/foo?tab=imports"), "imports"},
		{"/search", mustRequest("http://localhost/search?q=net&m=vuln"), "search-vuln"},
		{"/search", mustRequest("http://localhost/search?q=net&m=package"), "search-package"},
		{"/search", mustRequest("http://localhost/search?q=net&m=symbol"), "search-symbol"},
		{"/search", mustRequest("http://localhost/search?q=net"), "search-package"},
	}
	for _, test := range tests {
		t.Run(test.want, func(t *testing.T) {
			if got := TagRoute(test.route, test.req); got != test.want {
				t.Errorf("TagRoute(%q, %v) = %q, want %q", test.route, test.req, got, test.want)
			}
		})
	}
}

func TestInstallFS(t *testing.T) {
	for _, test := range []struct {
		name, path, url string
	}{
		{"unix", "/a dir", "/files/a%20dir/frontend_test.go"},
		{"windows", "C:/a dir", "/files/C:/a%20dir/frontend_test.go"},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, handler := newTestServer(t, nil)
			s.InstallFS(test.path, os.DirFS("."))
			// Request this file.
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest("GET", test.url, nil))
			if w.Code != http.StatusOK {
				t.Errorf("got status code = %d, want %d", w.Code, http.StatusOK)
			}
			if want := "TestInstallFS"; !strings.Contains(w.Body.String(), want) {
				t.Errorf("body does not contain %q", want)
			}
		})
	}
}

func TestAPIDiscoverability(t *testing.T) {
	cacher := fakeCacher{
		"/example.com/pkg":           []byte("<html></html>"),
		"/example.com/pkg?tab=evals": []byte("<html></html>"),
	}
	_, handler := newTestServer(t, cacher)
	searchLink := apiDiscoveryLinkHeader + `, </v1/search?q=foo%3Ebar>; rel="alternate"; type="application/json"`
	tests := []struct {
		method, path, wantLink string
	}{
		{"GET", "/", ""},
		{"GET", "/about", ""},
		{"GET", "/nonexistent.example.com/pkg", ""},
		{"GET", "/search?q=", ""},
		{"GET", "/search?q=foo%3Ebar&m=package", searchLink},
		{"GET", "/search?q=json+Unmarshal&m=symbol", ""},
		{"GET", "/example.com/pkg", apiDiscoveryLinkHeader},
		{"HEAD", "/example.com/pkg", apiDiscoveryLinkHeader},
		{"POST", "/example.com/pkg", ""},
		{"GET", "/example.com/pkg?tab=evals", apiDiscoveryLinkHeader},
	}
	for _, test := range tests {
		for range 2 {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(test.method, test.path, nil))
			if got := w.Header().Get("Link"); got != test.wantLink {
				t.Errorf("%s %s: Link = %q, want %q", test.method, test.path, got, test.wantLink)
			}
			if test.wantLink == "" && strings.Contains(w.Body.String(), `rel="service-desc"`) {
				t.Errorf("%s %s: body unexpectedly links to the API", test.method, test.path)
			}
		}
	}

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("GET", "/search?q=foo", nil))
	for _, want := range []string{
		`<link rel="service-desc" type="text/yaml" href="/v1/openapi.yaml"`,
		`<link rel="service-doc" href="/v1/api"`,
		`<link rel="alternate" type="application/json" href="/v1/search?q=foo"`,
	} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("GET /search?q=foo: body does not contain %s", want)
		}
	}
}

func TestUnitAPIURL(t *testing.T) {
	pkg := &internal.UnitMeta{
		Path:       "golang.org/x/sync/errgroup",
		Name:       "errgroup",
		ModuleInfo: internal.ModuleInfo{ModulePath: "golang.org/x/sync"},
	}
	mod := &internal.UnitMeta{
		Path:       "golang.org/x/mod",
		ModuleInfo: internal.ModuleInfo{ModulePath: "golang.org/x/mod"},
	}
	tests := []struct {
		um           *internal.UnitMeta
		version, tab string
		want         string
	}{
		{pkg, "latest", tabMain, "/v1/package/golang.org/x/sync/errgroup?doc=md"},
		{pkg, "latest", tabImports, "/v1/package/golang.org/x/sync/errgroup?imports=true"},
		{pkg, "latest", tabImportedBy, "/v1/imported-by/golang.org/x/sync/errgroup"},
		{pkg, "v0.10.0", tabLicenses, "/v1/package/golang.org/x/sync/errgroup?licenses=true&version=v0.10.0"},
		{pkg, "v2.2.2+incompatible", tabMain, "/v1/package/golang.org/x/sync/errgroup?doc=md&version=v2.2.2%2Bincompatible"},
		{pkg, "latest", tabEvals, "/v1/package/golang.org/x/sync/errgroup?evals=true"},
		{pkg, "v0.10.0", tabEvals, "/v1/package/golang.org/x/sync/errgroup?evals=true&version=v0.10.0"},
		{mod, "latest", tabEvals, ""},
		{mod, "latest", tabMain, "/v1/packages/golang.org/x/mod"},
		{mod, "latest", tabLicenses, "/v1/module/golang.org/x/mod?licenses=true"},
		{mod, "v0.14.0", tabVersions, "/v1/versions/golang.org/x/mod"},
	}
	for _, test := range tests {
		if got := unitAPIURL(test.um, test.version, test.tab); got != test.want {
			t.Errorf("unitAPIURL(%q, %q, %q) = %q, want %q", test.um.Path, test.version, test.tab, got, test.want)
		}
	}
}

func TestSearchAPIURL(t *testing.T) {
	tests := []struct {
		query, want string
	}{
		{"q=foo&limit=50", "/v1/search?limit=50&q=foo"},
		{"q=Unmarshal&m=package", "/v1/search?q=Unmarshal"},
		{"q=Unmarshal", ""},
		{"q=json.Unmarshal", ""},
		{"q=foo&m=symbol&limit=50", ""},
		{"q=%23Unmarshal", ""},
		{"q=%23+json", ""},
		{"q=%23unmarshal+json", "/v1/search?q=json&symbol=unmarshal"},
		{"q=%23unmarshal+json&limit=50", "/v1/search?limit=50&q=json&symbol=unmarshal"},
		{"q=json+%23unmarshal", "/v1/search?q=json&symbol=unmarshal"},
		{"q=%23yaml+yaml", "/v1/search?q=yaml&symbol=yaml"},
		{"q=json+Unmarshal&m=symbol", ""},
		{"q=%23json+%23Unmarshal", ""},
		{"q=", ""},
	}
	for _, test := range tests {
		r := httptest.NewRequest("GET", "/search?"+test.query, nil)
		if got := searchAPIURL(r); got != test.want {
			t.Errorf("searchAPIURL(%q) = %q, want %q", test.query, got, test.want)
		}
	}
}

func TestAPIRedirect(t *testing.T) {
	_, handler := newTestServer(t, nil)

	for _, tc := range []struct {
		name     string
		path     string
		wantCode int
		wantLoc  string
	}{
		{"redirect /api", "/api", http.StatusFound, "/v1/api"},
		{"redirect /api/", "/api/", http.StatusFound, "/v1/api"},
		{"redirect /v1", "/v1", http.StatusFound, "/v1/api"},
		{"redirect /v1/", "/v1/", http.StatusFound, "/v1/api"},
		{"redirect /v1beta", "/v1beta", http.StatusMovedPermanently, "/v1/api"},
		{"redirect /v1beta/", "/v1beta/", http.StatusMovedPermanently, "/v1/api"},
		{"redirect /v1beta/ path", "/v1beta/moo", http.StatusMovedPermanently, "/v1/moo"},
		{"redirect /v1beta/ path with query", "/v1beta/search?q=uuid&limit=25", http.StatusMovedPermanently, "/v1/search?q=uuid&limit=25"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
			if w.Code != tc.wantCode {
				t.Errorf("got status code = %d, want %d", w.Code, tc.wantCode)
			}
			if got := w.Header().Get("Location"); got != tc.wantLoc {
				t.Errorf("got Location = %q, want %q", got, tc.wantLoc)
			}
		})
	}
}

func TestAPIUnknownEndpoint(t *testing.T) {
	_, handler := newTestServer(t, nil)
	for _, tc := range []struct {
		method, path string
	}{
		{"GET", "/v1/moo"},
		{"GET", "/api/search"},
		{"GET", "/api/v1/package/foo"},
		{"POST", "/api/"},
		{"POST", "/v1/"},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
			if got, want := w.Code, http.StatusBadRequest; got != want {
				t.Errorf("%s %q status = %d, want %d", tc.method, tc.path, got, want)
			}
			var bodyErr api.Error
			if err := json.Unmarshal(w.Body.Bytes(), &bodyErr); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(strings.ToLower(bodyErr.Message), "unknown") {
				t.Errorf("%s %q error message = %q, want substring 'unknown'", tc.method, tc.path, bodyErr.Message)
			}
		})
	}
}

func TestDeprecatedPackageBanner(t *testing.T) {
	tests := []struct {
		name              string
		pkgName           string
		modDeprecated     bool
		modDepComment     string
		isRedistributable bool
		src               string
		wantBanner        bool
		wantSubstrings    []string
		notWantSubstrings []string
	}{
		{
			name:              "deprecated package in non-deprecated module",
			pkgName:           "old",
			isRedistributable: true,
			src: `// Package old is deprecated.
//
// Deprecated: Use [io] instead.
package old

import _ "io"

func F() {}
`,
			wantBanner:     true,
			wantSubstrings: []string{"go-Message go-Message--warning", "<strong>Deprecated</strong><strong>:</strong>", `Use <a href="/io">io</a> instead.`},
		},
		{
			name:              "deprecated module with empty notice",
			pkgName:           "active",
			modDeprecated:     true,
			modDepComment:     "",
			isRedistributable: true,
			src: `// Package active is in a deprecated module.
package active

func F() {}
`,
			wantBanner:        true,
			wantSubstrings:    []string{"go-Message go-Message--warning", "<strong>Deprecated</strong>"},
			notWantSubstrings: []string{"<strong>Deprecated</strong><strong>:</strong>"},
		},
		{
			name:              "bare Deprecated line in package doc is not deprecated",
			pkgName:           "old",
			isRedistributable: true,
			src: `// Package old has a bare Deprecated line.
//
// Deprecated: 
package old

func F() {}
`,
			wantBanner: false,
		},
		{
			name:              "non-deprecated package in non-deprecated module",
			pkgName:           "active",
			isRedistributable: true,
			src: `// Package active is not deprecated.
package active

func F() {}
`,
			wantBanner: false,
		},
		{
			name:              "deprecated module with non-deprecated package",
			pkgName:           "active",
			modDeprecated:     true,
			modDepComment:     "use v2",
			isRedistributable: true,
			src: `// Package active is in a deprecated module.
package active

func F() {}
`,
			wantBanner:     true,
			wantSubstrings: []string{"go-Message go-Message--warning", "<strong>Deprecated</strong><strong>:</strong>", "use v2"},
		},
		{
			name:              "both module and package deprecated shows module notice",
			pkgName:           "old",
			modDeprecated:     true,
			modDepComment:     "module notice",
			isRedistributable: true,
			src: `// Package old is deprecated.
//
// Deprecated: package notice
package old

func F() {}
`,
			wantBanner:     true,
			wantSubstrings: []string{"go-Message go-Message--warning", "module notice"},
		},
		{
			name:              "non-redistributable deprecated package hides package banner",
			pkgName:           "old",
			isRedistributable: false,
			src: `// Package old is deprecated.
//
// Deprecated: secret notice
package old

func F() {}
`,
			wantBanner:        false,
			notWantSubstrings: []string{"secret notice"},
		},
		{
			name:              "deprecated command",
			pkgName:           "main",
			isRedistributable: true,
			src: `// Command tool is deprecated.
//
// Deprecated: Use newtool instead.
package main

func main() {}
`,
			wantBanner:     true,
			wantSubstrings: []string{"go-Message go-Message--warning", "Use newtool instead."},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fds := fakedatasource.New()
			mod := sample.Module("example.com/mod", "v1.0.0", "pkg")
			mod.Deprecated = tt.modDeprecated
			mod.DeprecationComment = tt.modDepComment
			mod.IsRedistributable = tt.isRedistributable

			docPkg := parseTestPackage(t, map[string]string{"doc.go": tt.src})
			srcBytes, err := docPkg.Encode(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for _, u := range mod.Units {
				u.Deprecated = tt.modDeprecated
				u.DeprecationComment = tt.modDepComment
				u.IsRedistributable = tt.isRedistributable
				if u.Path == "example.com/mod/pkg" {
					u.Name = tt.pkgName
					u.Documentation = []*internal.Documentation{{
						GOOS:     internal.All,
						GOARCH:   internal.All,
						Synopsis: "synopsis",
						Source:   srcBytes,
					}}
				}
			}
			fds.MustInsertModule(t, mod)

			s, err := NewServer(ServerConfig{
				DataSourceGetter: func(context.Context) internal.DataSource { return fds },
				TemplateFS:       template.TrustedFSFromEmbed(static.FS),
				StaticFS:         static.FS,
				ThirdPartyFS:     thirdparty.FS,
				HTTPClient: &http.Client{
					Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
						return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody}, nil
					}),
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			mux := http.NewServeMux()
			s.Install(mux.Handle, nil, nil)

			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest("GET", "/example.com/mod/pkg", nil))
			if w.Code != http.StatusOK {
				t.Fatalf("GET /example.com/mod/pkg: status = %d, want %d\n%s", w.Code, http.StatusOK, w.Body.String())
			}
			body := w.Body.String()
			gotBanner := strings.Contains(body, "go-Message go-Message--warning")
			if gotBanner != tt.wantBanner {
				t.Errorf("warning banner present = %t, want %t", gotBanner, tt.wantBanner)
			}
			if tt.wantBanner && strings.Count(body, "go-Message go-Message--warning") != 1 {
				t.Errorf("got %d warning banners, want 1", strings.Count(body, "go-Message go-Message--warning"))
			}
			for _, sub := range tt.wantSubstrings {
				if !strings.Contains(body, sub) {
					t.Errorf("body missing %q", sub)
				}
			}
			for _, sub := range tt.notWantSubstrings {
				if strings.Contains(body, sub) {
					t.Errorf("body unexpectedly contains %q", sub)
				}
			}
		})
	}
}

func TestStaticCacheHeaders(t *testing.T) {
	_, handler := newTestServer(t, nil)

	tests := []struct {
		name     string
		method   string
		path     string
		wantCode int
		wantCC   string
	}{
		{"versioned static asset", http.MethodGet, "/static/shared/icon/favicon.ico?version=2026-12-11", http.StatusOK, cacheControlStaticVersioned},
		{"versioned static asset HEAD", http.MethodHead, "/static/shared/icon/favicon.ico?version=2026-12-11", http.StatusOK, cacheControlStaticVersioned},
		{"unversioned static asset", http.MethodGet, "/static/shared/icon/favicon.ico", http.StatusOK, cacheControlStatic},
		{"blank version treated as unversioned", http.MethodGet, "/static/shared/icon/favicon.ico?version=+", http.StatusOK, cacheControlStatic},
		{"missing static asset gets no-store", http.MethodGet, "/static/does-not-exist.css?version=2026-12-11", http.StatusNotFound, cacheControlNoStore},
		{"directory redirect not cached", http.MethodGet, "/static/shared/icon", http.StatusMovedPermanently, ""},
		{"third_party asset", http.MethodGet, "/third_party/dialog-polyfill/dialog-polyfill.js", http.StatusOK, cacheControlStatic},
		{"third_party ignores version param", http.MethodGet, "/third_party/dialog-polyfill/dialog-polyfill.js?version=1", http.StatusOK, cacheControlStatic},
		{"favicon", http.MethodGet, "/favicon.ico", http.StatusOK, cacheControlStatic},
		{"robots.txt", http.MethodGet, "/robots.txt", http.StatusOK, cacheControlStatic},
		{"opensearch.xml", http.MethodGet, "/opensearch.xml", http.StatusOK, cacheControlStatic},
		{"openapi.yaml", http.MethodGet, "/v1/openapi.yaml", http.StatusOK, cacheControlStatic},
		{"badge svg", http.MethodGet, "/badge/net/http.svg", http.StatusOK, cacheControlStatic},
		{"POST to static route uncached", http.MethodPost, "/robots.txt", http.StatusOK, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
			if got := w.Code; got != tc.wantCode {
				t.Fatalf("%s %s: status = %d, want %d", tc.method, tc.path, got, tc.wantCode)
			}
			if got := w.Header().Get("Cache-Control"); got != tc.wantCC {
				t.Errorf("%s %s: Cache-Control = %q, want %q", tc.method, tc.path, got, tc.wantCC)
			}
		})
	}
}

func TestNoStoreHeaders(t *testing.T) {
	fds := fakedatasource.New()
	fds.MustInsertModule(t, sample.Module("example.com/mod", "v1.0.0", "pkg"))

	s, err := NewServer(ServerConfig{
		DataSourceGetter: func(context.Context) internal.DataSource { return fds },
		TemplateFS:       template.TrustedFSFromEmbed(static.FS),
		StaticFS:         static.FS,
		ThirdPartyFS:     thirdparty.FS,
		HTTPClient: &http.Client{
			Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody}, nil
			}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	s.Install(mux.Handle, nil, nil)

	tests := []struct {
		name     string
		path     string
		cookie   *http.Cookie
		wantCode int
	}{
		{"400 error page", "/<em>bad</em>", nil, http.StatusBadRequest},
		{"_ah warmup", "/_ah/warmup", nil, http.StatusOK},
		{"debug endpoint", "/_debug/info", nil, http.StatusNotFound},
		{
			"AlternativeModuleFlash cookie",
			"/example.com/mod/pkg",
			&http.Cookie{
				Name:  cookie.AlternativeModuleFlash,
				Value: base64.URLEncoding.EncodeToString([]byte("alt.example.com/mod")),
			},
			http.StatusOK,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, tc.path, nil)
			if tc.cookie != nil {
				r.AddCookie(tc.cookie)
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if got := w.Code; got != tc.wantCode {
				t.Fatalf("status = %d, want %d", got, tc.wantCode)
			}
			if got := w.Header().Get("Cache-Control"); got != cacheControlNoStore {
				t.Errorf("Cache-Control = %q, want %q", got, cacheControlNoStore)
			}
		})
	}

	t.Run("panic handler", func(t *testing.T) {
		ph, err := s.PanicHandler()
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		ph.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		if got, want := w.Code, http.StatusInternalServerError; got != want {
			t.Fatalf("status = %d, want %d", got, want)
		}
		if got := w.Header().Get("Cache-Control"); got != cacheControlNoStore {
			t.Errorf("Cache-Control = %q, want %q", got, cacheControlNoStore)
		}
	})
}

func TestHTMLDetailsCacheControl(t *testing.T) {
	tests := []struct {
		path string
		want string
	}{
		{"/", cacheControlHTMLMutable},
		{"/example.com/mod/pkg", cacheControlHTMLMutable},
		{"/example.com/mod@v1.2.3/pkg", cacheControlHTMLImmutable},
		{"/example.com/mod@v1.2.3/pkg?tab=+imports+", cacheControlHTMLImmutable},
		{"/example.com/mod@v1.2.3/pkg?tab=versions", cacheControlHTMLMutable},
		{"/example.com/mod@master/pkg", cacheControlHTMLMutable},
		{"/net/http@go1.23.0", cacheControlHTMLImmutable},
		{"/net/http@master", cacheControlHTMLMutable},
	}
	for _, tc := range tests {
		if got := htmlDetailsCacheControl(mustRequest(tc.path, t)); got != tc.want {
			t.Errorf("htmlDetailsCacheControl(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}

func TestHTMLCacheHeaders(t *testing.T) {
	s, _ := newTestServer(t, nil)
	cacher := fakeCacher{
		"/example.com/mod@v1.0.0/pkg": []byte("<html>pinned</html>"),
		"/vuln/":                      []byte("<html>vulns</html>"),
	}
	mux := http.NewServeMux()
	s.Install(mux.Handle, cacher, []string{"valid-bypass-token"})

	// Verify miss then hit on "/" both emit Cache-Control and sniff Content-Type.
	for i := range 2 {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		res := w.Result()
		if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != cacheControlHTMLMutable || res.Header.Get("Content-Type") != "text/html; charset=utf-8" {
			t.Fatalf("req %d: status=%d Cache-Control=%q Content-Type=%q", i, res.StatusCode, res.Header.Get("Cache-Control"), res.Header.Get("Content-Type"))
		}
		if _, ok := cacher["/"]; !ok {
			t.Fatal("expected cache to be populated")
		}
	}

	tests := []struct {
		name     string
		path     string
		setup    func(*http.Request)
		wantCode int
		wantCC   string
	}{
		{"about", "/about", nil, http.StatusOK, cacheControlHTMLMutable},
		{"badge html", "/badge/", nil, http.StatusOK, cacheControlHTMLMutable},
		{"badge svg keeps static ttl", "/badge/net/http.svg", nil, http.StatusOK, cacheControlStatic},
		{"search", "/search?q=pkg", nil, http.StatusOK, cacheControlHTMLMutable},
		{"pinned detail hit", "/example.com/mod@v1.0.0/pkg", nil, http.StatusOK, cacheControlHTMLImmutable},
		{"vuln hit", "/vuln/", nil, http.StatusOK, cacheControlHTMLMutable},
		{"vuln error", "/vuln/list", nil, http.StatusFailedDependency, cacheControlNoStore},
		{"redirect uncached", "/search", nil, http.StatusFound, ""},
		{"experiment bypass", "/about?experiment=vector-search", nil, http.StatusOK, cacheControlNoStore},
		{"flash cookie bypass", "/", func(r *http.Request) { r.AddCookie(&http.Cookie{Name: cookie.AlternativeModuleFlash, Value: "x"}) }, http.StatusOK, cacheControlNoStore},
		{"authorized bypass", "/", func(r *http.Request) { r.Header.Set(config.BypassCacheAuthHeader, "valid-bypass-token") }, http.StatusOK, cacheControlNoStore},
		{"unauthorized bypass", "/", func(r *http.Request) { r.Header.Set(config.BypassCacheAuthHeader, "invalid") }, http.StatusOK, cacheControlHTMLMutable},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, tc.path, nil)
			if tc.setup != nil {
				tc.setup(r)
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if w.Code != tc.wantCode {
				t.Fatalf("GET %s: status = %d, want %d", tc.path, w.Code, tc.wantCode)
			}
			if got := w.Header().Get("Cache-Control"); got != tc.wantCC {
				t.Errorf("GET %s: Cache-Control = %q, want %q", tc.path, got, tc.wantCC)
			}
		})
	}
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
