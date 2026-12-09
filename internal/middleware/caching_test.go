// Copyright 2019 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// github.com/alicebob/miniredis/v2 pulls in
// github.com/yuin/gopher-lua which uses a non
// build-tag-guarded use of the syscall package.
//go:build !plan9

package middleware

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
	"github.com/google/go-cmp/cmp"
	"go.opencensus.io/stats/view"
	"golang.org/x/pkgsite/internal/config"
)

func TestCache(t *testing.T) {
	// force cache writes to be synchronous
	TestMode = true
	// These variables are mutated before each test case to control the handler
	// response.
	var (
		body   string
		status int
	)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status > 0 {
			w.WriteHeader(status)
		}
		fmt.Fprint(w, body)
	})

	s, err := miniredis.Run()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	c := redis.NewClient(&redis.Options{Addr: s.Addr()})
	mux := http.NewServeMux()
	mux.Handle("/A", NewCacher(c).Cache("A", ttl(1*time.Minute), []string{"yes"})(handler))
	mux.Handle("/B", handler)
	ts := httptest.NewServer(mux)
	view.Register(CacheResultCount)
	// The following tests are stateful: the result of each test depends on the
	// state in redis resulting from all tests before it.
	tests := []struct {
		label         string
		advanceTime   time.Duration
		path          string
		body          string
		status        int
		bypass        bool
		wantHitCounts map[bool]int
		wantBody      string
		wantStatus    int
	}{
		{
			label:         "first failure",
			path:          "A",
			body:          "1",
			status:        http.StatusInternalServerError,
			wantHitCounts: map[bool]int{false: 1},
			wantBody:      "1",
			wantStatus:    http.StatusInternalServerError,
		},
		{
			label:         "first success",
			path:          "A",
			body:          "2",
			status:        http.StatusOK,
			wantHitCounts: map[bool]int{false: 2},
			wantBody:      "2",
			wantStatus:    http.StatusOK,
		},
		{
			label:         "B is uncached",
			advanceTime:   10 * time.Second,
			path:          "B",
			body:          "3",
			status:        http.StatusForbidden,
			wantHitCounts: map[bool]int{false: 2},
			wantBody:      "3",
			wantStatus:    http.StatusForbidden,
		},
		{
			label: "A is cached",
			path:  "A",
			// These shouldn't matter, since we'll hit the cache.
			body:          "3",
			status:        http.StatusForbidden,
			wantHitCounts: map[bool]int{false: 2, true: 1},
			wantBody:      "2",
			wantStatus:    http.StatusOK,
		},
		{
			label: "cache expires",
			path:  "A",
			// with the ten seconds above, this should expire the 1 minute cache.
			advanceTime: 1 * time.Minute,
			body:        "4",
			// status is the zero value, but caching should still trigger.
			wantHitCounts: map[bool]int{false: 3, true: 1},
			wantBody:      "4",
			wantStatus:    http.StatusOK,
		},
		{
			label: "A is cached again",
			path:  "A",
			// 30 seconds is not enough time to expire the cache.
			advanceTime:   30 * time.Second,
			body:          "5",
			wantHitCounts: map[bool]int{false: 3, true: 2},
			wantBody:      "4",
			wantStatus:    http.StatusOK,
		},
		{
			label:  "bypassing the cache",
			path:   "A",
			body:   "6",
			bypass: true,
			// hitCounts should not be modified.
			wantHitCounts: map[bool]int{false: 3, true: 2},
			wantBody:      "6",
			wantStatus:    http.StatusOK,
		},
		{
			label:         "query params first order",
			path:          "A?b=2&a=1",
			body:          "7",
			status:        http.StatusOK,
			wantHitCounts: map[bool]int{false: 4, true: 2},
			wantBody:      "7",
			wantStatus:    http.StatusOK,
		},
		{
			label:         "query params reordered hits cache",
			path:          "A?a=1&b=2",
			body:          "8",
			status:        http.StatusForbidden,
			wantHitCounts: map[bool]int{false: 4, true: 3},
			wantBody:      "7",
			wantStatus:    http.StatusOK,
		},
		{
			label:         "padded query params hit unpadded entry",
			path:          "A?a=+1&b=2%20",
			body:          "9",
			status:        http.StatusForbidden,
			wantHitCounts: map[bool]int{false: 4, true: 4},
			wantBody:      "7",
			wantStatus:    http.StatusOK,
		},
		{
			label:         "padded query params first",
			path:          "A?c=++3+",
			body:          "10",
			status:        http.StatusOK,
			wantHitCounts: map[bool]int{false: 5, true: 4},
			wantBody:      "10",
			wantStatus:    http.StatusOK,
		},
		{
			label:         "unpadded query params hit padded entry",
			path:          "A?c=3",
			body:          "11",
			status:        http.StatusForbidden,
			wantHitCounts: map[bool]int{false: 5, true: 5},
			wantBody:      "10",
			wantStatus:    http.StatusOK,
		},
		{
			// Space inside a value is significant.
			label:         "internal space misses",
			path:          "A?c=3+3",
			body:          "12",
			status:        http.StatusOK,
			wantHitCounts: map[bool]int{false: 6, true: 5},
			wantBody:      "12",
			wantStatus:    http.StatusOK,
		},
	}

	for _, test := range tests {
		s.FastForward(test.advanceTime)
		body = test.body
		status = test.status
		req, err := http.NewRequest("GET", ts.URL+"/"+test.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if test.bypass {
			req.Header.Set(config.BypassCacheAuthHeader, "yes")
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != test.wantStatus {
			t.Errorf("[%s] GET returned status %d, want %d", test.label, resp.StatusCode, test.wantStatus)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if string(body) != test.wantBody {
			t.Errorf("[%s] GET returned body %s, want %s", test.label, string(body), test.wantBody)
		}
		rows, err := view.RetrieveData(CacheResultCount.Name)
		if err != nil {
			t.Fatal(err)
		}
		hitCounts := make(map[bool]int)
		for _, row := range rows {
			// Tags[0] should always be the hit result (true or false). For
			// simplicity we assume this.
			source, err := strconv.ParseBool(row.Tags[0].Value)
			if err != nil {
				t.Fatal(err)
			}
			count := int(row.Data.(*view.CountData).Value)
			hitCounts[source] = count
		}
		if diff := cmp.Diff(test.wantHitCounts, hitCounts); diff != "" {
			t.Errorf("[%s] CacheResultCount diff (-want +got):\n%s", test.label, diff)
		}
	}
}

func TestCacheKey(t *testing.T) {
	for _, test := range []struct {
		rawURL string
		want   string
	}{
		{"/v1/search", "/v1/search"},
		{"/v1/search?q=http", "/v1/search?q=http"},
		{"/v1/search?limit=10&q=http", "/v1/search?limit=10&q=http"},
		{"/v1/search?limit=10+&q=++http+", "/v1/search?limit=10&q=http"},
		{"/v1/search?q=%20http%20", "/v1/search?q=http"},
		{"/v1/search?q=%09http%0A", "/v1/search?q=http"},
		// Space inside a value is preserved.
		{"/v1/search?q=+net++http+", "/v1/search?q=net++http"},
		// Every value of a repeated parameter is trimmed.
		{"/v1/search?a=1+&a=+2", "/v1/search?a=1&a=2"},
		// A value that is only space becomes empty.
		{"/v1/search?q=+", "/v1/search?q="},
		// Keys are not trimmed.
		{"/v1/search?q+=http", "/v1/search?q+=http"},
		{"/v1/search?q=http&limit=10", "/v1/search?limit=10&q=http"},
		{"/v1/search?symbol=New&q=http&filter=net", "/v1/search?filter=net&q=http&symbol=New"},
		{"/v1/search?q=%ZZ", "/v1/search?q=%ZZ"},
	} {
		req := httptest.NewRequest("GET", test.rawURL, nil)
		if got := cacheKey(req.URL); got != test.want {
			t.Errorf("cacheKey(%q) = %q, want %q", test.rawURL, got, test.want)
		}
	}
}

func TestCache_PayloadTooLarge(t *testing.T) {
	TestMode = true
	defer func() { TestMode = false }()

	s, err := miniredis.Run()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	c := redis.NewClient(&redis.Options{Addr: s.Addr()})

	// 1.2MB of random bytes will not compress below 1MB.
	payload := make([]byte, 1200*1024)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}

	handler := NewCacher(c).Cache("test", ttl(time.Minute), nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(payload)
	}))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/large", nil)
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("got status %d, want 200", rec.Code)
	}
	if !bytes.Equal(rec.Body.Bytes(), payload) {
		t.Errorf("got body length %d, want %d", rec.Body.Len(), len(payload))
	}
	if s.Exists("/large") {
		t.Errorf("expected /large not to be cached in Redis, but it was found")
	}
}
