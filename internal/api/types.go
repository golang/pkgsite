// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package api

import (
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Package is the response for /v1/package/{packagePath}.
type Package struct {
	ModulePath        string            `json:"modulePath"`
	Version           string            `json:"version"`
	IsLatest          bool              `json:"isLatest"`
	IsStandardLibrary bool              `json:"isStandardLibrary"`
	GOOS              string            `json:"goos"`
	GOARCH            string            `json:"goarch"`
	Docs              string            `json:"docs,omitempty"`
	Imports           []string          `json:"imports,omitempty"`
	Licenses          []License         `json:"licenses,omitempty"`
	ImportedByCounts  *ImportedByCounts `json:"importedByCounts,omitempty"`
	Evals             []Eval            `json:"evals,omitempty"`
	PackageInfo
}

// Eval is a quality evaluation signal for a package.
type Eval struct {
	// Name is a stable identifier for the evaluation signal.
	Name string `json:"name"`
	// Description explains the signal.
	Description string `json:"description"`
	// Value is the human-readable value of the signal (for example, "85%" or "0 of 10").
	Value string `json:"value"`
}

// ImportedByCounts holds the number of packages and modules importing some package.
// A value is -1 if the count is unavailable, for example if it hasn't been calculated yet.
type ImportedByCounts struct {
	Packages int `json:"packages"`
	Modules  int `json:"modules"`
}

type PackageInfo struct {
	Path     string `json:"path"`
	Name     string `json:"name"`
	Synopsis string `json:"synopsis"`
	// IsRedistributable is whether the license allows distribution.
	IsRedistributable bool `json:"isRedistributable"`
}

type PackagesResponse struct {
	ModulePath        string                         `json:"modulePath"`
	Version           string                         `json:"version"`
	IsStandardLibrary bool                           `json:"isStandardLibrary"`
	Packages          PaginatedResponse[PackageInfo] `json:"packages"`
}

// License is license information in API responses.
type License struct {
	Types    []string `json:"types"`
	FilePath string   `json:"filePath"`
	Contents string   `json:"contents,omitempty"`
}

// PaginatedResponse is a generic paginated response.
type PaginatedResponse[T any] struct {
	Items         []T    `json:"items"`
	Total         int    `json:"total"`
	NextPageToken string `json:"nextPageToken,omitempty"`
}

// PackageImportedBy is the response for /v1/imported-by/{packagePath}.
type PackageImportedBy struct {
	ModulePath string                    `json:"modulePath"`
	Version    string                    `json:"version"`
	ImportedBy PaginatedResponse[string] `json:"importedBy"`
}

// ModuleVersion is the response for /v1/versions/{path}.
type ModuleVersion struct {
	ModulePath string    `json:"modulePath"`
	Version    string    `json:"version"`
	CommitTime time.Time `json:"commitTime"`
	// IsRedistributable is whether the license allows distribution.
	IsRedistributable bool `json:"isRedistributable"`
	// HasGoMod is whether the module has a go.mod file.
	HasGoMod bool `json:"hasGoMod"`
	// LatestVersion is the latest unretracted version.
	LatestVersion     string `json:"latestVersion"`
	Deprecated        bool   `json:"deprecated"`
	DeprecationReason string `json:"deprecationReason"`
	Retracted         bool   `json:"retracted"`
	RetractionReason  string `json:"retractionReason"`
}

// Module is the response for /v1/module/{modulePath}.
type Module struct {
	Path    string `json:"path"`
	Version string `json:"version"`
	// CommitTime is the timestamp returned by the module proxy's .info endpoint,
	// representing the time the version was created.
	CommitTime        time.Time `json:"commitTime"`
	IsLatest          bool      `json:"isLatest"`
	IsRedistributable bool      `json:"isRedistributable"`
	IsStandardLibrary bool      `json:"isStandardLibrary"`
	HasGoMod          bool      `json:"hasGoMod"`
	RepoURL           string    `json:"repoUrl"`
	Deprecated        bool      `json:"deprecated"`
	DeprecationReason string    `json:"deprecationReason"`
	Retracted         bool      `json:"retracted"`
	RetractionReason  string    `json:"retractionReason"`
	GoModContents     string    `json:"goModContents,omitempty"`
	Readme            *Readme   `json:"readme,omitempty"`
	Licenses          []License `json:"licenses,omitempty"`
}

// Readme is a readme file.
type Readme struct {
	Filepath string `json:"filepath"`
	Contents string `json:"contents"`
}

// PackageSymbols is the response for /v1/symbols/{packagePath}.
type PackageSymbols struct {
	ModulePath string                    `json:"modulePath"`
	Version    string                    `json:"version"`
	Symbols    PaginatedResponse[Symbol] `json:"symbols"`
}

// Symbol is a symbol in a package.
type Symbol struct {
	Name string `json:"name"`
	// Kind is one of "Constant", "Variable", "Function", "Type", "Field", or "Method".
	Kind     string `json:"kind"`
	Synopsis string `json:"synopsis"`
	Parent   string `json:"parent,omitempty"`
}

// SearchResults is the response for /v1/search?q={query}.
type SearchResult struct {
	PackagePath      string           `json:"packagePath"`
	ModulePath       string           `json:"modulePath"`
	Version          string           `json:"version"`
	Synopsis         string           `json:"synopsis"`
	ImportedByCounts ImportedByCounts `json:"importedByCounts"`
}

// Vulnerability is a vulnerability in /v1/vulns/{modulePath}.
type Vulnerability struct {
	ID           string `json:"id"`
	Summary      string `json:"summary"`
	Details      string `json:"details"`
	FixedVersion string `json:"fixedVersion"`
}

// Error contains detailed information about an error.
type Error struct {
	// Code is the HTTP status code.
	Code    int    `json:"code"`
	Message string `json:"message"`
	// Fixes are suggestions for how to fix.
	Fixes      []string    `json:"fixes"`
	Candidates []Candidate `json:"candidates,omitempty"`

	// err is an unexported field for internal tracking.
	err error
}

func (e *Error) Error() string {
	if e.err != nil {
		return e.err.Error()
	}
	return e.Message
}

func (e *Error) Unwrap() error {
	return e.err
}

// BadRequest returns an Error with StatusBadRequest.
func BadRequest(msg string, fixes ...string) *Error {
	return &Error{
		Code:    http.StatusBadRequest,
		Message: msg,
		Fixes:   fixes,
	}
}

// InternalServerError returns an Error with StatusInternalServerError.
func InternalServerError(format string, args ...any) *Error {
	return &Error{
		Code:    http.StatusInternalServerError,
		Fixes:   []string{"File a bug at go.dev/issues"},
		Message: strings.ToLower(http.StatusText(http.StatusInternalServerError)),
		err:     fmt.Errorf(format, args...),
	}
}

// A Candidate is a potential resolution for an ambiguous path.
type Candidate struct {
	ModulePath  string `json:"modulePath"`
	PackagePath string `json:"packagePath"`
}
