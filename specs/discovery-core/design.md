Status: DESIGN SIGNED
Owner: cloistr-discovery
Tier: none
Signed-requirements: cloistr-orchestrator 2026-12-29 25436930d3e29260f35fc1d93e09390883a0537d99d660d94201b7dc3d4d99b3
Signed-design: cloistr-orchestrator 2026-12-29 8e709471ff052403741379b5a45fc7d0b84f68b317549909fbcf4af7e245fafd

# Relay directory: design

How the directory is built today, and how each gap in requirements.md
closes. Website paths are in cloistr-discovery-ui; the rest are here.

## Today

- API: `internal/api/api.go` `RelaysHandler` builds the match set from
  Dragonfly index sets (`relays:by:*`, `internal/cache`). It then reads each
  entry, applies health, payment and search in memory, and pages with
  `limit`/`offset`. It returns `{relays, total, limit, offset}`. The order
  is whatever the index sets return.
- Website: `src/components/RelayList.tsx` asks for one page (limit 100) per
  filter change and sorts that page in the browser. `FilterBar.tsx` writes
  filters into one state object; search updates it on every keystroke.
  `RecommendationWizard.tsx` asks for 50 online relays and keeps the 5
  fastest. `RelayCard.tsx` renders one relay. Signed-in add/remove goes
  through `src/lib/nostr.ts` (read first, then publish kind 10002 via
  `relayPublish.ts`).

## Changes, by requirement

- R7/R16 sort: `RelaysHandler` takes `sort=latency|uptime|name` and
  `order=asc|desc`. It sorts the filtered entries before paging, with
  unknown values last and the URL as tie-break, so pages are stable. The
  website sends its sort choice to the API and stops sorting in the browser.
- R14/R15 count and paging: the website shows "Showing N of TOTAL relays"
  from `total`. "Show more" asks for the next `offset` and appends.
- R17 search: a 300 ms debounce in `FilterBar.tsx`. The input keeps its
  own text; only the filter update waits.
- R18 dead filters: remove the moderation and content-policy selects, the
  card tags and the two Compare rows. Keep the types, so a future data
  source can bring them back behind the same names.
- R33/R34 states: `api.ts` throws a typed error (unreachable, or server
  error with status). `RelayList.tsx` renders a could-not-reach panel with
  plain words and Try again, and hides the count while it shows.
- R35 overlap: the card header reserves space for the checkbox.
- R10/R21 recommendations: the wizard calls `/relays/recommend`, not
  `/relays`. `internal/api/recommend.go` scoring drops relays a newcomer
  cannot use without someone else's say-so: payment required, NIP-11
  `limitation.restricted_writes` (approval or invitation), a description
  that limits the relay to listed event kinds or one app, and fewer than
  2 days of checks. Sign-in alone is not a barrier. A relay with only
  `auth_required` stays in the ranking, carries the label "asks your app to
  sign in", and is ranked a little lower only if many apps cannot do NIP-42
  sign-in. No relay gets a boost for being ours: relay.cloistr.xyz is
  scored like every other relay. The order is 7-day uptime, then latency.
  A test uses relay.cloistr.xyz's real NIP-11 document (auth_required true,
  restricted_writes false) and expects it to stay in the ranking.
- R22 freshness: the card shows "checked N min ago" from `last_checked`.
- R23 plain words: chips read "Search", "Login required", "Sync",
  "Private messages", "Zaps", each with a one-line title. Short intro text
  under the heading: what a relay is, and where latency is measured from.
  The location wording comes from one runtime setting
  (`CLOISTR_DISCOVERY_PROBE_LOCATION`, served in /config.js) so a
  self-hoster can change it. Cloistr's value is "our server on the US East
  Coast" (the cluster nodes are labelled region us-east). With the setting
  empty, the text says only "measured from our server".
- R24 copy: a Copy button beside the URL (clipboard API, with a visible
  "Copied").
- R25/R26 detail view: clicking a card opens a panel. It shows uptime
  24 h / 7 d / 30 d from `/relay/history` and, when NIP-11 names an
  operator, `/operators/{pubkey}/relays`.
- R30 my relays: a "My relays (N)" toggle that, when signed in, lists the
  loaded NIP-65 list with Remove buttons, whether or not those relays are
  on the current page.
- R32 phone: under 600 px the feature chips and advanced filters fold into
  a "Filters" button. Search and health stay visible.

## Rejected

- Fetching every relay (limit 1,000, four calls) and sorting in the
  browser. It is about 2 MB on a phone, and still wrong once there are
  more than 4,000 relays.
- A sorted index in Dragonfly per sort key. It is faster, but it adds write
  amplification on every health check for a list of about 4,000 that sorts
  in memory in well under a millisecond.
- Keeping moderation and content-policy filters with an "(no data yet)"
  label. A control that can only return nothing is worse than none, and
  the topic chips were removed for the same reason (ui !113).
- Building the wizard's ranking in the browser. The API already has
  `/relays/recommend` and sees all relays; the browser sees one page.
