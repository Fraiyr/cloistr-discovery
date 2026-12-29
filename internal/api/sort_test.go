package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"git.aegis-hq.xyz/coldforge/cloistr-discovery/internal/cache"
)

// f64 returns a pointer to v, for populating cache.RelayEntry.UptimePercent
// in test fixtures.
func f64(v float64) *float64 { return &v }

// doRelays issues a GET to /api/v1/relays with the given query string and
// decodes the JSON response. It fails the test on a non-200 status.
func doRelays(t *testing.T, server *Server, query string) RelaysResponse {
	t.Helper()
	w := httptest.NewRecorder()
	server.RelaysHandler(w, httptest.NewRequest(http.MethodGet, "/api/v1/relays"+query, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d, want 200: %s", w.Code, w.Body.String())
	}
	var resp RelaysResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

// urlsOf returns the relay URLs from a response, in response order (NOT
// sorted) -- order is exactly what these tests are checking.
func urlsOf(resp RelaysResponse) []string {
	urls := make([]string, len(resp.Relays))
	for i, r := range resp.Relays {
		urls[i] = r.URL
	}
	return urls
}

func assertOrder(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

// R7: sort=latency|uptime|name must order ALL matches before paging, not
// just whatever landed on the first page. These fixtures have more matches
// than fit on one page, so a handler that only reorders the page it already
// sliced would fail even though a single, unpaged request might look right.
func seedSortFixtures(t *testing.T, server *Server) {
	t.Helper()
	ctx := context.Background()
	entries := []*cache.RelayEntry{
		{URL: "wss://b-slow.example", Name: "Bravo", Health: "online", LatencyMs: 500, UptimePercent: f64(90)},
		{URL: "wss://e-fastest.example", Name: "Echo", Health: "online", LatencyMs: 50, UptimePercent: f64(99.9)},
		{URL: "wss://a-unknown-latency.example", Name: "alpha", Health: "online", LatencyMs: 0, UptimePercent: f64(50)},
		{URL: "wss://d-mid.example", Name: "Delta", Health: "online", LatencyMs: 300, UptimePercent: f64(95)},
		{URL: "wss://c-fast.example", Name: "", Health: "online", LatencyMs: 100, UptimePercent: nil},
	}
	for _, e := range entries {
		if err := server.cache.SetRelayEntry(ctx, e, time.Hour); err != nil {
			t.Fatalf("seed %s: %v", e.URL, err)
		}
	}
}

func TestRelaysHandler_SortLatencyAsc(t *testing.T) {
	server, mr := setupTestServer(t)
	defer mr.Close()
	seedSortFixtures(t, server)

	// 5 matches, page size 2: page 1 must hold the globally fastest two
	// (50ms, 100ms), not whatever the first two happened to be before
	// sorting.
	resp := doRelays(t, server, "?sort=latency&limit=2&offset=0")
	assertOrder(t, urlsOf(resp), []string{"wss://e-fastest.example", "wss://c-fast.example"})
	if resp.Total != 5 {
		t.Fatalf("total = %d, want 5", resp.Total)
	}
}

func TestRelaysHandler_SortUptimeDesc(t *testing.T) {
	server, mr := setupTestServer(t)
	defer mr.Close()
	seedSortFixtures(t, server)

	// Default order for uptime is desc (most reliable first). Unknown
	// uptime (c-fast, nil) must land last even though desc would otherwise
	// put a "high" value first.
	resp := doRelays(t, server, "?sort=uptime&limit=10")
	assertOrder(t, urlsOf(resp), []string{
		"wss://e-fastest.example", // 99.9
		"wss://d-mid.example",     // 95
		"wss://b-slow.example",    // 90
		"wss://a-unknown-latency.example", // 50
		"wss://c-fast.example",    // nil -> last
	})
}

func TestRelaysHandler_SortNameAscCaseInsensitiveUnnamedLast(t *testing.T) {
	server, mr := setupTestServer(t)
	defer mr.Close()
	seedSortFixtures(t, server)

	// "alpha" (lowercase) must sort with "Bravo"/"Delta"/"Echo" as if all
	// were case-folded; the unnamed relay (c-fast, Name == "") goes last.
	resp := doRelays(t, server, "?sort=name&limit=10")
	assertOrder(t, urlsOf(resp), []string{
		"wss://a-unknown-latency.example", // alpha
		"wss://b-slow.example",            // Bravo
		"wss://d-mid.example",             // Delta
		"wss://e-fastest.example",         // Echo
		"wss://c-fast.example",            // "" -> last
	})
}

func TestRelaysHandler_SortMissingValuesLastBothDirections(t *testing.T) {
	server, mr := setupTestServer(t)
	defer mr.Close()
	seedSortFixtures(t, server)

	for _, tt := range []struct {
		query    string
		lastURL  string
	}{
		{"?sort=latency&order=asc&limit=10", "wss://a-unknown-latency.example"},
		{"?sort=latency&order=desc&limit=10", "wss://a-unknown-latency.example"},
		{"?sort=uptime&order=asc&limit=10", "wss://c-fast.example"},
		{"?sort=uptime&order=desc&limit=10", "wss://c-fast.example"},
		{"?sort=name&order=asc&limit=10", "wss://c-fast.example"},
		{"?sort=name&order=desc&limit=10", "wss://c-fast.example"},
	} {
		t.Run(tt.query, func(t *testing.T) {
			resp := doRelays(t, server, tt.query)
			urls := urlsOf(resp)
			if len(urls) == 0 {
				t.Fatal("no results")
			}
			if got := urls[len(urls)-1]; got != tt.lastURL {
				t.Fatalf("last = %q, want %q (full order %v)", got, tt.lastURL, urls)
			}
		})
	}
}

// R7, paging: offset pages must be disjoint and together reproduce the
// fully-sorted list, which only holds if sorting happens before the
// offset/limit slice is taken.
func TestRelaysHandler_SortPagingDisjointAndOrdered(t *testing.T) {
	server, mr := setupTestServer(t)
	defer mr.Close()
	seedSortFixtures(t, server)

	full := doRelays(t, server, "?sort=latency&limit=10")
	wantOrder := urlsOf(full)
	if len(wantOrder) != 5 {
		t.Fatalf("expected 5 relays, got %d", len(wantOrder))
	}

	var paged []string
	for offset := 0; offset < 5; offset += 2 {
		page := doRelays(t, server, fmt.Sprintf("?sort=latency&limit=2&offset=%d", offset))
		paged = append(paged, urlsOf(page)...)
	}
	assertOrder(t, paged, wantOrder)
}

func TestRelaysHandler_SortBadValues(t *testing.T) {
	server, mr := setupTestServer(t)
	defer mr.Close()
	seedSortFixtures(t, server)

	for _, query := range []string{
		"?sort=bogus",
		"?sort=latency&order=sideways",
	} {
		t.Run(query, func(t *testing.T) {
			w := httptest.NewRecorder()
			server.RelaysHandler(w, httptest.NewRequest(http.MethodGet, "/api/v1/relays"+query, nil))
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status %d, want 400: %s", w.Code, w.Body.String())
			}
		})
	}
}

// R7 says sort=latency|uptime|name must order matches; it says nothing about
// no sort at all, but today's arbitrary order defeats pagination, so absent
// a sort param the response must still be deterministic (by URL) across
// repeated identical requests.
func TestRelaysHandler_NoSortIsStableAcrossCalls(t *testing.T) {
	server, mr := setupTestServer(t)
	defer mr.Close()
	seedSortFixtures(t, server)

	first := urlsOf(doRelays(t, server, "?limit=10"))
	second := urlsOf(doRelays(t, server, "?limit=10"))
	assertOrder(t, second, first)

	want := []string{
		"wss://a-unknown-latency.example",
		"wss://b-slow.example",
		"wss://c-fast.example",
		"wss://d-mid.example",
		"wss://e-fastest.example",
	}
	assertOrder(t, first, want)
}
