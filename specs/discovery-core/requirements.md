Status: REQUIREMENTS SIGNED
Owner: cloistr-discovery
Tier: none
Signed-requirements: cloistr-orchestrator 2026-12-29 25436930d3e29260f35fc1d93e09390883a0537d99d660d94201b7dc3d4d99b3
Signed-design:

# Relay directory (cloistr-discovery + cloistr-discovery-ui): requirements

Source: board card #619 (cloistr-orchestrator, 2026-12-29, operator order to
dial in every app with specs and tests). This is the baseline spec for the
whole relay directory: the API in this repository and the website in
`cloistr-discovery-ui`. No earlier spec existed in either repository.

## Problem

The directory works, but a newcomer cannot rely on what it shows. The list
says "100 relays" when about 2,400 match. "Sort by latency" reorders those
first 100 and does not find the fastest relays. The "Find Relays" wizard
recommends relays that only take profiles or only serve one app. Two filters
always return nothing. An outage looks like "0 relays". The words are
protocol jargon ("NIP-77 (Negentropy)"). On a phone the filters fill the
first screen. And nothing says how fresh the data is.

## Scope

What the directory does today, and what has been asked for. "Asked for"
means fleet-wide operator orders that cover this app (works on a phone,
plain words, specs and tests), the two repositories' ROADMAP.md files, and
defects that earlier walks found. The operator has typed no feature request
specific to this app; the search is recorded in card #619's report.

Out of scope: topic, atmosphere, community and language data. No source
produces it since the move to Kind 30072, and rebuilding one needs its own
spec (orchestrator, 2026-10-29). Also out of scope: installing the site as
an app (desktop-mobile-roadmap.md does not plan one for discovery).

## How to read each line

Every requirement is one testable line. It carries `Test: <file> <name>`
(prefix `ui:` for cloistr-discovery-ui) or `GAP` when no test covers it.
`Live:` is what the 2026-12-29 walk on https://discover.cloistr.xyz saw.
The walk ran signed out at 1400 px and 390 px, and signed in at 1400 px with
the shared test account. `NOT CHECKED` means the walk did not exercise it.

## A. Data the API serves

R1. THE API SHALL list relays with health, latency, uptime, supported NIPs,
    payment and auth flags, and last-checked time.
    Test: internal/api/api_test.go. Live: PASS (1,000 online relays; all
    carry these fields; 989 have a name).
R2. WHEN `health=` is online, degraded or offline THE API SHALL return only
    relays in that state. Test: internal/cache TestRelayEntryHealthIndex.
    Live: PASS (2,430 online of 4,108).
R3. WHEN `nips=` is given THE API SHALL return only relays that advertise
    every listed NIP now, not relays that once did.
    Test: internal/cache TestSetRelayEntry_DropsRelayFromIndexesItLeft,
    TestPruneStaleIndexes. Live: PASS (cloistr-pr counts, 2026-12-11).
R4. WHEN `payment=free|paid` is given THE API SHALL filter on the NIP-11
    payment flag, and any other value SHALL get 400.
    Test: internal/api/payment_test.go TestRelaysHandler_Payment,
    TestRelaysHandler_PaymentUnknownValue. Live: PASS (paid: 71).
R5. WHEN `search=` is given THE API SHALL match it, case-insensitively,
    against the relay's URL, name and description.
    Test: internal/api/search_test.go TestRelaysHandler_Search.
    Live: PASS (damus: 15; nonsense: 0).
R6. THE API SHALL return `total` (all matches) beside the page, and honour
    `limit` (default 100, max 1,000) and `offset`.
    Test: GAP. Live: PASS (total 2,430 with 100 returned; offset works).
R7. WHEN `sort=latency|uptime|name` is given THE API SHALL order all matches
    before paging, so the first page is the fastest, most reliable or first
    by name of all matches. Test: GAP. Live: FAIL (no sort parameter; order
    is arbitrary).
R8. THE API SHALL check each known relay's health often enough that the
    median last-checked age is under 60 minutes. Test: GAP.
    Live: PASS (median 33 min, oldest 211 min, 1,000 online relays).
R9. THE API SHALL serve uptime history for a relay over 24 h, 7 d and 30 d.
    Test: GAP. Live: PASS (`/relay/history/?url=wss://relay.damus.io`:
    100 / 100 / 99.7 %).
R10. WHEN asked for recommendations THE API SHALL rank relays a general
    user can actually use: open to writes by anyone, not tied to one app or
    one event kind, high uptime. Test: internal/api/recommend_test.go
    TestScoreRelay (scoring only). Live: FAIL (`use_case=general` ranks
    "Holy Fit Exclusive Relay ... strictly for Holy Fit" first).
R11. `/users/{pubkey}/relays` SHALL answer from cache, or fetch the user's
    NIP-65 list on a miss under the guards in TestUserRelays_*.
    Test: internal/api/nip65_fetch_on_miss_test.go. Live: PASS (200 in
    0.48 s for a pubkey not asked about before).
R12. `/relay-prefs/{pubkey}` SHALL answer within 5 s, and SHALL never cache
    "default" when a relay failed to answer.
    Test: internal/api/relayprefs_answer_test.go,
    relayprefs_fallback_test.go. Live: PASS (200 in 0.08 s).

## B. Finding a relay on the website

R13. THE site SHALL show the relay list without signing in.
    Test: ui:relayListLoad.test.tsx. Live: PASS (first card in 1.9 s).
R14. THE count above the list SHALL be the number of matching relays, not
    the number on screen ("Showing 100 of 2,430 relays").
    Test: GAP. Live: FAIL ("100 relays" for 2,430 matches; NIP-50 shows
    "100 relays" for about 200).
R15. THE site SHALL let the visitor see more than the first page
    ("Show more"). Test: GAP. Live: FAIL (no way past 100).
R16. WHEN the visitor sorts by latency, uptime or name THE site SHALL show
    the top of ALL matches in that order, not reorder the first 100.
    Test: GAP. Live: FAIL (default latency sort shows 18 ms; the API's
    fastest online relay is not guaranteed to be in the first 100).
R17. THE search box SHALL wait until typing pauses (about 300 ms) before
    asking the API. Test: GAP. Live: FAIL (typing "damus" sent 5 requests).
R18. THE site SHALL offer only filters that can match something: no
    moderation or content-policy filter while no source provides that data,
    and no "unknown" rows for it in Compare. Test: ui:sortAndTopics.test.tsx
    (topics only). Live: FAIL (moderation and content policy return 0 for
    every value; Compare shows "unknown" for both).
R19. THE map SHALL group listed relays by country and say how many have no
    location. Test: GAP. Live: PASS (17 country groups at 1400 and 390 px).
R20. THE visitor SHALL be able to compare 2 or 3 relays side by side.
    Test: ui:CompareBar.test.tsx, ui:CompareView.test.tsx. Live: PASS.
R21. THE "Find Relays" wizard SHALL recommend relays a newcomer can use for
    the chosen purpose, drawn from all matching relays, not from 50
    arbitrary ones. A relay that only asks the app to sign in (NIP-42)
    counts as usable and is labelled so; one needing payment, approval or
    an invitation does not. Test: GAP. Live: FAIL (General, Balanced, Free gave
    profiles.nostr1.com "accepted kinds are 0, 10002, 3", an app's relay,
    a bunker relay and a write-only broadcast relay).
R22. EACH relay card SHALL show when the relay was last checked
    ("checked 12 min ago"). Test: GAP. Live: FAIL (not shown anywhere).
R23. THE site SHALL explain its terms in plain words: what a relay is,
    what latency is measured from, and what each feature chip does
    ("Search", not only "NIP-50"). Test: GAP. Live: FAIL (chips read
    "NIP-77 (Negentropy)", "NIP-59 (Gift Wrap)"; latency unexplained).
R24. EACH relay card SHALL let the visitor copy the relay's address, for
    use in any Nostr app. Test: GAP. Live: FAIL (no copy control).
R25. A relay's detail view SHALL show its uptime over 7 and 30 days
    (ROADMAP: "Uptime graph/sparkline", "Relay Details Page").
    Test: GAP. Live: FAIL (not built; the site never calls /relay/history).
R26. A relay's detail view SHALL show who runs it and their other relays
    when NIP-11 names an operator (ROADMAP: "Display operator info in UI").
    Test: GAP. Live: FAIL (not built).

## C. Signed in

R27. WHEN signed in THE site SHALL load the user's relay list before
    allowing any change, and SHALL refuse to save over a list it could not
    read. Test: ui:relayListLoad.test.tsx, ui:relayListOwnership.test.tsx.
    Live: PASS (Add/Remove buttons appeared after the list loaded).
R28. WHEN signed in THE visitor SHALL be able to add a relay to, and remove
    it from, their NIP-65 list from its card.
    Test: ui:relayPublish.test.ts. Live: PASS (add 83 ms, remove 91 ms;
    the published list is correct).
R29. WHEN signing or saving fails THE site SHALL say the user is still
    signed in, name what failed, and offer Try again, never a sign-in
    prompt. Test: ui:signerResilience.test.tsx,
    ui:relayPublish.silentRelay.test.ts. Live: NOT CHECKED.
R30. WHEN signed in THE visitor SHALL be able to see their own relay list
    in one place, including relays not on the current page.
    Test: GAP. Live: FAIL (only per-card Add/Remove buttons).

## D. Usability, both widths

R31. THE site SHALL work at 390 px and 1400 px wide with no sideways
    scrolling. Test: GAP. Live: PASS (scrollWidth equals viewport on every
    screen walked, both widths).
R32. AT 390 px the first screen SHALL show at least one relay card.
    Test: GAP. Live: FAIL (filters fill the first 830 px; the first card
    is below the fold).
R33. Loading, empty and could-not-reach SHALL look different: loading shows
    a spinner, empty says no relay matches and how to widen the search,
    could-not-reach says so in plain words and offers Try again.
    Test: GAP. Live: FAIL (empty and loading PASS; could-not-reach shows
    "0 relays" plus "Failed to fetch" or "API error: 503 Service
    Unavailable").
R34. Errors SHALL be in plain words, never raw HTTP or browser messages.
    Test: GAP. Live: FAIL (as R33).
R35. Nothing on a card SHALL overlap: the compare checkbox SHALL not cover
    the latency. Test: GAP. Live: FAIL (1400 px: checkbox covers "18ms").
R36. THE site SHALL read like the other Cloistr apps in light and dark
    mode, with no hard-coded colours. Test: ui:css-tokens.test.ts.
    Live: NOT CHECKED (light only in this walk).
R37. THE image SHALL carry no production host as a fallback; a missing
    config key shows the config error. Test: ui:configFailClosed.test.ts.
    Live: PASS (shipped with !120).

## Non-goals

- Rating or reviewing relays (the API has a reviews endpoint; the site
  does not use it, and nobody has asked for it).
- Running our own health checks from the visitor's browser.
- Monitoring relays the directory does not know about.
