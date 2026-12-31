package retract

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nbd-wtf/go-nostr"
)

const svc = "532aceee51a63b3a7a242aca4e0b79f57352046b8743d0ea1833d135d2034ce6"

func rec(d, name, desc string) *nostr.Event {
	c, _ := json.Marshal(map[string]string{"name": name, "description": desc, "pubkey": "op", "software": "khatru"})
	return &nostr.Event{Kind: 30166, PubKey: svc, CreatedAt: 1, Tags: nostr.Tags{{"d", d}}, Content: string(c)}
}

func TestPlan(t *testing.T) {
	records := []*nostr.Event{
		rec("wss://relay.example.com", "Ex", "One relay."),
		rec("wss://relay.example.com/yonder", "Ex", "One relay."),         // made up
		rec("wss://relay.example.com:443/zenith", "Ex", "One relay."),     // made up, default port
		rec("wss://relay.example.com/paid", "Ex paid", "The paid inbox."), // differs: stays
		rec("wss://lone.example/feed", "Lone", "Alone."),                  // no plain record: stays
		rec("wss://relay.cloistr.xyz", "Cloistr", "Ours."),
		rec("wss://relay.cloistr.xyz/anchor", "Cloistr", "Ours."),                                           // made up, ours: first
		{Kind: 30166, PubKey: svc, Tags: nostr.Tags{{"d", "wss://relay.example.com/blank"}}, Content: "{}"}, // no NIP-11: stays
		// Says little: no name, no description, only the same software as
		// its plain address. The monitor does not refuse these, so neither
		// does the plan (cloistr-pr on c52d34a).
		{Kind: 30166, PubKey: svc, Tags: nostr.Tags{{"d", "wss://quiet.example"}}, Content: `{"software":"strfry"}`},
		{Kind: 30166, PubKey: svc, Tags: nostr.Tags{{"d", "wss://quiet.example/feed"}}, Content: `{"software":"strfry"}`},
	}
	p := Plan(records)
	got := strings.Join(p.Retract, " ")
	want := "wss://relay.cloistr.xyz/anchor wss://relay.example.com/yonder wss://relay.example.com:443/zenith"
	if got != want {
		t.Fatalf("retract %q; want %q", got, want)
	}
	if p.Differ != 1 || p.NoPlain != 1 || p.NoNIP11 != 2 || p.Total != len(records) {
		t.Errorf("plan %+v; want differ 1, no plain 1, no NIP-11 2 (blank, and software only), total %d", p, len(records))
	}
}

func TestDeletionEvents(t *testing.T) {
	sk := nostr.GeneratePrivateKey()
	pk, _ := nostr.GetPublicKey(sk)
	evs, err := DeletionEvents(sk, []string{"wss://a.example/x", "wss://b.example/y", "wss://c.example/z"}, 2, time.Unix(100, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 {
		t.Fatalf("%d events; want 2 batches", len(evs))
	}
	if ok, _ := evs[0].CheckSignature(); !ok || evs[0].Kind != 5 || evs[0].PubKey != pk {
		t.Fatalf("first event not a signed kind 5 from the key: %+v", evs[0])
	}
	var as []string
	for _, tag := range evs[0].Tags {
		if tag[0] == "a" {
			as = append(as, tag[1])
		}
	}
	if strings.Join(as, " ") != "30166:"+pk+":wss://a.example/x 30166:"+pk+":wss://b.example/y" {
		t.Errorf("a tags %v", as)
	}
}

func TestDryRunPrintsAndSendsNothing(t *testing.T) {
	var out bytes.Buffer
	sent := 0
	err := Run(context.Background(), Options{
		Targets: []string{"wss://a.example/x", "wss://b.example/y"}, PubKey: svc, DryRun: true, Out: &out,
		Send: func(context.Context, *nostr.Event) error { sent++; return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if sent != 0 {
		t.Errorf("dry run sent %d events", sent)
	}
	if !strings.Contains(out.String(), "would delete 30166:"+svc+":wss://a.example/x") {
		t.Errorf("dry run output %q", out.String())
	}
}

func TestRunStopsAfterFirstBatchAndAtFirstError(t *testing.T) {
	sk := nostr.GeneratePrivateKey()
	targets := make([]string, 25)
	for i := range targets {
		targets[i] = "wss://h.example/p" + string(rune('a'+i))
	}
	var sent int
	gone := func(context.Context, []string) error { return nil }
	opts := Options{Targets: targets, SecretKey: sk, First: 10, Batch: 5, Interval: time.Millisecond, Out: &bytes.Buffer{},
		Send: func(_ context.Context, e *nostr.Event) error { sent++; return nil }, Verify: gone}
	if err := Run(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if sent != 1 {
		t.Fatalf("sent %d events without Continue; want only the first batch", sent)
	}

	sent = 0
	opts.Continue = true
	fails := 0
	opts.Send = func(_ context.Context, e *nostr.Event) error {
		sent++
		if sent == 3 {
			fails++
			return context.DeadlineExceeded
		}
		return nil
	}
	if err := Run(context.Background(), opts); err == nil {
		t.Fatal("no error after a failed send")
	}
	if sent != 3 {
		t.Errorf("sent %d; want a stop at the first error (3rd event)", sent)
	}
}

func TestRefusesTheQuietHours(t *testing.T) {
	err := Run(context.Background(), Options{Targets: []string{"wss://a.example/x"}, Out: &bytes.Buffer{}, Now: func() time.Time {
		return time.Date(2026, 12, 31, 2, 30, 0, 0, time.UTC)
	}})
	if err == nil || !strings.Contains(err.Error(), "02:00") {
		t.Fatalf("err %v; want a refusal between 02:00 and 04:00 UTC", err)
	}
}
