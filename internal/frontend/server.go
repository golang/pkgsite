// Copyright 2019 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package frontend provides functionality for running the pkg.go.dev site.
package frontend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	hpprof "net/http/pprof"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/safehtml/template"
	"golang.org/x/pkgsite/internal"
	"golang.org/x/pkgsite/internal/api"
	"golang.org/x/pkgsite/internal/config"
	"golang.org/x/pkgsite/internal/cookie"
	"golang.org/x/pkgsite/internal/derrors"
	"golang.org/x/pkgsite/internal/experiment"
	pagepkg "golang.org/x/pkgsite/internal/frontend/page"
	"golang.org/x/pkgsite/internal/frontend/serrors"
	"golang.org/x/pkgsite/internal/frontend/templates"
	"golang.org/x/pkgsite/internal/frontend/urlinfo"
	"golang.org/x/pkgsite/internal/godoc/dochtml"
	"golang.org/x/pkgsite/internal/licenses"
	"golang.org/x/pkgsite/internal/log"
	"golang.org/x/pkgsite/internal/memory"
	"golang.org/x/pkgsite/internal/middleware/stats"
	"golang.org/x/pkgsite/internal/queue"
	"golang.org/x/pkgsite/internal/stdlib"
	"golang.org/x/pkgsite/internal/version"
	"golang.org/x/pkgsite/internal/vuln"
)

// VectorEmbedder generates embeddings for text instances.
// It is defined as an interface in frontend to avoid importing internal/embeddings
// (and its GCP/OAuth2 dependencies) into cmd/pkgsite.
type VectorEmbedder interface {
	GenerateEmbeddings(ctx context.Context, texts []string, taskType string) ([][]float32, error)
}

// Server can be installed to serve the go discovery frontend.
type Server struct {
	fetchServer FetchServerInterface
	// getDataSource should never be called from a handler. It is called only in Server.errorHandler.
	getDataSource          func(context.Context) internal.DataSource
	queue                  queue.Queue
	templateFS             template.TrustedFS
	staticFS               fs.FS
	thirdPartyFS           fs.FS
	devMode                bool
	goDocMode              bool          // running to serve documentation for 'go doc'
	localMode              bool          // running locally (i.e. ./cmd/pkgsite)
	localModules           []LocalModule // locally hosted modules; empty in production
	errorPage              []byte
	appVersionLabel        string
	googleTagManagerID     string
	serveStats             bool
	disableTemporaryBanner bool                 // from Config.DisableTemporaryBanner
	survey                 pagepkg.SurveyBanner // parsed from survey.json
	deploymentEnvironment  string               // from Config.DeploymentEnvironment ("local", "exp", "dev", "staging", "prod")
	reporter               derrors.Reporter
	fileMux                *http.ServeMux
	vulnClient             *vuln.Client
	versionID              string
	instanceID             string
	HTTPClient             *http.Client
	embeddingsClient       VectorEmbedder

	mu        sync.Mutex // Protects all fields below
	templates map[string]*template.Template
}

// FetchServerInterface is an interface for the parts of the server
// that support adding packages to a queue for fetching by a worker
// server.
// TODO(matloob): rename to FetchServer once the FetchServer type moves
// to its own package
type FetchServerInterface interface {
	ServeFetch(w http.ResponseWriter, r *http.Request, ds internal.DataSource) (err error)
	ServePathNotFoundPage(w http.ResponseWriter, r *http.Request,
		ds internal.PostgresDB, fullPath, modulePath, requestedVersion string) (err error)
}

// ServerConfig contains everything needed by a Server.
type ServerConfig struct {
	Config *config.Config
	// Note that FetchServer may be nil.
	FetchServer FetchServerInterface
	// DataSourceGetter should return a DataSource on each call.
	// It should be goroutine-safe.
	DataSourceGetter func(context.Context) internal.DataSource
	Queue            queue.Queue
	TemplateFS       template.TrustedFS // for loading templates safely
	StaticFS         fs.FS              // for static/ directory
	ThirdPartyFS     fs.FS              // for third_party/ directory
	DevMode          bool
	LocalMode        bool
	GoDocMode        bool
	LocalModules     []LocalModule
	Reporter         derrors.Reporter
	VulndbClient     *vuln.Client
	HTTPClient       *http.Client
	EmbeddingsClient VectorEmbedder
}

// NewServer creates a new Server for the given database and template directory.
func NewServer(scfg ServerConfig) (_ *Server, err error) {
	defer derrors.Wrap(&err, "NewServer(...)")
	ts, err := templates.ParsePageTemplates(scfg.TemplateFS)
	if err != nil {
		return nil, fmt.Errorf("error parsing templates: %v", err)
	}
	dochtml.LoadTemplates(scfg.TemplateFS)
	s := &Server{
		fetchServer:      scfg.FetchServer,
		getDataSource:    scfg.DataSourceGetter,
		queue:            scfg.Queue,
		templateFS:       scfg.TemplateFS,
		staticFS:         scfg.StaticFS,
		thirdPartyFS:     scfg.ThirdPartyFS,
		devMode:          scfg.DevMode,
		localMode:        scfg.LocalMode,
		goDocMode:        scfg.GoDocMode,
		localModules:     scfg.LocalModules,
		templates:        ts,
		reporter:         scfg.Reporter,
		fileMux:          http.NewServeMux(),
		vulnClient:       scfg.VulndbClient,
		HTTPClient:       scfg.HTTPClient,
		embeddingsClient: scfg.EmbeddingsClient,
	}
	if s.HTTPClient == nil {
		s.HTTPClient = http.DefaultClient
	}
	if scfg.Config != nil {
		s.appVersionLabel = scfg.Config.AppVersionLabel()
		s.googleTagManagerID = scfg.Config.GoogleTagManagerID
		s.serveStats = scfg.Config.ServeStats
		s.disableTemporaryBanner = scfg.Config.DisableTemporaryBanner
		s.deploymentEnvironment = scfg.Config.DeploymentEnvironment()
		s.versionID = scfg.Config.VersionID
		s.instanceID = scfg.Config.InstanceID
	}
	if len(bytes.TrimSpace(surveyJSON)) == 0 || s.localMode {
		s.disableTemporaryBanner = true
	} else if !s.disableTemporaryBanner {
		if err := json.Unmarshal(surveyJSON, &s.survey); err != nil {
			return nil, fmt.Errorf("parsing survey.json: %v", err)
		}
		if time.Now().After(s.survey.End) {
			s.disableTemporaryBanner = true
		}
	}
	errorPageBytes, err := s.renderErrorPage(context.Background(), http.StatusInternalServerError, "error", nil)
	if err != nil {
		return nil, fmt.Errorf("s.renderErrorPage(http.StatusInternalServerError, nil): %v", err)
	}
	s.errorPage = errorPageBytes
	return s, nil
}

// A Cacher is used to create request caches for http handlers.
type Cacher interface {
	// Cache returns a new middleware that caches every request.
	// The name of the cache is used only for metrics.
	// The expirer is a func that is used to map a new request to its TTL.
	// authHeader is the header key used by the cache to know that a
	// request should bypass the cache.
	// authValues is the set of values that could be set on the authHeader in
	// order to bypass the cache.
	Cache(name string, expirer func(r *http.Request) time.Duration, authValues []string) func(http.Handler) http.Handler
}

// Install registers server routes using the given handler registration func.
// authValues is the set of values that can be set on authHeader to bypass the
// cache.
func (s *Server) Install(handle func(string, http.Handler), cacher Cacher, authValues []string) {
	var (
		detailHandler http.Handler = s.errorHandler(s.serveDetails)
		fetchHandler  http.Handler
		searchHandler http.Handler = s.errorHandler(s.serveSearch)
		vulnHandler   http.Handler = s.errorHandler(s.serveVuln)
	)
	if s.fetchServer != nil {
		fetchHandler = s.errorHandler(s.fetchServer.ServeFetch)
	}
	if cacher != nil {
		// The cache middleware uses the URL string as the key for content served
		// by the handlers it wraps. Be careful not to wrap the handler it returns
		// with a handler that rewrites the URL in a way that could cause key
		// collisions, like http.StripPrefix.
		detailHandler = cacher.Cache("details", detailsTTL, authValues)(detailHandler)
		searchHandler = cacher.Cache("search", searchTTL(false), authValues)(searchHandler)
		vulnHandler = cacher.Cache("vuln", vulnTTL, authValues)(vulnHandler)
	}
	withCC := func(cc string, h http.Handler) http.Handler {
		return s.withCacheControl(func(*http.Request) string { return cc }, authValues, h)
	}
	detailHandler = s.withCacheControl(htmlDetailsCacheControl, authValues, detailHandler)
	searchHandler = withCC(cacheControlHTMLMutable, searchHandler)
	vulnHandler = withCC(cacheControlHTMLMutable, vulnHandler)
	cacheAPI := func(name string, ttl func(*http.Request) time.Duration, f func(http.ResponseWriter, *http.Request, internal.DataSource) error) http.Handler {
		var h http.Handler = s.apiHandler(f)
		if cacher != nil {
			h = apiCacheHeaders(cacher.Cache(name, ttl, authValues)(h))
		}
		return h
	}
	// Advertise the /v1/ API in a Link header. This must wrap the cached
	// handlers above, because the cache replays only response bodies. Local
	// mode is skipped because its data source supports only part of the API.
	if !s.localMode {
		detailHandler = apiLinkHeader(detailHandler, detailLinkHeader)
		searchHandler = apiLinkHeader(searchHandler, s.searchLinkHeader)
	}
	// Each AppEngine instance is created in response to a start request, which
	// is an empty HTTP GET request to /_ah/start when scaling is set to manual
	// or basic, and /_ah/warmup when scaling is automatic and min_instances is
	// set. AppEngine sends this request to bring an instance into existence.
	// See details for /_ah/start at
	// https://cloud.google.com/appengine/docs/standard/go/how-instances-are-managed#startup
	// and for /_ah/warmup at
	// https://cloud.google.com/appengine/docs/standard/go/configuring-warmup-requests.
	handle("GET /_ah/", withCC(cacheControlNoStore, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		log.Infof(r.Context(), "Request made to %q", r.URL.Path)
	})))
	// Templates append a ?version=... query parameter (the app's deploy version)
	// to /static/ URLs so each deploy produces a distinct URL and bypasses stale
	// cached assets from earlier deploys. Because those versioned URLs change on
	// every deploy, requests with a non-empty version parameter receive a 24h
	// max-age; all other /static/ requests receive 1h.
	handle("GET /static/", s.withCacheControl(func(r *http.Request) string {
		if strings.TrimSpace(r.URL.Query().Get("version")) != "" {
			return cacheControlStaticVersioned
		}
		return cacheControlStatic
	}, authValues, s.staticHandler()))
	handle("GET /third_party/", withCC(cacheControlStatic, http.StripPrefix("/third_party", http.FileServer(http.FS(s.thirdPartyFS)))))
	handle("GET /favicon.ico", withCC(cacheControlStatic, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveFileFS(w, r, s.staticFS, "shared/icon/favicon.ico")
	})))

	handle("/sitemap/", http.StripPrefix("/sitemap/", http.FileServer(http.Dir("private/sitemap"))))
	handle("GET /mod/", http.HandlerFunc(s.handleModuleDetailsRedirect))
	handle("GET /pkg/", http.HandlerFunc(s.handlePackageDetailsRedirect))
	if fetchHandler != nil {
		handle("/fetch/", withCC(cacheControlNoStore, fetchHandler))
	}
	handle("POST /play/compile", http.HandlerFunc(s.proxyPlayground))
	handle("POST /play/fmt", http.HandlerFunc(s.handleFmt))
	handle("/play/share", http.HandlerFunc(s.proxyPlayground))
	handle("GET /search", searchHandler)
	handle("POST /search-click", http.HandlerFunc(s.handleSearchClick))
	handle("GET /search-help", withCC(cacheControlHTMLMutable, s.staticPageHandler("search-help", "Search Help")))
	handle("GET /license-policy", withCC(cacheControlHTMLMutable, s.licensePolicyHandler()))
	handle("GET /about", withCC(cacheControlHTMLMutable, s.staticPageHandler("about", "About")))
	handle("GET /badge/{$}", withCC(cacheControlHTMLMutable, http.HandlerFunc(s.badgeHandler)))
	handle("GET /badge/", withCC(cacheControlStatic, http.HandlerFunc(s.badgeHandler)))
	handle("GET /C", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Package "C" is a special case: redirect to /cmd/cgo.
		// (This is what golang.org/C does.)
		http.Redirect(w, r, "/cmd/cgo", http.StatusMovedPermanently)
	}))
	handle("GET /golang.org/x", withCC(cacheControlHTMLMutable, s.staticPageHandler("subrepo", "Sub-repositories")))
	handle("GET /files/", http.StripPrefix("/files", s.fileMux))
	handle("GET /vuln/", vulnHandler)
	handle("GET /v1/package/", cacheAPI("api-details", apiDetailsTTL, api.ServePackage))
	handle("GET /v1/symbols/", cacheAPI("api-details", apiDetailsTTL, api.ServePackageSymbols))
	handle("GET /v1/imported-by/", cacheAPI("api-details", apiDetailsTTL, api.ServePackageImportedBy))
	handle("GET /v1/module/", cacheAPI("api-details", apiDetailsTTL, api.ServeModule))
	handle("GET /v1/versions/", cacheAPI("api-details", apiDetailsTTL, api.ServeModuleVersions))
	handle("GET /v1/packages/", cacheAPI("api-details", apiDetailsTTL, api.ServeModulePackages))
	handle("GET /v1/search", cacheAPI("api-search", searchTTL(true), api.ServeSearch))
	handle("GET /v1/vulns/", cacheAPI("api-vuln", vulnTTL, api.ServeVulnerabilities(s.vulnClient)))
	handle("GET /v1/api", withCC(cacheControlHTMLMutable, s.apiDocHandler()))
	apiRedirect := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/v1/api", http.StatusFound)
	})
	handle("GET /api", apiRedirect)
	handle("GET /api/{$}", apiRedirect)
	handle("/api/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.ServeError(w, r, api.BadRequest("unknown API endpoint",
			"API endpoints are rooted at /v1/; GET /v1/api at this host and port and read the documentation"))
	}))
	handle("GET /v1", apiRedirect)
	handle("GET /v1/{$}", apiRedirect)
	v1betaRedirect := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/v1/api", http.StatusMovedPermanently)
	})
	handle("GET /v1beta", v1betaRedirect)
	handle("GET /v1beta/{$}", v1betaRedirect)
	handle("/v1beta/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := *r.URL
		u.Path = strings.Replace(u.Path, "/v1beta/", "/v1/", 1)
		if u.RawPath != "" {
			u.RawPath = strings.Replace(u.RawPath, "/v1beta/", "/v1/", 1)
		}
		http.Redirect(w, r, u.String(), http.StatusMovedPermanently)
	}))
	handle("/v1/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.ServeError(w, r, api.BadRequest("unknown API endpoint",
			"GET /v1/api at this host and port and read the documentation"))
	}))
	handle("GET /v1/openapi.yaml", withCC(cacheControlStatic, s.openAPISpecHandler()))
	handle("/opensearch.xml", withCC(cacheControlStatic, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveFileFS(w, r, s.staticFS, "shared/opensearch.xml")
	})))
	handle("/", detailHandler)
	if s.serveStats {
		handle("/detail-stats/",
			stats.Stats()(http.StripPrefix("/detail-stats", s.errorHandler(s.serveDetails))))
		handle("/search-stats/",
			stats.Stats()(http.StripPrefix("/search-stats", s.errorHandler(s.serveSearch))))
	}
	handle("/robots.txt", withCC(cacheControlStatic, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(`User-agent: *
Disallow: /search?*
Disallow: /fetch/*
Sitemap: https://pkg.go.dev/sitemap/index.xml
`))
	})))
	s.installDebugHandlers(handle)
}

// installDebugHandlers installs handlers for debugging. Most of the handlers
// are provided by the net/http/pprof package. Although that package installs
// them on the default ServeMux in its init function, we must install them
// on our own ServeMux.
func (s *Server) installDebugHandlers(handle func(string, http.Handler)) {

	ifDebug := func(h func(http.ResponseWriter, *http.Request)) http.HandlerFunc {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", cacheControlNoStore)
			dbg := r.Header.Get(config.AllowDebugHeader)
			if dbg == "" || dbg != os.Getenv("GO_DISCOVERY_DEBUG_HEADER_VALUE") {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			h(w, r)
		})
	}

	handle("/_debug/pprof/", ifDebug(hpprof.Index))
	handle("/_debug/pprof/cmdline", ifDebug(hpprof.Cmdline))
	handle("/_debug/pprof/profile", ifDebug(hpprof.Profile))
	handle("/_debug/pprof/symbol", ifDebug(hpprof.Symbol))
	handle("/_debug/pprof/trace", ifDebug(hpprof.Trace))
	handle("/_debug/pprof/heap", ifDebug(hpprof.Handler("heap").ServeHTTP))
	handle("/_debug/pprof/allocs", ifDebug(hpprof.Handler("allocs").ServeHTTP))
	handle("/_debug/pprof/block", ifDebug(hpprof.Handler("block").ServeHTTP))
	handle("/_debug/pprof/goroutine", ifDebug(hpprof.Handler("goroutine").ServeHTTP))

	handle("/_debug/info", ifDebug(func(w http.ResponseWriter, _ *http.Request) {
		row := func(a, b string) {
			fmt.Fprintf(w, "<tr><td>%s</td> <td>%s</td></tr>\n", a, b)
		}
		memrow := func(s string, m uint64) {
			fmt.Fprintf(w, "<tr><td>%s</td> <td align='right'>%s</td></tr>\n", s, memory.Format(m))
		}

		fmt.Fprintf(w, "<html><body style='font-family: sans-serif'>\n")

		fmt.Fprintf(w, "<table>\n")
		row("Service", os.Getenv("K_SERVICE"))
		row("Config", os.Getenv("K_CONFIGURATION"))
		row("Revision", s.versionID)
		row("Instance", s.instanceID)
		fmt.Fprintf(w, "</table>\n")

		gm := memory.ReadRuntimeStats()
		pm, err := memory.ReadProcessStats()
		if err != nil {
			http.Error(w, fmt.Sprintf("reading process stats: %v", err), http.StatusInternalServerError)
			return
		}
		sm, err := memory.ReadSystemStats()
		if err != nil {
			http.Error(w, fmt.Sprintf("reading system stats: %v", err), http.StatusInternalServerError)
			return
		}
		fmt.Fprintf(w, "<table>\n")
		memrow("Go Alloc", gm.Alloc)
		memrow("Go Sys", gm.Sys)
		memrow("Process VSize", pm.VSize)
		memrow("Process RSS", pm.RSS)
		memrow("System Total", sm.Total)
		memrow("System Used", sm.Used)
		cm, err := memory.ReadCgroupStats()
		if err != nil {
			row("CGroup Stats", "unavailable")
		} else {
			for k, v := range cm {
				memrow("CGroup "+k, v)
			}
		}
		fmt.Fprintf(w, "</table>\n")

		fmt.Fprintf(w, "</body></html>\n")

	}))
}

// InstallFS adds path under the /files handler, serving the files in fsys.
func (s *Server) InstallFS(path string, fsys fs.FS) {
	if !strings.HasPrefix(path, "/") {
		// A Windows path like C:/dir. Without the leading slash,
		// ServeMux would take C: for the host.
		path = "/" + path
	}
	s.fileMux.Handle("GET "+path+"/", http.StripPrefix(path, http.FileServer(http.FS(fsys))))
}

const (
	// defaultTTL is used when details tab contents are subject to change, or when
	// there is a problem confirming that the details can be permanently cached.
	defaultTTL = 10 * time.Minute
	// shortTTL is used for volatile content, such as the latest version of a
	// package or module.
	shortTTL = 10 * time.Minute
	// longTTL is used when details content is essentially static.
	longTTL = 10 * time.Minute
	// tinyTTL is used to cache crawled pages.
	tinyTTL = 1 * time.Minute
	// symbolSearchTTL is used for most symbol searches.
	symbolSearchTTL = 24 * time.Hour
	// slowSymbolSearchTTL is for symbol searches that are known to be slow.
	slowSymbolSearchTTL = 14 * 24 * time.Hour
)

var crawlers = []string{
	"+http://www.google.com/bot.html",
	"+http://www.bing.com/bingbot.htm",
	"+http://ahrefs.com/robot",
}

// isCrawler reports whether r was sent by a known web crawler.
func isCrawler(r *http.Request) bool {
	userAgent := r.Header.Get("User-Agent")
	for _, c := range crawlers {
		if strings.Contains(userAgent, c) {
			return true
		}
	}
	return false
}

// detailsTTL assigns the cache TTL for package detail requests.
func detailsTTL(r *http.Request) time.Duration {
	if isCrawler(r) {
		return tinyTTL
	}
	return detailsTTLForPath(r.Context(), r.URL.Path, unitTab(r))
}

// apiDetailsTTL assigns the cache TTL for /v1/ package and module detail requests.
func apiDetailsTTL(r *http.Request) time.Duration {
	if isCrawler(r) {
		return tinyTTL
	}
	if isImmutableAPIVersion(r) {
		return longTTL
	}
	return shortTTL
}

// isImmutableVersion reports whether v names an explicit immutable version
// rather than empty, "latest", or a mutable branch.
func isImmutableVersion(v string) bool {
	return !(v == "" || v == version.Latest || internal.DefaultBranches[v] || stdlib.SupportedBranches[v])
}

// isImmutableAPIVersion reports whether r targets a /v1/ endpoint whose
// response is immutable for the requested version query parameter.
func isImmutableAPIVersion(r *http.Request) bool {
	if strings.HasPrefix(r.URL.Path, "/v1/search") ||
		strings.HasPrefix(r.URL.Path, "/v1/versions/") ||
		strings.HasPrefix(r.URL.Path, "/v1/imported-by/") {
		return false
	}
	return isImmutableVersion(strings.TrimSpace(r.URL.Query().Get("version")))
}

func detailsTTLForPath(ctx context.Context, urlPath, tab string) time.Duration {
	if urlPath == "/" {
		return defaultTTL
	}
	info, err := urlinfo.ParseDetailsURLPath(urlPath)
	if err != nil {
		log.Errorf(ctx, "falling back to default TTL: %v", err)
		return defaultTTL
	}
	if info.RequestedVersion == version.Latest {
		return shortTTL
	}
	if tab == "importedby" || tab == "versions" {
		return defaultTTL
	}
	return longTTL
}

var slowSymbolSearches = map[string]bool{
	"new":                            true,
	"version":                        true,
	"config":                         true,
	"client":                         true,
	"useragent":                      true,
	"baseclient":                     true,
	"error":                          true,
	"defaultbaseuri":                 true,
	"newwithbaseuri":                 true,
	"resource":                       true,
	"newclient":                      true,
	"get":                            true,
	"operationsclient":               true,
	"newoperationsclient":            true,
	"newoperationsclientwithbaseuri": true,
	"operation":                      true,
	"operationsclientapi":            true,
	"baseclient.baseuri":             true,
	"failed":                         true,
	"baseclient.subscriptionid":      true,
}

// searchTTL returns a cache TTL function for HTML search or /v1/search requests.
func searchTTL(isAPI bool) func(*http.Request) time.Duration {
	return func(r *http.Request) time.Duration {
		var sym string
		if isAPI {
			var params api.SearchParams
			if err := api.ParseParams(r.URL.Query(), &params); err == nil {
				sym = params.Symbol
			}
		} else if searchMode(r) == searchModeSymbol {
			sym, _ = searchQueryAndFilters(r)
		}
		if sym == "" {
			return defaultTTL
		}
		if slowSymbolSearches[strings.ToLower(sym)] {
			// Slow searches should be computed on deploy. Cache them for a long time.
			return slowSymbolSearchTTL
		}
		return symbolSearchTTL
	}
}

// vulnTTL assigns the cache TTL for vuln requests.
func vulnTTL(r *http.Request) time.Duration {
	return defaultTTL
}

// HTTP Cache-Control header values for downstream caches (Cloud CDN and browsers).
//
// These are intentionally separate from the server-side Redis *TTL constants
// above. Redis TTLs balance Postgres load against our own Redis memory limit
// and can be invalidated on deploy; downstream caches manage their own memory
// and are shared across users by URL.
//
//   - Pinned detail pages (cacheControlHTMLImmutable vs. longTTL): cached
//     longer downstream since CDN/browsers don't share Redis's memory cap,
//     but still bounded so UI deploys and module exclusions take effect.
//   - Search (cacheControlHTMLMutable vs. symbolSearchTTL/slowSymbolSearchTTL):
//     cached much shorter downstream so CDN/browsers don't serve stale search
//     results or old templates across deploys, while Redis still shields
//     Postgres on misses.
const (
	cacheControlStaticVersioned = "public, max-age=86400" // 1 day
	cacheControlStatic          = "public, max-age=3600"  // 1 hour
	cacheControlHTMLMutable     = "public, max-age=600"   // 10 minutes
	cacheControlHTMLImmutable   = "public, max-age=3600"  // 1 hour
	cacheControlNoStore         = "no-store"
)

// withCacheControl wraps h to emit Cache-Control headers using policy(r).
// It must wrap cacher.Cache when used on cached handlers, because cacher.Cache
// replays only response bodies.
//
// When policy returns cacheControlNoStore, it is set unconditionally on all
// responses. Otherwise, on GET and HEAD requests outside devMode and localMode,
// requests with user-specific or cache-bypassing state (flash cookie,
// authorized cache-bypass header, or ?experiment= override) receive no-store;
// all other responses use cacheControlWriter to set policy(r) on 200/206/304,
// no-store on 4xx/5xx, and leave redirects unchanged (preserving any
// Cache-Control header already set by h).
func (s *Server) withCacheControl(policy func(*http.Request) string, authValues []string, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cc := policy(r)
		if cc == cacheControlNoStore {
			w.Header().Set("Cache-Control", cacheControlNoStore)
			h.ServeHTTP(w, r)
			return
		}
		if s.devMode || s.localMode || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
			h.ServeHTTP(w, r)
			return
		}
		_, flashErr := r.Cookie(cookie.AlternativeModuleFlash)
		authVal := r.Header.Get(config.BypassCacheAuthHeader)
		if flashErr == nil || (authVal != "" && slices.Contains(authValues, authVal)) || r.URL.Query().Has("experiment") {
			w.Header().Set("Cache-Control", cacheControlNoStore)
			h.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", cc)
		h.ServeHTTP(cacheControlWriter{w, cc}, r)
	})
}

// htmlDetailsCacheControl returns the Cache-Control header value for HTML detail
// pages: immutable TTL for pinned module/stdlib versions on non-mutable tabs,
// mutable TTL otherwise.
func htmlDetailsCacheControl(r *http.Request) string {
	if r.URL.Path == "/" {
		return cacheControlHTMLMutable
	}
	switch unitTab(r) {
	case tabMain, tabImports, tabLicenses:
	default:
		return cacheControlHTMLMutable
	}
	info, err := urlinfo.ExtractURLPathInfo(r.URL.Path)
	if err != nil || !isImmutableVersion(info.RequestedVersion) {
		return cacheControlHTMLMutable
	}
	return cacheControlHTMLImmutable
}

// cacheControlWriter adjusts a pre-set Cache-Control header on non-cacheable
// status codes (replacing it with no-store on 4xx/5xx and deleting it on
// redirects), unless the wrapped handler already changed the header.
type cacheControlWriter struct {
	http.ResponseWriter
	defaultCC string
}

func (w cacheControlWriter) WriteHeader(code int) {
	if code >= 200 && code != http.StatusOK && code != http.StatusPartialContent && code != http.StatusNotModified {
		cur := w.Header().Get("Cache-Control")
		if code >= http.StatusBadRequest {
			if cur == "" || cur == w.defaultCC {
				w.Header().Set("Cache-Control", cacheControlNoStore)
			}
		} else if cur == w.defaultCC {
			w.Header().Del("Cache-Control")
		}
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w cacheControlWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// apiCacheHeaders sets the default JSON and Cache-Control headers for cached
// API responses before invoking h. Because cacher.Cache only records and
// replays response body bytes for 200 OK responses, pre-setting these headers
// ensures cache hits still emit Content-Type and Cache-Control. On cache
// misses, the underlying API handler (or api.ServeError) overwrites
// Cache-Control as appropriate before writing the status header.
func apiCacheHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if isImmutableAPIVersion(r) {
			w.Header().Set("Cache-Control", "public, max-age=10800")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=3600")
		}
		h.ServeHTTP(w, r)
	})
}

// apiDiscoveryLinkHeader advertises the API description and documentation
// (RFC 8631).
const apiDiscoveryLinkHeader = `</v1/openapi.yaml>; rel="service-desc"; type="text/yaml", </v1/api>; rel="service-doc"`

// apiLinkHeader wraps h to add the Link header returned by linkFor, if any, to
// 200 OK responses. It must wrap cacher.Cache, which replays only bodies.
func apiLinkHeader(h http.Handler, linkFor func(*http.Request) string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if link := linkFor(r); link != "" {
			w.Header().Set("Link", link)
			w = linkHeaderWriter{w}
		}
		h.ServeHTTP(w, r)
	})
}

// linkHeaderWriter removes the Link header from error and redirect responses.
type linkHeaderWriter struct{ http.ResponseWriter }

func (w linkHeaderWriter) WriteHeader(code int) {
	if code != http.StatusOK {
		w.Header().Del("Link")
	}
	w.ResponseWriter.WriteHeader(code)
}

// detailLinkHeader returns the Link header for unit pages. The homepage has no
// API equivalent.
func detailLinkHeader(r *http.Request) string {
	if (r.Method != http.MethodGet && r.Method != http.MethodHead) ||
		r.URL.Path == "/" {
		return ""
	}
	return apiDiscoveryLinkHeader
}

// searchLinkHeader returns the Link header for search pages, including the
// equivalent /v1/search URL. Searches without one, such as vulnerability
// searches, get no header.
func (s *Server) searchLinkHeader(r *http.Request) string {
	u := searchAPIURL(r)
	if u == "" || (s.vulnClient != nil && searchMode(r) == searchModeVuln) {
		return ""
	}
	return fmt.Sprintf(`%s, <%s>; rel="alternate"; type="application/json"`, apiDiscoveryLinkHeader, u)
}

// TagRoute categorizes incoming requests to the frontend for use in
// monitoring.
func TagRoute(route string, r *http.Request) string {
	tag := strings.Trim(route, "/")
	if tab := unitTab(r); tab != "" {
		// Verify that the tab value actually exists, otherwise this is unsanitized
		// input and could result in unbounded cardinality in our metrics.
		if _, ok := unitTabLookup[tab]; ok {
			if tag != "" {
				tag += "-"
			}
			tag += tab
		}
	}
	if tag == "search" {
		tag += "-" + searchMode(r)
	}
	return tag
}

// staticPageHandler handles requests to a template that contains no dynamic
// content.
func (s *Server) staticPageHandler(templateName, title string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.servePage(r.Context(), w, templateName, s.newBasePage(r, title))
	}
}

// LicensePolicyPage is used to generate the static license policy page.
type LicensePolicyPage struct {
	pagepkg.BasePage
	LicenseFileNames []string
	LicenseTypes     []licenses.AcceptedLicenseInfo
}

func (s *Server) licensePolicyHandler() http.HandlerFunc {
	lics := licenses.AcceptedLicenses()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := LicensePolicyPage{
			BasePage:         s.newBasePage(r, "License Policy"),
			LicenseFileNames: licenses.FileNames,
			LicenseTypes:     lics,
		}
		s.servePage(r.Context(), w, "license-policy", page)
	})
}

// APIPage is used to generate the API documentation page.
type APIPage struct {
	pagepkg.BasePage
	Routes []*api.RouteInfo
}

func (s *Server) apiDocHandler() http.HandlerFunc {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme := "http"
		if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" || r.Header.Get("X-Appengine-Https") == "on" {
			scheme = "https"
		}
		routes, err := api.RouteInfos(r.Context(), scheme+"://"+r.Host)
		if err != nil {
			s.serveError(w, r, err)
			return
		}
		page := APIPage{
			BasePage: s.newBasePage(r, "API Documentation"),
			Routes:   routes,
		}
		s.servePage(r.Context(), w, "api", page)
	})
}

func (s *Server) openAPISpecHandler() http.HandlerFunc {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
		w.Write(api.OpenAPISpec)
	})
}

// newBasePage returns a base page for the given request and title.
func (s *Server) newBasePage(r *http.Request, title string) pagepkg.BasePage {
	q := rawSearchQuery(r)

	var searchPrompt string
	if s.localMode {
		// Symbol search is not supported in local mode.
		searchPrompt = "Search packages"
	} else {
		searchPrompt = "Search packages or symbols"
	}

	return pagepkg.BasePage{
		HTMLTitle:          title,
		Query:              q,
		Experiments:        experiment.FromContext(r.Context()),
		DevMode:            s.devMode,
		LocalMode:          s.localMode,
		AppVersionLabel:    s.appVersionLabel,
		GoogleTagManagerID: s.googleTagManagerID,
		SearchPrompt:       searchPrompt,
		SearchModePackage:  searchModePackage,
		SearchModeSymbol:   searchModeSymbol,
		SurveyBanner:       s.surveyBanner(time.Now()),
		// By default, the SearchMode is set to the empty string, which
		// indicates that we should use heuristics to determine whether the
		// user wants to search for symbols or packages.
		SearchMode: "",
	}
}

// PanicHandler returns an http.HandlerFunc that can be used in HTTP
// middleware. It returns an error if something goes wrong pre-rendering the
// error template.
func (s *Server) PanicHandler() (_ http.HandlerFunc, err error) {
	defer derrors.Wrap(&err, "PanicHandler")
	status := http.StatusInternalServerError
	buf, err := s.renderErrorPage(context.Background(), status, "error", nil)
	if err != nil {
		return nil, err
	}
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", cacheControlNoStore)
		w.WriteHeader(status)
		if _, err := io.Copy(w, bytes.NewReader(buf)); err != nil {
			log.Errorf(r.Context(), "Error copying panic template to ResponseWriter: %v", err)
		}
	}, nil
}

func (s *Server) errorHandler(f func(w http.ResponseWriter, r *http.Request, ds internal.DataSource) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Obtain a DataSource to use for this request.
		ds := s.getDataSource(r.Context())
		if err := f(w, r, ds); err != nil {
			s.serveError(w, r, err)
		}
	}
}

func (s *Server) apiHandler(f func(w http.ResponseWriter, r *http.Request, ds internal.DataSource) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ds := s.getDataSource(r.Context())
		if err := f(w, r, ds); err != nil {
			api.ServeError(w, r, err)
		}
	}
}

func (s *Server) serveError(w http.ResponseWriter, r *http.Request, err error) {
	ctx := r.Context()
	var serr *serrors.ServerError
	if !errors.As(err, &serr) {
		serr = &serrors.ServerError{Status: http.StatusInternalServerError, Err: err}
	}
	if serr.Status == http.StatusInternalServerError {
		log.Error(ctx, err)
		s.reportError(ctx, err, w, r)
	} else {
		log.Infof(ctx, "returning %d (%s) for error %v", serr.Status, http.StatusText(serr.Status), err)
	}
	if serr.ResponseText == "" {
		serr.ResponseText = http.StatusText(serr.Status)
	}
	w.Header().Set("Cache-Control", cacheControlNoStore)
	if r.Method == http.MethodPost {
		http.Error(w, serr.ResponseText, serr.Status)
		return
	}
	s.serveErrorPage(w, r, serr.Status, serr.Epage)
}

// reportError sends the error to the GCP Error Reporting service.
func (s *Server) reportError(ctx context.Context, err error, w http.ResponseWriter, r *http.Request) {
	if s.reporter == nil {
		return
	}
	// Extract the stack trace from the error if there is one.
	var stack []byte
	if serr := (*derrors.StackError)(nil); errors.As(err, &serr) {
		stack = serr.Stack
	}
	s.reporter.Report(err, r, stack)
	log.Debugf(ctx, "reported error %v with stack size %d", err, len(stack))
	// Bypass the error-reporting middleware.
	w.Header().Set(config.BypassErrorReportingHeader, "true")
}

func (s *Server) serveErrorPage(w http.ResponseWriter, r *http.Request, status int, page *pagepkg.ErrorPage) {
	template := "error"
	if page != nil {
		if page.AppVersionLabel == "" || page.GoogleTagManagerID == "" {
			// If the BasePage was properly created using newBasePage, both
			// AppVersionLabel and GoogleTagManagerID should always be set.
			page.BasePage = s.newBasePage(r, "")
		}
		if page.TemplateName != "" {
			template = page.TemplateName
		}
	} else {
		page = &pagepkg.ErrorPage{
			BasePage: s.newBasePage(r, ""),
		}
	}
	buf, err := s.renderErrorPage(r.Context(), status, template, page)
	if err != nil {
		log.Errorf(r.Context(), "s.renderErrorPage(w, %d, %v): %v", status, page, err)
		buf = s.errorPage
		status = http.StatusInternalServerError
	}

	w.WriteHeader(status)
	if _, err := io.Copy(w, bytes.NewReader(buf)); err != nil {
		log.Errorf(r.Context(), "Error copying template %q buffer to ResponseWriter: %v", template, err)
	}
}

// renderErrorPage executes error.tmpl with the given ErrorPage
func (s *Server) renderErrorPage(ctx context.Context, status int, templateName string, page *pagepkg.ErrorPage) ([]byte, error) {
	statusInfo := fmt.Sprintf("%d %s", status, http.StatusText(status))
	if page == nil {
		page = &pagepkg.ErrorPage{}
	}
	if page.MessageTemplate.String() == "" {
		page.MessageTemplate = template.MakeTrustedTemplate(`<h3 class="Error-message">{{.}}</h3>`)
	}
	if page.MessageData == nil {
		page.MessageData = statusInfo
	}
	if page.HTMLTitle == "" {
		page.HTMLTitle = statusInfo
	}
	if templateName == "" {
		templateName = "error"
	}

	etmpl, err := s.findTemplate(templateName)
	if err != nil {
		return nil, err
	}
	tmpl, err := etmpl.Clone()
	if err != nil {
		return nil, err
	}
	_, err = tmpl.New("message").ParseFromTrustedTemplate(page.MessageTemplate)
	if err != nil {
		return nil, err
	}

	return executeTemplate(ctx, templateName, tmpl, page)
}

// servePage is used to execute all templates for a *Server.
func (s *Server) servePage(ctx context.Context, w http.ResponseWriter, templateName string, page any) {
	defer stats.Elapsed(ctx, "servePage")()

	buf, err := s.renderPage(ctx, templateName, page)
	if err != nil {
		log.Errorf(ctx, "s.renderPage(%q, %+v): %v", templateName, page, err)
		w.Header().Set("Cache-Control", cacheControlNoStore)
		w.WriteHeader(http.StatusInternalServerError)
		buf = s.errorPage
	}
	if _, err := io.Copy(w, bytes.NewReader(buf)); err != nil {
		log.Errorf(ctx, "Error copying template %q buffer to ResponseWriter: %v", templateName, err)
		w.WriteHeader(http.StatusInternalServerError)
	}
}

// renderPage executes the given templateName with page.
func (s *Server) renderPage(ctx context.Context, templateName string, page any) ([]byte, error) {
	defer stats.Elapsed(ctx, "renderPage")()

	tmpl, err := s.findTemplate(templateName)
	if err != nil {
		return nil, err
	}
	return executeTemplate(ctx, templateName, tmpl, page)
}

func (s *Server) findTemplate(templateName string) (*template.Template, error) {
	if s.devMode {
		s.mu.Lock()
		defer s.mu.Unlock()
		var err error
		s.templates, err = templates.ParsePageTemplates(s.templateFS)
		if err != nil {
			return nil, fmt.Errorf("error parsing templates: %v", err)
		}
	}
	tmpl := s.templates[templateName]
	if tmpl == nil {
		return nil, fmt.Errorf("BUG: s.templates[%q] not found", templateName)
	}
	return tmpl, nil
}

func executeTemplate(ctx context.Context, templateName string, tmpl *template.Template, data any) ([]byte, error) {
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		log.Errorf(ctx, "Error executing page template %q: %v", templateName, err)
		return nil, err
	}
	return buf.Bytes(), nil
}

func (s *Server) staticHandler() http.Handler {
	return http.StripPrefix("/static/", http.FileServer(http.FS(s.staticFS)))
}

// serveFileFS serves a file from the given filesystem.
func serveFileFS(w http.ResponseWriter, r *http.Request, fsys fs.FS, name string) {
	fs := http.FileServer(http.FS(fsys))
	r.URL.Path = name
	fs.ServeHTTP(w, r)
}
