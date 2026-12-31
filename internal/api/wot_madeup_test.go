package api

import (
	"context"
	"reflect"
	"testing"
)

// Live 2026-12-31 generated relay lists named made-up paths. In the
// web-of-trust count, a list of nothing but path addresses counts for
// nothing, and a refused (made-up) address never counts.
func TestCountedRelays(t *testing.T) {
	server, mr := setupTestServer(t)
	defer mr.Close()
	ctx := context.Background()
	if err := server.cache.RefuseRelay(ctx, "wss://relay.example.com/yonder"); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"nothing but paths", []string{"wss://a.example/zenith", "wss://b.example/raven-mike"}, nil},
		{"refused entry dropped", []string{"wss://relay.primal.net", "wss://relay.example.com/yonder"}, []string{"wss://relay.primal.net"}},
		{"a real list", []string{"wss://nos.lol", "wss://relay.example.com/paid"}, []string{"wss://nos.lol", "wss://relay.example.com/paid"}},
		{"empty", nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := server.countedRelays(ctx, tc.in); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("countedRelays(%v) = %v; want %v", tc.in, got, tc.want)
			}
		})
	}
}
