package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"git.aegis-hq.xyz/coldforge/cloistr-discovery/internal/cache"
)

// seedHealthHistory records enough health-check history for url to clear
// the "at least 2 days of checks" gate R10 puts on general recommendations
// (see minHealthHistoryForRecommendation in recommend.go), while producing a
// specific 7-day uptime percentage so ranking-order tests are deterministic.
// pctSuccess must be a multiple of 10 (10 checks spread over 3 days).
func seedHealthHistory(t *testing.T, ctx context.Context, c *cache.Client, url string, pctSuccess int) {
	t.Helper()
	const totalChecks = 10
	successes := totalChecks * pctSuccess / 100
	now := time.Now()
	for i := 0; i < totalChecks; i++ {
		// Spaced 8h apart: the oldest check lands 72h (3 days) in the past,
		// comfortably past the 48h minimum.
		ts := now.Add(-time.Duration(totalChecks-i) * 8 * time.Hour)
		success := i < successes
		if err := c.RecordHealthCheck(ctx, url, success, ts); err != nil {
			t.Fatalf("seedHealthHistory(%s): %v", url, err)
		}
	}
}

func TestRecommendRelaysHandler(t *testing.T) {
	server, mr := setupTestServer(t)
	defer mr.Close()

	ctx := context.Background()

	// Setup test relays with varying attributes for scoring
	relayFast := &cache.RelayEntry{
		URL:           "wss://fast.relay.com",
		Name:          "Fast Relay",
		Health:        "online",
		LatencyMs:     50,
		SupportedNIPs: []int{1, 11, 42},
		CountryCode:   "US",
		LastChecked:   time.Now(),
	}
	relayMedium := &cache.RelayEntry{
		URL:           "wss://medium.relay.com",
		Name:          "Medium Relay",
		Health:        "online",
		LatencyMs:     200,
		SupportedNIPs: []int{1, 11},
		CountryCode:   "DE",
		LastChecked:   time.Now(),
	}
	relayDegraded := &cache.RelayEntry{
		URL:           "wss://degraded.relay.com",
		Name:          "Degraded Relay",
		Health:        "degraded",
		LatencyMs:     300,
		SupportedNIPs: []int{1, 42, 65},
		CountryCode:   "US",
		LastChecked:   time.Now(),
	}
	relayOffline := &cache.RelayEntry{
		URL:           "wss://offline.relay.com",
		Name:          "Offline Relay",
		Health:        "offline",
		LatencyMs:     0,
		SupportedNIPs: []int{1, 11, 42, 65},
		CountryCode:   "US",
		LastChecked:   time.Now(),
	}
	relayPaid := &cache.RelayEntry{
		URL:             "wss://paid.relay.com",
		Name:            "Paid Relay",
		Health:          "online",
		LatencyMs:       75,
		SupportedNIPs:   []int{1, 11, 42},
		CountryCode:     "JP",
		PaymentRequired: true,
		LastChecked:     time.Now(),
	}
	relayAuth := &cache.RelayEntry{
		URL:           "wss://auth.relay.com",
		Name:          "Auth Relay",
		Health:        "online",
		LatencyMs:     100,
		SupportedNIPs: []int{1, 42},
		CountryCode:   "UK",
		AuthRequired:  true,
		LastChecked:   time.Now(),
	}

	// Insert all relays
	server.cache.SetRelayEntry(ctx, relayFast, time.Hour)
	server.cache.SetRelayEntry(ctx, relayMedium, time.Hour)
	server.cache.SetRelayEntry(ctx, relayDegraded, time.Hour)
	server.cache.SetRelayEntry(ctx, relayOffline, time.Hour)
	server.cache.SetRelayEntry(ctx, relayPaid, time.Hour)
	server.cache.SetRelayEntry(ctx, relayAuth, time.Hour)

	// R10 drops any relay with fewer than 2 days of health-check history, so
	// every relay these subtests expect to see recommended needs history.
	// Distinct uptime percentages make the "ranked by 7-day uptime, then
	// latency" order deterministic and checkable below. relayPaid is left
	// without history: it is dropped unconditionally on payment_required
	// regardless, and relayOffline is dropped on health before the history
	// check even runs.
	seedHealthHistory(t, ctx, server.cache, relayFast.URL, 100)
	seedHealthHistory(t, ctx, server.cache, relayAuth.URL, 90)
	seedHealthHistory(t, ctx, server.cache, relayMedium.URL, 80)
	seedHealthHistory(t, ctx, server.cache, relayDegraded.URL, 60)

	tests := []struct {
		name           string
		method         string
		queryParams    string
		wantStatusCode int
		wantMinResults int
		wantMaxResults int
		checkResults   func(t *testing.T, resp RecommendationResponse)
	}{
		{
			name:           "method not allowed",
			method:         http.MethodPost,
			queryParams:    "",
			wantStatusCode: http.StatusMethodNotAllowed,
		},
		{
			// R10: a relay a newcomer cannot freely use (payment required)
			// is never recommended, no matter the score it would otherwise
			// earn. relayPaid is online with the lowest latency of all the
			// fixtures, so this also guards against score-only sorting
			// sneaking it back to the top.
			name:           "default returns usable relays ranked by 7-day uptime then latency",
			method:         http.MethodGet,
			queryParams:    "",
			wantStatusCode: http.StatusOK,
			wantMinResults: 4, // All except offline (health) and paid (R10)
			wantMaxResults: 4,
			checkResults: func(t *testing.T, resp RecommendationResponse) {
				for _, rec := range resp.Recommendations {
					if rec.Relay.Health == "offline" {
						t.Error("offline relay should be excluded from recommendations")
					}
					if rec.Relay.PaymentRequired {
						t.Error("a relay that requires payment should never be recommended (R10)")
					}
				}
				// Verify sorted by 7-day uptime descending, then latency
				// ascending on ties (R10/R21), not by the point score.
				for i := 1; i < len(resp.Recommendations); i++ {
					prev, cur := resp.Recommendations[i-1], resp.Recommendations[i]
					prevUptime, curUptime := uptimeOrZero(prev.Uptime7d), uptimeOrZero(cur.Uptime7d)
					if curUptime > prevUptime {
						t.Errorf("not sorted by 7-day uptime: index %d (%.0f%%) ranks above %d (%.0f%%)",
							i, curUptime, i-1, prevUptime)
						continue
					}
					if curUptime == prevUptime && cur.Relay.LatencyMs < prev.Relay.LatencyMs {
						t.Errorf("tied on uptime but not sorted by latency ascending at index %d", i)
					}
				}
			},
		},
		{
			name:           "limit parameter works",
			method:         http.MethodGet,
			queryParams:    "?limit=3",
			wantStatusCode: http.StatusOK,
			wantMinResults: 3,
			wantMaxResults: 3,
			checkResults: func(t *testing.T, resp RecommendationResponse) {
				if len(resp.Recommendations) != 3 {
					t.Errorf("expected 3 results, got %d", len(resp.Recommendations))
				}
				// Total should still reflect all matching (usable) relays.
				if resp.Total < 4 {
					t.Errorf("total should be >= 4, got %d", resp.Total)
				}
			},
		},
		{
			name:           "NIP filter boosts matching relays",
			method:         http.MethodGet,
			queryParams:    "?nips=42",
			wantStatusCode: http.StatusOK,
			checkResults: func(t *testing.T, resp RecommendationResponse) {
				// Relays supporting NIP-42 should have higher scores
				for _, rec := range resp.Recommendations {
					hasNIP42 := false
					for _, nip := range rec.Relay.SupportedNIPs {
						if nip == 42 {
							hasNIP42 = true
							break
						}
					}
					if hasNIP42 {
						foundReason := false
						for _, reason := range rec.Reasons {
							if reason == "supports_requested_nips" {
								foundReason = true
								break
							}
						}
						if !foundReason {
							t.Errorf("relay %s supports NIP-42 but missing 'supports_requested_nips' reason", rec.Relay.URL)
						}
					}
				}
				// Verify criteria is captured
				if len(resp.Criteria.NIPs) != 1 || resp.Criteria.NIPs[0] != 42 {
					t.Errorf("criteria NIPs not captured correctly: %v", resp.Criteria.NIPs)
				}
			},
		},
		{
			name:           "region filter boosts matching relays",
			method:         http.MethodGet,
			queryParams:    "?region=US",
			wantStatusCode: http.StatusOK,
			checkResults: func(t *testing.T, resp RecommendationResponse) {
				// US relays should be boosted (fast and degraded are US)
				for _, rec := range resp.Recommendations {
					if rec.Relay.CountryCode == "US" {
						foundRegion := false
						for _, reason := range rec.Reasons {
							if reason == "region_match" {
								foundRegion = true
								break
							}
						}
						if !foundRegion {
							t.Errorf("relay %s is in US but missing 'region_match' reason", rec.Relay.URL)
						}
					}
				}
				if resp.Criteria.Region != "US" {
					t.Errorf("criteria region not captured: got %s, want US", resp.Criteria.Region)
				}
			},
		},
		{
			name:           "exclude_auth filters out auth relays",
			method:         http.MethodGet,
			queryParams:    "?exclude_auth=true",
			wantStatusCode: http.StatusOK,
			checkResults: func(t *testing.T, resp RecommendationResponse) {
				for _, rec := range resp.Recommendations {
					if rec.Relay.AuthRequired {
						t.Errorf("relay %s requires auth but should be excluded", rec.Relay.URL)
					}
				}
				if !resp.Criteria.ExcludeAuth {
					t.Error("criteria exclude_auth not captured")
				}
			},
		},
		{
			name:           "exclude_payment filters out paid relays",
			method:         http.MethodGet,
			queryParams:    "?exclude_payment=true",
			wantStatusCode: http.StatusOK,
			checkResults: func(t *testing.T, resp RecommendationResponse) {
				for _, rec := range resp.Recommendations {
					if rec.Relay.PaymentRequired {
						t.Errorf("relay %s requires payment but should be excluded", rec.Relay.URL)
					}
				}
				if !resp.Criteria.ExcludePayment {
					t.Error("criteria exclude_payment not captured")
				}
			},
		},
		{
			name:           "combined filters",
			method:         http.MethodGet,
			queryParams:    "?nips=1,42&region=US&exclude_payment=true&limit=2",
			wantStatusCode: http.StatusOK,
			checkResults: func(t *testing.T, resp RecommendationResponse) {
				if len(resp.Recommendations) > 2 {
					t.Errorf("expected max 2 results, got %d", len(resp.Recommendations))
				}
				for _, rec := range resp.Recommendations {
					if rec.Relay.PaymentRequired {
						t.Error("paid relay should be excluded")
					}
				}
				// Top result should be fast.relay.com (online, US, low latency, supports 1 & 42)
				if len(resp.Recommendations) > 0 {
					if resp.Recommendations[0].Relay.URL != "wss://fast.relay.com" {
						t.Logf("expected fast.relay.com as top recommendation, got %s (score: %d)",
							resp.Recommendations[0].Relay.URL, resp.Recommendations[0].Score)
					}
				}
			},
		},
		{
			name:           "max limit is enforced",
			method:         http.MethodGet,
			queryParams:    "?limit=100",
			wantStatusCode: http.StatusOK,
			checkResults: func(t *testing.T, resp RecommendationResponse) {
				// maxRecommendLimit is 50
				if len(resp.Recommendations) > 50 {
					t.Errorf("limit should be capped at 50, got %d results", len(resp.Recommendations))
				}
			},
		},
		{
			name:           "invalid limit defaults to default",
			method:         http.MethodGet,
			queryParams:    "?limit=abc",
			wantStatusCode: http.StatusOK,
			checkResults: func(t *testing.T, resp RecommendationResponse) {
				// defaultRecommendLimit is 10, but we only have 5 relays
				if len(resp.Recommendations) > 10 {
					t.Errorf("invalid limit should default to 10, got %d results", len(resp.Recommendations))
				}
			},
		},
		{
			name:           "region case insensitive",
			method:         http.MethodGet,
			queryParams:    "?region=us",
			wantStatusCode: http.StatusOK,
			checkResults: func(t *testing.T, resp RecommendationResponse) {
				if resp.Criteria.Region != "US" {
					t.Errorf("region should be uppercased: got %s, want US", resp.Criteria.Region)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, "/api/v1/relays/recommend"+tt.queryParams, nil)
			w := httptest.NewRecorder()

			server.RecommendRelaysHandler(w, req)

			resp := w.Result()
			defer resp.Body.Close()

			if resp.StatusCode != tt.wantStatusCode {
				t.Errorf("RecommendRelaysHandler() status = %v, want %v", resp.StatusCode, tt.wantStatusCode)
				return
			}

			if tt.wantStatusCode != http.StatusOK {
				return
			}

			var recResp RecommendationResponse
			if err := json.NewDecoder(resp.Body).Decode(&recResp); err != nil {
				t.Fatalf("failed to decode response: %v", err)
			}

			if tt.wantMinResults > 0 && len(recResp.Recommendations) < tt.wantMinResults {
				t.Errorf("got %d results, want at least %d", len(recResp.Recommendations), tt.wantMinResults)
			}
			if tt.wantMaxResults > 0 && len(recResp.Recommendations) > tt.wantMaxResults {
				t.Errorf("got %d results, want at most %d", len(recResp.Recommendations), tt.wantMaxResults)
			}

			if tt.checkResults != nil {
				tt.checkResults(t, recResp)
			}
		})
	}
}

func TestRecommendRelaysHandler_EmptyCache(t *testing.T) {
	server, mr := setupTestServer(t)
	defer mr.Close()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/relays/recommend", nil)
	w := httptest.NewRecorder()

	server.RecommendRelaysHandler(w, req)

	resp := w.Result()
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected status 200, got %d", resp.StatusCode)
	}

	var recResp RecommendationResponse
	if err := json.NewDecoder(resp.Body).Decode(&recResp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if len(recResp.Recommendations) != 0 {
		t.Errorf("expected 0 recommendations, got %d", len(recResp.Recommendations))
	}

	if recResp.Total != 0 {
		t.Errorf("expected total 0, got %d", recResp.Total)
	}
}

func TestRecommendRelaysHandler_ContentType(t *testing.T) {
	server, mr := setupTestServer(t)
	defer mr.Close()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/relays/recommend", nil)
	w := httptest.NewRecorder()

	server.RecommendRelaysHandler(w, req)

	resp := w.Result()
	defer resp.Body.Close()

	contentType := resp.Header.Get("Content-Type")
	if contentType != "application/json" {
		t.Errorf("Content-Type = %v, want application/json", contentType)
	}
}

func TestRecommendRelaysHandler_InputValidation(t *testing.T) {
	server, mr := setupTestServer(t)
	defer mr.Close()

	ctx := context.Background()

	// Add one relay for testing
	testRelay := &cache.RelayEntry{
		URL:           "wss://test.relay.com",
		Name:          "Test Relay",
		Health:        "online",
		LatencyMs:     50,
		SupportedNIPs: []int{1, 11, 42},
		CountryCode:   "US",
		LastChecked:   time.Now(),
	}
	server.cache.SetRelayEntry(ctx, testRelay, time.Hour)

	tests := []struct {
		name          string
		queryParams   string
		checkCriteria func(t *testing.T, criteria RecommendationInputs)
	}{
		{
			name:        "invalid region length ignored (too long)",
			queryParams: "?region=USA",
			checkCriteria: func(t *testing.T, criteria RecommendationInputs) {
				if criteria.Region != "" {
					t.Errorf("expected empty region for invalid length, got %s", criteria.Region)
				}
			},
		},
		{
			name:        "invalid region length ignored (too short)",
			queryParams: "?region=U",
			checkCriteria: func(t *testing.T, criteria RecommendationInputs) {
				if criteria.Region != "" {
					t.Errorf("expected empty region for invalid length, got %s", criteria.Region)
				}
			},
		},
		{
			name:        "NIP values above max are ignored",
			queryParams: "?nips=1,99999",
			checkCriteria: func(t *testing.T, criteria RecommendationInputs) {
				if len(criteria.NIPs) != 1 {
					t.Errorf("expected 1 NIP (99999 ignored), got %d", len(criteria.NIPs))
				}
				if len(criteria.NIPs) > 0 && criteria.NIPs[0] != 1 {
					t.Errorf("expected NIP 1, got %d", criteria.NIPs[0])
				}
			},
		},
		{
			name:        "negative NIP values are ignored",
			queryParams: "?nips=-1,42",
			checkCriteria: func(t *testing.T, criteria RecommendationInputs) {
				if len(criteria.NIPs) != 1 {
					t.Errorf("expected 1 NIP (-1 ignored), got %d", len(criteria.NIPs))
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/relays/recommend"+tt.queryParams, nil)
			w := httptest.NewRecorder()

			server.RecommendRelaysHandler(w, req)

			resp := w.Result()
			defer resp.Body.Close()

			if resp.StatusCode != http.StatusOK {
				t.Fatalf("expected status 200, got %d", resp.StatusCode)
			}

			var recResp RecommendationResponse
			if err := json.NewDecoder(resp.Body).Decode(&recResp); err != nil {
				t.Fatalf("failed to decode response: %v", err)
			}

			tt.checkCriteria(t, recResp.Criteria)
		})
	}
}

func TestScoreRelay(t *testing.T) {
	tests := []struct {
		name           string
		entry          *cache.RelayEntry
		criteria       RecommendationInputs
		wantMinScore   int
		wantMaxScore   int
		wantReasons    []string
		notWantReasons []string
	}{
		{
			name: "online relay with low latency, no restrictions",
			entry: &cache.RelayEntry{
				Health:    "online",
				LatencyMs: 50,
			},
			criteria:     RecommendationInputs{},
			wantMinScore: scoreHealthOnline + scoreLowLatency + scoreNoAuth + scoreNoPayment, // 100 + 15 + 10 + 10 = 135
			wantMaxScore: 135,
			wantReasons:  []string{"online", "low_latency", "no_auth_required", "free"},
		},
		{
			name: "degraded relay",
			entry: &cache.RelayEntry{
				Health:    "degraded",
				LatencyMs: 500,
			},
			criteria:     RecommendationInputs{},
			wantMinScore: scoreHealthDegraded + scoreHighLatency + scoreNoAuth + scoreNoPayment, // 50 + 5 + 10 + 10 = 75
			wantReasons:  []string{"degraded", "acceptable_latency"},
		},
		{
			name: "NIP match scoring",
			entry: &cache.RelayEntry{
				Health:        "online",
				LatencyMs:     200,
				SupportedNIPs: []int{1, 11, 42, 65},
			},
			criteria:     RecommendationInputs{NIPs: []int{42, 65, 99}},
			wantMinScore: scoreHealthOnline + scoreMedLatency + scorePerNIPMatch*2 + scoreNoAuth + scoreNoPayment, // 100 + 10 + 20 + 10 + 10 = 150
			wantReasons:  []string{"supports_requested_nips"},
		},
		{
			name: "region match",
			entry: &cache.RelayEntry{
				Health:      "online",
				LatencyMs:   100,
				CountryCode: "US",
			},
			criteria:     RecommendationInputs{Region: "US"},
			wantMinScore: scoreHealthOnline + scoreMedLatency + scoreRegionMatch + scoreNoAuth + scoreNoPayment,
			wantReasons:  []string{"region_match"},
		},
		{
			name: "paid relay doesn't get free bonus",
			entry: &cache.RelayEntry{
				Health:          "online",
				LatencyMs:       50,
				PaymentRequired: true,
			},
			criteria:       RecommendationInputs{},
			wantMinScore:   scoreHealthOnline + scoreLowLatency + scoreNoAuth, // No payment bonus
			wantMaxScore:   scoreHealthOnline + scoreLowLatency + scoreNoAuth,
			notWantReasons: []string{"free"},
		},
		{
			// R10/R21: auth_required is not a barrier to recommending a
			// relay (relay.cloistr.xyz asks for sign-in and must stay
			// ranked). It is "ranked a little lower" via a small, explicit
			// penalty instead of simply missing the no-auth bonus, and it
			// carries "asks_sign_in" so the website can label it.
			name: "auth relay carries a small penalty and the asks_sign_in reason, not excluded",
			entry: &cache.RelayEntry{
				Health:       "online",
				LatencyMs:    50,
				AuthRequired: true,
			},
			criteria:       RecommendationInputs{},
			wantMinScore:   scoreHealthOnline + scoreLowLatency + scoreNoPayment - scoreAuthRequiredPenalty,
			wantMaxScore:   scoreHealthOnline + scoreLowLatency + scoreNoPayment - scoreAuthRequiredPenalty,
			wantReasons:    []string{"asks_sign_in"},
			notWantReasons: []string{"no_auth_required"},
		},
		{
			// Scoring must never special-case relay.cloistr.xyz: an
			// otherwise-identical auth-required relay scores the same no
			// matter whose relay it is. (See
			// TestScoreRelay_NoBoostForCloistrsOwnRelay for the direct
			// comparison.)
			name: "cloistr's own relay gets no special boost",
			entry: &cache.RelayEntry{
				URL:          "wss://relay.cloistr.xyz",
				Health:       "online",
				LatencyMs:    50,
				AuthRequired: true,
			},
			criteria:       RecommendationInputs{},
			wantMinScore:   scoreHealthOnline + scoreLowLatency + scoreNoPayment - scoreAuthRequiredPenalty,
			wantMaxScore:   scoreHealthOnline + scoreLowLatency + scoreNoPayment - scoreAuthRequiredPenalty,
			wantReasons:    []string{"asks_sign_in"},
			notWantReasons: []string{"no_auth_required"},
		},
		{
			name: "no latency score for very slow relay",
			entry: &cache.RelayEntry{
				Health:    "online",
				LatencyMs: 2000,
			},
			criteria:       RecommendationInputs{},
			wantMinScore:   scoreHealthOnline + scoreNoAuth + scoreNoPayment, // No latency bonus
			notWantReasons: []string{"low_latency", "medium_latency", "acceptable_latency"},
		},
		{
			name: "no latency score for zero latency (unknown)",
			entry: &cache.RelayEntry{
				Health:    "online",
				LatencyMs: 0,
			},
			criteria:       RecommendationInputs{},
			wantMinScore:   scoreHealthOnline + scoreNoAuth + scoreNoPayment,
			notWantReasons: []string{"low_latency", "medium_latency", "acceptable_latency"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			score, reasons := scoreRelay(tt.entry, tt.criteria)

			if score < tt.wantMinScore {
				t.Errorf("score = %d, want at least %d", score, tt.wantMinScore)
			}
			if tt.wantMaxScore > 0 && score > tt.wantMaxScore {
				t.Errorf("score = %d, want at most %d", score, tt.wantMaxScore)
			}

			// Check for wanted reasons
			for _, wantReason := range tt.wantReasons {
				found := false
				for _, r := range reasons {
					if r == wantReason {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("missing expected reason %q in %v", wantReason, reasons)
				}
			}

			// Check for unwanted reasons
			for _, notWantReason := range tt.notWantReasons {
				for _, r := range reasons {
					if r == notWantReason {
						t.Errorf("found unexpected reason %q in %v", notWantReason, reasons)
						break
					}
				}
			}
		})
	}
}

// TestScoreRelay_NoBoostForCloistrsOwnRelay locks in: "No relay gets a boost
// for being ours: relay.cloistr.xyz is scored like every other relay."
func TestScoreRelay_NoBoostForCloistrsOwnRelay(t *testing.T) {
	criteria := RecommendationInputs{}
	cloistrs := &cache.RelayEntry{URL: "wss://relay.cloistr.xyz", Health: "online", LatencyMs: 80, AuthRequired: true}
	someoneElses := &cache.RelayEntry{URL: "wss://someone-elses-relay.example.com", Health: "online", LatencyMs: 80, AuthRequired: true}

	cloistrScore, _ := scoreRelay(cloistrs, criteria)
	otherScore, _ := scoreRelay(someoneElses, criteria)
	if cloistrScore != otherScore {
		t.Errorf("relay.cloistr.xyz scored %d, an identical relay elsewhere scored %d; cloistr's own relay must get no boost", cloistrScore, otherScore)
	}
}

// TestDescriptionLimitsRelay covers the small, documented heuristic that
// drops a relay whose NIP-11 description says it only accepts certain event
// kinds or only serves one app.
func TestDescriptionLimitsRelay(t *testing.T) {
	tests := []struct {
		name        string
		description string
		want        bool
	}{
		{"profiles.nostr1.com: accepted kinds list", "This relay is for profiles.\nCurrently accepted kinds are: 0 profiles 10002 relay list 3 ...", true},
		{"Holy Fit Exclusive Relay: strictly for one app's kinds", "This relay is strictly for Holy Fit (Kind 1359), Wellbeing Badges (Kinds 8, 30008, ...)", true},
		{"Fundstr Relay: for the X app", "A stable relay for the Fundstr app.", true},
		{"SFS Broadcast Relay: write-focused broadcast relay", "SFS Broadcast Relay - write-focused managed relay", true},
		{"write-only phrasing", "A write-only relay used to mirror events elsewhere.", true},
		{"only accepts phrasing", "This relay only accepts kind 1 notes from verified members.", true},
		{"exclusive phrasing", "An exclusive relay for paying members' private notes.", true},
		{"case insensitive match", "STRICTLY FOR internal company use.", true},
		{"ordinary general-purpose relay", "A general purpose relay for everyone.", false},
		{"plain software-name description", "Damus strfry relay", false},
		{"empty description", "", false},
		{"mentions an app without the narrowing phrase", "Works great with the Fundstr app, among many others.", false},
		// Review of !40: substrings dropped ordinary relays.
		{"exclusively is not exclusive", "A relay exclusively Japanese-language, open to all.", false},
		{"rebroadcast is not a broadcast relay", "Public relay; we rebroadcast notes to other relays.", false},
		{"broadcasting is not a broadcast relay", "General relay, broadcasting to the wider network.", false},
		{"inclusive is not exclusive", "An inclusive community relay for everyone.", false},
		{"broadcast relay as a phrase", "A broadcast relay for one publisher.", true},
		// Live 2026-12-29: these ranked in the top 10 though nobody else can write.
		{"only the owner may write", "Personal relay. Write policy: only the owner may write; everyone may read.", true},
		{"whitelisted community relay", "A whitelisted nostr relay for the Arabia community", true},
		{"owner-only phrasing", "Owner-only writes, public reads.", true},
		{"owner mentioned without a limit", "Run by its owner for everyone; anyone may write.", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := descriptionLimitsRelay(tt.description); got != tt.want {
				t.Errorf("descriptionLimitsRelay(%q) = %v, want %v", tt.description, got, tt.want)
			}
		})
	}
}

// TestDropReasonForRelay covers the combined R10 drop rule: payment
// required, limitation.restricted_writes, or a limiting description.
// auth_required alone must never produce a drop reason.
func TestDropReasonForRelay(t *testing.T) {
	tests := []struct {
		name  string
		entry *cache.RelayEntry
		want  string
	}{
		{"payment required", &cache.RelayEntry{PaymentRequired: true}, "payment_required"},
		{"restricted writes", &cache.RelayEntry{RestrictedWrites: true}, "restricted_writes"},
		{"limited audience description", &cache.RelayEntry{Description: "This relay is strictly for Holy Fit (Kind 1359), Wellbeing Badges (Kinds 8, 30008, ...)"}, "limited_audience_description"},
		{"auth required alone is not a drop reason", &cache.RelayEntry{AuthRequired: true}, ""},
		{"ordinary usable relay", &cache.RelayEntry{Description: "A general purpose relay for everyone."}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := dropReasonForRelay(tt.entry); got != tt.want {
				t.Errorf("dropReasonForRelay() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestRecommendRelaysHandler_DropsUnusableRelays is the integration-level
// regression test for R10/R21's Live FAIL evidence.
func TestRecommendRelaysHandler_DropsUnusableRelays(t *testing.T) {
	server, mr := setupTestServer(t)
	defer mr.Close()
	ctx := context.Background()

	bad := []*cache.RelayEntry{
		{URL: "wss://profiles.nostr1.com", Name: "profiles.nostr1.com", Description: "This relay is for profiles.\nCurrently accepted kinds are: 0 profiles 10002 relay list 3 ...", Health: "online", LatencyMs: 40},
		{URL: "wss://holyfit.example.com", Name: "Holy Fit Exclusive Relay", Description: "This relay is strictly for Holy Fit (Kind 1359), Wellbeing Badges (Kinds 8, 30008, ...)", Health: "online", LatencyMs: 40},
		{URL: "wss://fundstr.example.com", Name: "Fundstr Relay", Description: "A stable relay for the Fundstr app.", Health: "online", LatencyMs: 40},
		{URL: "wss://sfs-broadcast.example.com", Name: "SFS Broadcast Relay", Description: "SFS Broadcast Relay - write-focused managed relay", Health: "online", LatencyMs: 40},
		{URL: "wss://paid.example.com", Name: "Paid Relay", Description: "A general purpose relay for everyone.", Health: "online", LatencyMs: 40, PaymentRequired: true},
		{URL: "wss://invite-only.example.com", Name: "Invite Only Relay", Description: "A general purpose relay for everyone.", Health: "online", LatencyMs: 40, RestrictedWrites: true},
	}
	good := &cache.RelayEntry{URL: "wss://good.example.com", Name: "A Good Relay", Description: "A general purpose relay for everyone.", Health: "online", LatencyMs: 40}

	for _, e := range bad {
		if err := server.cache.SetRelayEntry(ctx, e, time.Hour); err != nil {
			t.Fatalf("SetRelayEntry(%s): %v", e.URL, err)
		}
		seedHealthHistory(t, ctx, server.cache, e.URL, 100)
	}
	if err := server.cache.SetRelayEntry(ctx, good, time.Hour); err != nil {
		t.Fatalf("SetRelayEntry(%s): %v", good.URL, err)
	}
	seedHealthHistory(t, ctx, server.cache, good.URL, 100)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/relays/recommend?limit=50", nil)
	w := httptest.NewRecorder()
	server.RecommendRelaysHandler(w, req)

	resp := w.Result()
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var recResp RecommendationResponse
	if err := json.NewDecoder(resp.Body).Decode(&recResp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	seen := make(map[string]bool)
	for _, rec := range recResp.Recommendations {
		seen[rec.Relay.URL] = true
	}
	for _, e := range bad {
		if seen[e.URL] {
			t.Errorf("%s (%s) must never be recommended, but it was", e.Name, e.URL)
		}
	}
	if !seen[good.URL] {
		t.Errorf("%s should have been recommended, got: %v", good.URL, recResp.Recommendations)
	}
}

// TestRecommendRelaysHandler_RequiresTwoDaysOfHistory covers R10's "fewer
// than 2 days of checks" drop rule.
func TestRecommendRelaysHandler_RequiresTwoDaysOfHistory(t *testing.T) {
	server, mr := setupTestServer(t)
	defer mr.Close()
	ctx := context.Background()

	brandNew := &cache.RelayEntry{URL: "wss://brand-new.example.com", Name: "Brand New Relay", Description: "A general purpose relay for everyone.", Health: "online", LatencyMs: 40}
	noHistoryAtAll := &cache.RelayEntry{URL: "wss://never-checked.example.com", Name: "Never Checked Relay", Description: "A general purpose relay for everyone.", Health: "online", LatencyMs: 40}
	established := &cache.RelayEntry{URL: "wss://established.example.com", Name: "Established Relay", Description: "A general purpose relay for everyone.", Health: "online", LatencyMs: 40}

	for _, e := range []*cache.RelayEntry{brandNew, noHistoryAtAll, established} {
		if err := server.cache.SetRelayEntry(ctx, e, time.Hour); err != nil {
			t.Fatalf("SetRelayEntry(%s): %v", e.URL, err)
		}
	}

	now := time.Now()
	for i := 0; i < 5; i++ {
		ts := now.Add(-time.Duration(i) * time.Hour)
		if err := server.cache.RecordHealthCheck(ctx, brandNew.URL, true, ts); err != nil {
			t.Fatalf("RecordHealthCheck: %v", err)
		}
	}
	seedHealthHistory(t, ctx, server.cache, established.URL, 100)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/relays/recommend?limit=50", nil)
	w := httptest.NewRecorder()
	server.RecommendRelaysHandler(w, req)

	resp := w.Result()
	defer resp.Body.Close()
	var recResp RecommendationResponse
	if err := json.NewDecoder(resp.Body).Decode(&recResp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	seen := make(map[string]bool)
	for _, rec := range recResp.Recommendations {
		seen[rec.Relay.URL] = true
	}
	if seen[brandNew.URL] {
		t.Error("a relay checked for only a few hours should be dropped for too little history")
	}
	if seen[noHistoryAtAll.URL] {
		t.Error("a relay with no health-check history at all should be dropped")
	}
	if !seen[established.URL] {
		t.Errorf("a relay with 3 days of history should be recommended, got: %v", recResp.Recommendations)
	}
}

// relayCloistrXyzNIP11JSON is the real NIP-11 document served by
// relay.cloistr.xyz, fetched 2026-12-29 via:
//
//	curl -s -H 'Accept: application/nostr+json' https://relay.cloistr.xyz
//
// Used verbatim so the "auth alone is not a barrier" behavior is tested
// against production data, not a stand-in.
const relayCloistrXyzNIP11JSON = `{"name":"Cloistr Relay","description":"Cloistr Nostr relay - built with khatru","pubkey":"ac16282f720514d926a57b5c13f02d1f4e32bd6fe3e00f713f50964571685f62","contact":"lockesmith@cloistr.xyz","supported_nips":[1,9,11,13,17,22,33,40,42,45,46,50,57,59,70,86,94],"software":"https://git.aegis-hq.xyz/coldforge/cloistr-relay","version":"6f1b70c9","limitation":{"max_message_length":512000,"created_at_lower_limit":0,"created_at_upper_limit":300,"auth_required":true,"payment_required":false,"restricted_writes":false},"icon":"","banner":""}`

// TestRecommendRelaysHandler_AuthRequiredRelayStaysRanked uses
// relay.cloistr.xyz's real NIP-11 document and checks R10/R21's core claim.
func TestRecommendRelaysHandler_AuthRequiredRelayStaysRanked(t *testing.T) {
	server, mr := setupTestServer(t)
	defer mr.Close()
	ctx := context.Background()

	var fixture struct {
		Name          string `json:"name"`
		Description   string `json:"description"`
		SupportedNIPs []int  `json:"supported_nips"`
		Limitation    struct {
			AuthRequired     bool `json:"auth_required"`
			PaymentRequired  bool `json:"payment_required"`
			RestrictedWrites bool `json:"restricted_writes"`
		} `json:"limitation"`
	}
	if err := json.Unmarshal([]byte(relayCloistrXyzNIP11JSON), &fixture); err != nil {
		t.Fatalf("failed to parse relay.cloistr.xyz fixture: %v", err)
	}
	if !fixture.Limitation.AuthRequired || fixture.Limitation.PaymentRequired || fixture.Limitation.RestrictedWrites {
		t.Fatalf("fixture sanity check failed: %+v", fixture.Limitation)
	}

	cloistrs := &cache.RelayEntry{
		URL: "wss://relay.cloistr.xyz", Name: fixture.Name, Description: fixture.Description,
		SupportedNIPs: fixture.SupportedNIPs, Health: "online", LatencyMs: 80,
		AuthRequired: fixture.Limitation.AuthRequired, PaymentRequired: fixture.Limitation.PaymentRequired,
		RestrictedWrites: fixture.Limitation.RestrictedWrites,
	}
	noAuthTwin := &cache.RelayEntry{URL: "wss://twin.example.com", Name: "Twin Relay", Health: "online", LatencyMs: 80}

	for _, e := range []*cache.RelayEntry{cloistrs, noAuthTwin} {
		if err := server.cache.SetRelayEntry(ctx, e, time.Hour); err != nil {
			t.Fatalf("SetRelayEntry(%s): %v", e.URL, err)
		}
		seedHealthHistory(t, ctx, server.cache, e.URL, 100)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/relays/recommend?limit=50", nil)
	w := httptest.NewRecorder()
	server.RecommendRelaysHandler(w, req)

	resp := w.Result()
	defer resp.Body.Close()
	var recResp RecommendationResponse
	if err := json.NewDecoder(resp.Body).Decode(&recResp); err != nil {
		t.Fatalf("decode: %v", err)
	}

	var cloistrRec, twinRec *RecommendedRelay
	for i := range recResp.Recommendations {
		switch recResp.Recommendations[i].Relay.URL {
		case cloistrs.URL:
			cloistrRec = &recResp.Recommendations[i]
		case noAuthTwin.URL:
			twinRec = &recResp.Recommendations[i]
		}
	}

	if cloistrRec == nil {
		t.Fatalf("relay.cloistr.xyz was dropped from recommendations entirely, got: %v", recResp.Recommendations)
	}
	if !cloistrRec.AsksSignIn {
		t.Error("relay.cloistr.xyz should carry asks_sign_in=true")
	}
	if twinRec == nil {
		t.Fatalf("the no-auth twin relay was unexpectedly dropped, got: %v", recResp.Recommendations)
	}
	if twinRec.AsksSignIn {
		t.Error("the no-auth twin relay should not carry asks_sign_in")
	}
	if cloistrRec.Score >= twinRec.Score {
		t.Errorf("relay.cloistr.xyz (auth) scored %d, should be a little lower than its no-auth twin's %d", cloistrRec.Score, twinRec.Score)
	}
}

// Review of !40: a cache error reading one relay's history skipped that
// relay, so a Redis blip gave 200 with a near-empty list. It is a 503.
func TestRecommendRelaysHandler_HistoryReadErrorIsUnavailable(t *testing.T) {
	server, mr := setupTestServer(t)
	defer mr.Close()
	ctx := context.Background()

	ok := &cache.RelayEntry{URL: "wss://ok.example.com", Name: "OK", Description: "A general purpose relay for everyone.", Health: "online", LatencyMs: 40}
	broken := &cache.RelayEntry{URL: "wss://broken.example.com", Name: "Broken", Description: "A general purpose relay for everyone.", Health: "online", LatencyMs: 40}
	for _, e := range []*cache.RelayEntry{ok, broken} {
		if err := server.cache.SetRelayEntry(ctx, e, time.Hour); err != nil {
			t.Fatalf("SetRelayEntry(%s): %v", e.URL, err)
		}
	}
	seedHealthHistory(t, ctx, server.cache, ok.URL, 100)
	// A plain string where the history sorted set should be: ZRANGEBYSCORE
	// fails with WRONGTYPE, as a failing cache would.
	if err := mr.Set("relay:health:history:"+broken.URL, "not-a-zset"); err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	server.RecommendRelaysHandler(w, httptest.NewRequest(http.MethodGet, "/api/v1/relays/recommend?limit=50", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d; want 503 when relay history cannot be read (body %q)", w.Code, w.Body.String())
	}
}

// Live 2026-12-29: path aliases of one server took several of the top slots
// (strfry.bonsai.com and strfry.bonsai.com/vertex-whiskey-yankee; the same
// host with and without :443). A newcomer gets one slot per host: its best.
func TestRecommendRelaysHandler_OneSlotPerHost(t *testing.T) {
	server, mr := setupTestServer(t)
	defer mr.Close()
	ctx := context.Background()

	entries := []*cache.RelayEntry{
		{URL: "wss://same.example.com", Name: "Same", Description: "A general purpose relay for everyone.", Health: "online", LatencyMs: 20},
		{URL: "wss://same.example.com/alias-one", Name: "Same alias", Description: "A general purpose relay for everyone.", Health: "online", LatencyMs: 10},
		{URL: "wss://same.example.com:443/alias-two", Name: "Same port", Description: "A general purpose relay for everyone.", Health: "online", LatencyMs: 15},
		{URL: "wss://other.example.com", Name: "Other", Description: "A general purpose relay for everyone.", Health: "online", LatencyMs: 30},
	}
	for _, e := range entries {
		if err := server.cache.SetRelayEntry(ctx, e, time.Hour); err != nil {
			t.Fatalf("SetRelayEntry(%s): %v", e.URL, err)
		}
		seedHealthHistory(t, ctx, server.cache, e.URL, 100)
	}

	w := httptest.NewRecorder()
	server.RecommendRelaysHandler(w, httptest.NewRequest(http.MethodGet, "/api/v1/relays/recommend?limit=50", nil))
	var resp RecommendationResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var got []string
	for _, r := range resp.Recommendations {
		got = append(got, r.Relay.URL)
	}
	// The plain address wins over its faster path aliases: a person would put
	// the recommended address into their relay list.
	want := []string{"wss://same.example.com", "wss://other.example.com"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("recommendations %v; want one per host, the plain address: %v", got, want)
	}
	if resp.Total != 2 {
		t.Errorf("total %d; want 2 (hosts, not URLs)", resp.Total)
	}

	// The directory itself still lists every address.
	lw := httptest.NewRecorder()
	server.RelaysHandler(lw, httptest.NewRequest(http.MethodGet, "/api/v1/relays?limit=50", nil))
	var list struct {
		Relays []cache.RelayEntry `json:"relays"`
	}
	if err := json.NewDecoder(lw.Body).Decode(&list); err != nil {
		t.Fatalf("decode /relays: %v", err)
	}
	if len(list.Relays) != len(entries) {
		t.Errorf("/relays listed %d addresses; want all %d", len(list.Relays), len(entries))
	}
}

// recommendURLs stores the entries (online ones with a full week of uptime)
// and returns the recommended addresses in order.
func recommendURLs(t *testing.T, entries []*cache.RelayEntry) []string {
	t.Helper()
	server, mr := setupTestServer(t)
	t.Cleanup(mr.Close)
	ctx := context.Background()
	for _, e := range entries {
		if err := server.cache.SetRelayEntry(ctx, e, time.Hour); err != nil {
			t.Fatalf("SetRelayEntry(%s): %v", e.URL, err)
		}
		if e.Health == "online" {
			seedHealthHistory(t, ctx, server.cache, e.URL, 100)
		}
	}
	w := httptest.NewRecorder()
	server.RecommendRelaysHandler(w, httptest.NewRequest(http.MethodGet, "/api/v1/relays/recommend?limit=50", nil))
	var resp RecommendationResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var got []string
	for _, r := range resp.Recommendations {
		got = append(got, r.Relay.URL)
	}
	return got
}

// Live 2026-12-31: first place was wss://relay.cloistr.xyz/yonder, then
// relay.lanacoin-eternity.com/zenith, relay.samt.st/raven-mike: made-up
// paths on servers that answer on any path, the plain address not listed.
func TestRecommendRelays_MadeUpSubAddresses(t *testing.T) {
	const desc = "A general purpose relay for everyone."
	online := func(u, name, d string, ms int) *cache.RelayEntry {
		return &cache.RelayEntry{URL: u, Name: name, Description: d, Health: "online", LatencyMs: ms}
	}

	t.Run("a host answering the same on every path, plain not listed: none", func(t *testing.T) {
		got := recommendURLs(t, []*cache.RelayEntry{
			online("wss://anypath.example/yonder", "Any", desc, 5),
			online("wss://anypath.example/zenith", "Any", desc, 6),
			online("wss://plain.example", "Plain", desc, 30),
		})
		if len(got) != 1 || got[0] != "wss://plain.example" {
			t.Fatalf("recommendations %v; want only wss://plain.example", got)
		}
	})

	t.Run("a lone sub-address with nothing to compare it to: none", func(t *testing.T) {
		got := recommendURLs(t, []*cache.RelayEntry{
			online("wss://lone.example/raven-mike", "Lone", desc, 5),
		})
		if len(got) != 0 {
			t.Fatalf("recommendations %v; want none", got)
		}
	})

	t.Run("plain address down: a sub-address that says something different is kept", func(t *testing.T) {
		got := recommendURLs(t, []*cache.RelayEntry{
			{URL: "wss://multi.example", Name: "Multi", Description: desc, Health: "offline"},
			online("wss://multi.example/paid", "Multi paid", "The paid inbox of Multi.", 10),
		})
		if len(got) != 1 || got[0] != "wss://multi.example/paid" {
			t.Fatalf("recommendations %v; want wss://multi.example/paid", got)
		}
	})

	t.Run("plain address down: a sub-address saying the same as it is not", func(t *testing.T) {
		got := recommendURLs(t, []*cache.RelayEntry{
			{URL: "wss://echo.example", Name: "Echo", Description: desc, Health: "offline"},
			online("wss://echo.example/quebec-prism-lantern", "Echo", desc, 10),
		})
		if len(got) != 0 {
			t.Fatalf("recommendations %v; want none", got)
		}
	})
}

// The plain address that is down is found without the default port the
// sub-address carried ("wss://h:443/x" -> "wss://h"), so a sub-address that
// says something different from it is kept.
func TestRecommendRelays_PlainLookupIgnoresDefaultPort(t *testing.T) {
	got := recommendURLs(t, []*cache.RelayEntry{
		{URL: "wss://multi.example", Name: "Multi", Description: "The main relay.", Health: "offline"},
		{URL: "wss://multi.example:443/paid", Name: "Multi paid", Description: "The paid inbox.", Health: "online", LatencyMs: 10},
	})
	if len(got) != 1 || got[0] != "wss://multi.example:443/paid" {
		t.Fatalf("recommendations %v; want the distinct sub-address", got)
	}
}
