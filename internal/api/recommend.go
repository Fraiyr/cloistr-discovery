// Package api provides HTTP handlers for discovery queries.
package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"git.aegis-hq.xyz/coldforge/cloistr-discovery/internal/cache"
	"git.aegis-hq.xyz/coldforge/cloistr-discovery/internal/metrics"
)

// RecommendationResponse is the response for relay recommendations.
type RecommendationResponse struct {
	Recommendations []RecommendedRelay   `json:"recommendations"`
	Total           int                  `json:"total"`
	Criteria        RecommendationInputs `json:"criteria"`
}

// RecommendedRelay represents a relay with its recommendation score.
type RecommendedRelay struct {
	Relay           cache.RelayEntry `json:"relay"`
	Score           int              `json:"score"`
	Reasons         []string         `json:"reasons"`
	NetworkPresence int              `json:"network_presence,omitempty"` // Number of follows using this relay
	// AsksSignIn is true when the relay requires NIP-42 auth. Never a
	// reason to drop a relay (R10/R21); the website uses this to label it
	// "asks your app to sign in".
	AsksSignIn bool `json:"asks_sign_in,omitempty"`
	// Uptime7d is the relay's 7-day uptime percentage, the primary sort key
	// for recommendations (R10/R21: "7-day uptime, then latency").
	Uptime7d *float64 `json:"uptime_7d,omitempty"`
}

// RecommendationInputs captures the criteria used for recommendations.
type RecommendationInputs struct {
	Pubkey         string `json:"pubkey,omitempty"` // For WoT-based recommendations
	NIPs           []int  `json:"nips,omitempty"`
	Region         string `json:"region,omitempty"`
	ExcludeAuth    bool   `json:"exclude_auth,omitempty"`
	ExcludePayment bool   `json:"exclude_payment,omitempty"`
	WoTEnabled     bool   `json:"wot_enabled,omitempty"` // Whether WoT scoring was applied
	WoTPartial     bool   `json:"wot_partial,omitempty"` // WoT data was cut short by its time budget
}

const (
	defaultRecommendLimit = 10
	maxRecommendLimit     = 50
	maxNIPFilters         = 20
	maxNIPValue           = 9999

	// Scoring algorithm:
	// - Health is the primary factor (online=100, degraded=50, offline=excluded)
	// - Latency provides a secondary boost (low=15, medium=10, high=5)
	// - Each matching NIP adds 10 points
	// - Region match adds 20 points
	// - Free access (no auth/payment) adds 10 points each
	// - Relays are ranked by total score descending
	scoreHealthOnline   = 100
	scoreHealthDegraded = 50
	scorePerNIPMatch    = 10
	scoreRegionMatch    = 20
	scoreNoAuth         = 10
	scoreNoPayment      = 10
	scoreLowLatency     = 15
	scoreMedLatency     = 10
	scoreHighLatency    = 5

	// Latency thresholds (milliseconds)
	latencyLowThreshold    = 100
	latencyMediumThreshold = 300
	latencyHighThreshold   = 1000

	// WoT scoring - network presence adds significant weight
	// Each follow using the relay adds points (scaled by follow count)
	scoreWoTPerFollow     = 5  // Points per follow using relay
	scoreWoTNetworkBonus  = 30 // Bonus if >10% of follows use relay
	scoreWoTMajorityBonus = 50 // Bonus if >25% of follows use relay
)

// minHealthHistoryForRecommendation is R10's "fewer than 2 days of checks"
// cutoff for general recommendations: a relay newly added to the directory
// has no track record yet, so it is not offered to a newcomer.
const minHealthHistoryForRecommendation = 48 * time.Hour

// scoreAuthRequiredPenalty is a small, non-exclusionary penalty for relays
// that require NIP-42 sign-in. auth_required is never a drop reason (see
// dropReasonForRelay); it only ranks the relay "a little lower" per R10/R21.
const scoreAuthRequiredPenalty = 5

// limitedAudiencePhrases are whole words or phrases (matched
// case-insensitively, on word boundaries) that commonly appear in a NIP-11
// description when a relay serves only one app or only a fixed list of
// event kinds, rather than general use by anyone. This is a conservative,
// documented heuristic, not a classifier: it is meant to catch phrasing
// operators actually use (see the examples in TestDescriptionLimitsRelay),
// and err toward NOT dropping an ordinary relay description it doesn't
// recognize. Whole words only: "exclusively Japanese-language" or
// "rebroadcasts notes" must not drop an ordinary relay (review, !40).
var limitedAudiencePhrases = []string{
	"accepted kinds",
	"only accepts",
	"strictly for",
	"exclusive",
	"broadcast relay",
	"write-only",
	"write-focused",
	// Write limited to the operator or a list (live 2026-12-29: these ranked
	// in the top 10). Kept narrow: "owner" alone is not enough. The health
	// check never writes, so there is no stronger signal than NIP-11
	// limitation.restricted_writes, which these relays do not set.
	"only the owner",
	"owner-only",
	"whitelisted",
}

// limitedAudiencePhraseRegexp matches any of limitedAudiencePhrases as a
// whole word or phrase.
var limitedAudiencePhraseRegexp = func() *regexp.Regexp {
	quoted := make([]string, len(limitedAudiencePhrases))
	for i, p := range limitedAudiencePhrases {
		quoted[i] = regexp.QuoteMeta(p)
	}
	return regexp.MustCompile(`(?i)\b(?:` + strings.Join(quoted, "|") + `)\b`)
}()

// limitedAudienceAppRegexp matches phrasing like "for the Fundstr app",
// which says a relay serves one named application.
var limitedAudienceAppRegexp = regexp.MustCompile(`(?i)for the [a-zA-Z0-9][a-zA-Z0-9 .'-]{0,30} app\b`)

// descriptionLimitsRelay reports whether a relay's NIP-11 description says
// it only accepts certain event kinds or serves only one application. See
// limitedAudiencePhrases for the exact (small, documented) heuristic.
func descriptionLimitsRelay(description string) bool {
	return limitedAudiencePhraseRegexp.MatchString(description) ||
		limitedAudienceAppRegexp.MatchString(description)
}

// dropReasonForRelay returns why a relay must never be offered in general
// recommendations, or "" if there is no such reason. Per R10/R21:
// payment_required, limitation.restricted_writes (needs approval or
// invitation), and a description that limits the relay to one app or a
// fixed list of kinds are all drop reasons. auth_required alone is NOT:
// see scoreAuthRequiredPenalty and asksSignIn instead.
func dropReasonForRelay(entry *cache.RelayEntry) string {
	switch {
	case entry.PaymentRequired:
		return "payment_required"
	case entry.RestrictedWrites:
		return "restricted_writes"
	case descriptionLimitsRelay(entry.Description):
		return "limited_audience_description"
	default:
		return ""
	}
}

// asksSignIn reports whether a relay requires NIP-42 auth. Exposed on the
// response as "asks_sign_in" so the website can label it, per R10/R21; it
// is never a reason to drop a relay.
func asksSignIn(entry *cache.RelayEntry) bool {
	return entry.AuthRequired
}

// uptimeOrZero treats a relay with no 7-day uptime data as the lowest
// possible rank, without a nil-pointer panic in the sort comparator.
func uptimeOrZero(u *float64) float64 {
	if u == nil {
		return 0
	}
	return *u
}

// latencyRankValue treats unknown latency (<=0) as the worst possible rank
// for sorting, instead of sorting it first as "0 ms".
func latencyRankValue(ms int) int {
	if ms <= 0 {
		return math.MaxInt32
	}
	return ms
}

// RecommendRelaysHandler handles GET /api/v1/relays/recommend
// Query params:
//   - pubkey: user's pubkey for WoT-based recommendations (optional)
//   - nips: comma-separated list of preferred NIPs (boost relays that support them)
//   - region: preferred country code (boost relays in that region)
//   - exclude_auth: if "true", exclude relays requiring authentication
//   - exclude_payment: if "true", exclude relays requiring payment
//   - limit: maximum number of recommendations (default 10, max 50)
func (s *Server) RecommendRelaysHandler(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	defer func() {
		metrics.QueryDurationSeconds.WithLabelValues("recommend_relays").Observe(time.Since(start).Seconds())
	}()

	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	metrics.QueriesTotal.WithLabelValues("recommend_relays").Inc()

	w.Header().Set("Content-Type", "application/json")

	ctx := r.Context()
	q := r.URL.Query()

	// Parse criteria
	criteria := RecommendationInputs{}

	// Parse pubkey for WoT scoring (optional)
	var wotScores *WoTScores
	if pubkey := q.Get("pubkey"); pubkey != "" {
		if err := validatePubkey(pubkey); err == nil {
			criteria.Pubkey = pubkey
			// Fetch WoT scores
			scores, err := s.GetWoTRelayScores(ctx, pubkey)
			if err != nil {
				slog.Warn("failed to get WoT scores, continuing without", "pubkey", pubkey, "error", err)
			}
			if scores != nil {
				criteria.WoTPartial = scores.Partial
			}
			if err == nil && scores != nil && len(scores.RelayScores) > 0 {
				wotScores = scores
				criteria.WoTEnabled = true
			}
		}
	}

	// Parse NIPs (with validation)
	if nipsParam := q.Get("nips"); nipsParam != "" {
		parts := strings.Split(nipsParam, ",")
		if len(parts) > maxNIPFilters {
			parts = parts[:maxNIPFilters]
		}
		for _, nipStr := range parts {
			nip, err := strconv.Atoi(strings.TrimSpace(nipStr))
			if err == nil && nip > 0 && nip <= maxNIPValue {
				criteria.NIPs = append(criteria.NIPs, nip)
			}
		}
	}

	// Parse region (validate ISO 3166-1 alpha-2 format)
	region := strings.ToUpper(strings.TrimSpace(q.Get("region")))
	if len(region) == 2 {
		criteria.Region = region
	}

	// Parse exclusions
	criteria.ExcludeAuth = q.Get("exclude_auth") == "true"
	criteria.ExcludePayment = q.Get("exclude_payment") == "true"

	// Parse limit
	limit := defaultRecommendLimit
	if limitStr := q.Get("limit"); limitStr != "" {
		if l, err := strconv.Atoi(limitStr); err == nil && l > 0 {
			limit = l
			if limit > maxRecommendLimit {
				limit = maxRecommendLimit
			}
		}
	}

	// Get all relay URLs
	allURLs, err := s.cache.GetAllRelayURLs(ctx)
	if err != nil {
		slog.Error("failed to get relay URLs for recommendations", "error", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	if len(allURLs) == 0 {
		if err := json.NewEncoder(w).Encode(RecommendationResponse{
			Recommendations: []RecommendedRelay{},
			Total:           0,
			Criteria:        criteria,
		}); err != nil {
			slog.Error("failed to encode empty recommendation response", "error", err)
		}
		return
	}

	// Batch fetch all relay entries
	entries, err := s.cache.GetRelayEntriesBatch(ctx, allURLs)
	if err != nil {
		slog.Error("failed to batch get relay entries for recommendations", "error", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	// Score and filter relays
	var recommendations []RecommendedRelay
	for _, entry := range entries {
		if entry == nil {
			continue
		}

		// Skip offline relays
		if entry.Health == "offline" {
			continue
		}

		// R10/R21: never recommend a relay a newcomer cannot use without
		// someone else's say-so (payment, restricted writes, or a
		// description that limits it to one app or a fixed list of kinds).
		if dropReasonForRelay(entry) != "" {
			continue
		}

		// R10/R21: drop relays with fewer than 2 days of health-check
		// history. A newcomer shouldn't be pointed to a relay with no
		// track record yet. This also gives us the 7-day uptime used to
		// rank below.
		stats, err := s.cache.GetUptimeStats(ctx, entry.URL)
		if err != nil {
			// The cache failed, not the relay. Skipping the relay would turn
			// a cache blip into a 200 with a near-empty list (review, !40);
			// say the recommendations are unavailable instead.
			slog.Error("failed to get uptime stats for recommendation", "url", entry.URL, "error", err)
			http.Error(w, "recommendations unavailable: relay history could not be read", http.StatusServiceUnavailable)
			return
		}
		if stats.OldestCheckAt == nil || time.Since(*stats.OldestCheckAt) < minHealthHistoryForRecommendation {
			continue
		}

		// Apply exclusion filters
		if criteria.ExcludeAuth && entry.AuthRequired {
			continue
		}
		if criteria.ExcludePayment && entry.PaymentRequired {
			continue
		}

		// Calculate score
		score, reasons := scoreRelay(entry, criteria)

		// Add WoT scoring if enabled
		var networkPresence int
		if wotScores != nil {
			if presence, ok := wotScores.RelayScores[entry.URL]; ok && presence > 0 {
				networkPresence = presence
				// Add points per follow
				score += presence * scoreWoTPerFollow
				reasons = append(reasons, "network_presence")

				// Add bonus for significant network presence
				if wotScores.FollowsCount > 0 {
					presenceRatio := float64(presence) / float64(wotScores.FollowsCount)
					if presenceRatio >= 0.25 {
						score += scoreWoTMajorityBonus
						reasons = append(reasons, "majority_network")
					} else if presenceRatio >= 0.10 {
						score += scoreWoTNetworkBonus
						reasons = append(reasons, "popular_in_network")
					}
				}
			}
		}

		recommendations = append(recommendations, RecommendedRelay{
			Relay:           *entry,
			Score:           score,
			Reasons:         reasons,
			NetworkPresence: networkPresence,
			AsksSignIn:      asksSignIn(entry),
			Uptime7d:        stats.Uptime7d,
		})
	}

	// R10/R21: rank by 7-day uptime, then latency; the point score (NIP,
	// region, and WoT bonuses) only breaks remaining ties.
	sort.Slice(recommendations, func(i, j int) bool {
		ri, rj := recommendations[i], recommendations[j]
		ui, uj := uptimeOrZero(ri.Uptime7d), uptimeOrZero(rj.Uptime7d)
		if ui != uj {
			return ui > uj
		}
		li, lj := latencyRankValue(ri.Relay.LatencyMs), latencyRankValue(rj.Relay.LatencyMs)
		if li != lj {
			return li < lj
		}
		return ri.Score > rj.Score
	})

	// One slot per host (live 2026-12-29: path aliases of one server, and the
	// same host with :443, took several of the top slots). Only the
	// recommendations are thinned; /relays still lists every address.
	recommendations = s.bestPerHost(ctx, recommendations)

	// Apply limit
	total := len(recommendations)
	if len(recommendations) > limit {
		recommendations = recommendations[:limit]
	}

	resp := RecommendationResponse{
		Recommendations: recommendations,
		Total:           total,
		Criteria:        criteria,
	}

	if err := json.NewEncoder(w).Encode(resp); err != nil {
		slog.Error("failed to encode recommendation response", "error", err)
	}
}

// scoreRelay calculates a recommendation score for a relay based on criteria.
func scoreRelay(entry *cache.RelayEntry, criteria RecommendationInputs) (int, []string) {
	score := 0
	var reasons []string

	// Health score
	switch entry.Health {
	case "online":
		score += scoreHealthOnline
		reasons = append(reasons, "online")
	case "degraded":
		score += scoreHealthDegraded
		reasons = append(reasons, "degraded")
	}

	// Latency score
	if entry.LatencyMs > 0 {
		switch {
		case entry.LatencyMs < latencyLowThreshold:
			score += scoreLowLatency
			reasons = append(reasons, "low_latency")
		case entry.LatencyMs < latencyMediumThreshold:
			score += scoreMedLatency
			reasons = append(reasons, "medium_latency")
		case entry.LatencyMs < latencyHighThreshold:
			score += scoreHighLatency
			reasons = append(reasons, "acceptable_latency")
		}
	}

	// NIP support score
	if len(criteria.NIPs) > 0 {
		nipSet := make(map[int]bool)
		for _, nip := range entry.SupportedNIPs {
			nipSet[nip] = true
		}
		matchedNIPs := 0
		for _, wantedNIP := range criteria.NIPs {
			if nipSet[wantedNIP] {
				matchedNIPs++
				score += scorePerNIPMatch
			}
		}
		if matchedNIPs > 0 {
			reasons = append(reasons, "supports_requested_nips")
		}
	}

	// Region match score
	if criteria.Region != "" && entry.CountryCode == criteria.Region {
		score += scoreRegionMatch
		reasons = append(reasons, "region_match")
	}

	// Sign-in: auth_required is never a barrier (R10/R21). It ranks a
	// relay a little lower via a small penalty instead of denying it the
	// no-auth bonus outright, and flags it so the caller can label it.
	if entry.AuthRequired {
		score -= scoreAuthRequiredPenalty
		reasons = append(reasons, "asks_sign_in")
	} else {
		score += scoreNoAuth
		reasons = append(reasons, "no_auth_required")
	}
	if !entry.PaymentRequired {
		score += scoreNoPayment
		reasons = append(reasons, "free")
	}

	return score, reasons
}

// plainAddress is the host's address with no path, and no port when it is
// the scheme's default: "wss://h:443/x" -> "wss://h", as the crawler stores it.
func plainAddress(u *url.URL) string {
	scheme, host, port := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname()), u.Port()
	if port == "" || (scheme == "wss" && port == "443") || (scheme == "ws" && port == "80") {
		return scheme + "://" + host
	}
	return scheme + "://" + host + ":" + port
}

// bestPerHost keeps one recommendation per host (path and port ignored),
// and prefers the plain address: a person puts the recommended address into
// their relay list, and many servers answer on any path, so a crawled
// "wss://host/yonder" is usually made up. Live 2026-12-31 the top places were
// such paths, wss://relay.cloistr.xyz/yonder first.
//
//   - The plain address (no path) wins whenever it is a candidate.
//   - Otherwise a sub-address is kept only if it says something different
//     about itself (NIP-11 name, description, pubkey, software) from every
//     other address the directory holds for that host, including a plain
//     one that is down. One with nothing to compare it to is not kept.
//
// recs is in rank order; the result keeps that order.
func (s *Server) bestPerHost(ctx context.Context, recs []RecommendedRelay) []RecommendedRelay {
	type group struct {
		first int // rank of the host's best candidate
		plain *RecommendedRelay
		subs  []RecommendedRelay
		key   string // scheme://host[:port] of the plain address
	}
	groups := map[string]*group{}
	var order []string
	for _, r := range recs {
		u, err := url.Parse(r.Relay.URL)
		host := strings.ToLower(r.Relay.URL)
		if err == nil && u.Hostname() != "" {
			host = strings.ToLower(u.Hostname())
		}
		g := groups[host]
		if g == nil {
			g = &group{first: len(order)}
			if err == nil {
				g.key = plainAddress(u)
			}
			groups[host] = g
			order = append(order, host)
		}
		if err == nil && (u.Path == "" || u.Path == "/") && u.RawQuery == "" {
			if g.plain == nil {
				rr := r
				g.plain = &rr
			}
			continue
		}
		g.subs = append(g.subs, r)
	}

	identity := func(name, desc, pubkey, software string) string {
		return strings.Join([]string{strings.TrimSpace(name), strings.TrimSpace(desc), pubkey, software}, "\x00")
	}
	out := recs[:0:0]
	for _, host := range order {
		g := groups[host]
		if g.plain != nil {
			out = append(out, *g.plain)
			continue
		}
		// What the directory says about the host's other addresses.
		var others []string
		if g.key != "" {
			if plain, err := s.cache.GetRelayEntry(ctx, g.key); err == nil && plain != nil {
				others = append(others, identity(plain.Name, plain.Description, plain.Pubkey, plain.Software))
			}
		}
		ids := make([]string, len(g.subs))
		for i, r := range g.subs {
			ids[i] = identity(r.Relay.Name, r.Relay.Description, r.Relay.Pubkey, r.Relay.Software)
		}
		for i, r := range g.subs {
			compared, same := 0, false
			for j, id := range ids {
				if j == i {
					continue
				}
				compared++
				same = same || id == ids[i]
			}
			for _, id := range others {
				compared++
				same = same || id == ids[i]
			}
			if compared > 0 && !same {
				out = append(out, r) // best-ranked distinct sub-address
				break
			}
		}
	}
	return out
}
