package relay

import (
	"context"
	"testing"
	"time"

	"git.aegis-hq.xyz/coldforge/cloistr-discovery/internal/cache"
)

// Live 2026-12-31: generated relay lists name made-up paths on servers that
// answer on any path (wss://relay.cloistr.xyz/yonder). A path address whose
// NIP-11 is the same as the host's plain address is the plain relay under a
// made-up name: refused, out of the directory and the check list, and never
// published.
func TestRefuseIfMadeUp(t *testing.T) {
	ctx := context.Background()
	plain := &cache.RelayEntry{URL: "wss://relay.example.com", Name: "Example", Description: "One relay.", Pubkey: "pk", Software: "khatru", Health: "online"}

	cases := []struct {
		name   string
		entry  cache.RelayEntry
		plain  bool
		refuse bool
	}{
		{"same NIP-11 as the plain address", cache.RelayEntry{URL: "wss://relay.example.com/yonder", Name: "Example", Description: "One relay.", Pubkey: "pk", Software: "khatru", Health: "online"}, true, true},
		{"default port and same NIP-11", cache.RelayEntry{URL: "wss://relay.example.com:443/zenith", Name: "Example", Description: "One relay.", Pubkey: "pk", Software: "khatru", Health: "online"}, true, true},
		{"a different relay on a path", cache.RelayEntry{URL: "wss://relay.example.com/paid", Name: "Example paid", Description: "The paid inbox.", Pubkey: "pk", Software: "khatru", Health: "online"}, true, false},
		{"plain address not known yet", cache.RelayEntry{URL: "wss://relay.example.com/yonder", Name: "Example", Description: "One relay.", Pubkey: "pk", Software: "khatru", Health: "online"}, false, false},
		{"path address that did not answer", cache.RelayEntry{URL: "wss://relay.example.com/down", Health: "offline"}, true, false},
		{"plain address itself", *plain, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, mr, c := setupTestMonitor(t, nil)
			defer mr.Close()
			if tc.plain {
				if err := c.SetRelayEntry(ctx, plain, time.Hour); err != nil {
					t.Fatal(err)
				}
			}
			e := tc.entry
			if err := c.SetRelayEntry(ctx, &e, time.Hour); err != nil {
				t.Fatal(err)
			}
			m.AddRelay(e.URL)
			c.MarkRelaySeen(ctx, e.URL)

			if got := m.refuseIfMadeUp(ctx, &e); got != tc.refuse {
				t.Fatalf("refuseIfMadeUp = %v; want %v", got, tc.refuse)
			}
			stored, _ := c.GetRelayEntry(ctx, e.URL)
			refused, _ := c.IsRefused(ctx, e.URL)
			seen, _ := c.GetSeenRelays(ctx)
			known := false
			for _, u := range m.GetRelays() {
				known = known || u == e.URL
			}
			if tc.refuse && (stored != nil || !refused || known || len(seen) != 0) {
				t.Errorf("refused, but stored %v, marked refused %v, still checked %v, still seen %v", stored != nil, refused, known, seen)
			}
			if !tc.refuse && (stored == nil || refused || !known) {
				t.Errorf("kept, but stored %v, marked refused %v, still checked %v", stored != nil, refused, known)
			}
		})
	}
}
