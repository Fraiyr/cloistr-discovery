Status: DESIGN SIGNED
Owner: cloistr-discovery
Tier: none
Signed-requirements: cloistr-orchestrator 2026-12-29 25436930d3e29260f35fc1d93e09390883a0537d99d660d94201b7dc3d4d99b3
Signed-design: cloistr-orchestrator 2026-12-29 8e709471ff052403741379b5a45fc7d0b84f68b317549909fbcf4af7e245fafd

# Relay directory: tasks

Rule: an item is checked ONLY with an `Evidence:` line naming what was run
and what came back. An item left unchecked carries a `Blocked:` line.

Bug fixes (no sign-off needed; worst for users first):

- [ ] T1 (R7) API `sort`/`order` on /relays, fail-first test.
- [ ] T2 (R14, R16) website sends sort to the API; count reads "Showing N
      of TOTAL"; fail-first tests.
- [ ] T3 (R33, R34) could-not-reach panel in plain words with Try again;
      count hidden on error; fail-first test.
- [ ] T4 (R18) remove the moderation and content-policy filters, tags and
      Compare rows; test that they are absent.
- [ ] T5 (R35) compare checkbox does not cover the latency.
- [ ] T6 (R17) debounce search; test that typing five letters sends one
      request.
- [ ] T7 CLAUDE.md known-issues: /users/{pk}/relays and /relay-prefs now
      answer (walk 2026-12-29).

Behaviour changes (wait for the spec to be signed):

- [ ] T8 (R10, R21) wizard uses /relays/recommend; scoring drops
      restricted, app-only and kind-limited relays.
- [ ] T9 (R15) "Show more".
- [ ] T10 (R22) "checked N min ago" on cards.
- [ ] T11 (R23) plain-word chips and intro text.
- [ ] T12 (R24) Copy address button.
- [ ] T13 (R32) filters fold behind a "Filters" button under 600 px.
- [ ] T14 (R30) "My relays" view when signed in.
- [ ] T15 (R25, R26) relay detail panel with uptime history and operator.
