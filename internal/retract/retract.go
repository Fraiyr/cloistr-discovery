// Package retract takes back the kind 30166 relay records the service
// published for made-up addresses.
//
// Live 2026-12-31: generated relay lists named made-up paths on servers that
// answer on any path (wss://relay.cloistr.xyz/yonder). The monitor checked
// them and the publisher signed a record for each: 9,308 of 11,413. A record
// is made up when its address has a path and its NIP-11 (name, description,
// pubkey, software) is the same as the record for the host's plain address.
// Records whose NIP-11 differs, that have no plain record to compare with, or
// that carry no NIP-11 stay.
//
// Only kind 5 deletions are sent (relay.cloistr.xyz honours them; nothing is
// published elsewhere). A run is a dry run unless told otherwise; a real run
// sends the first batch, has it read back, and stops there unless asked to
// continue, then sends one batch per interval and stops at the first error.
package retract

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/nbd-wtf/go-nostr"

	"git.aegis-hq.xyz/coldforge/cloistr-discovery/internal/cache"
)

// KindRelayRecord is the NIP-66 relay discovery record kind.
const KindRelayRecord = 30166

// Ours is the host whose made-up records go first.
const Ours = "relay.cloistr.xyz"

// Planned is what a set of records gives.
type Planned struct {
	Retract []string // d tags (addresses) to take back, ours first
	Differ  int      // path records whose NIP-11 differs from the plain record
	NoPlain int      // path records with no plain record to compare with
	NoNIP11 int      // path records carrying no NIP-11
	Total   int
}

type identity struct{ name, desc, pubkey, software string }

func identityOf(e *nostr.Event) (identity, bool) {
	var c struct {
		Name, Description, Pubkey, Software string
	}
	if json.Unmarshal([]byte(e.Content), &c) != nil {
		return identity{}, false
	}
	id := identity{strings.TrimSpace(c.Name), strings.TrimSpace(c.Description), c.Pubkey, c.Software}
	// The monitor's rule (refuseIfMadeUp): with neither a name nor a
	// description there is too little to call two addresses the same relay.
	return id, id.name != "" || id.desc != ""
}

func dTag(e *nostr.Event) string {
	for _, t := range e.Tags {
		if len(t) >= 2 && t[0] == "d" {
			return t[1]
		}
	}
	return ""
}

// Plan picks the made-up records out of the service's records.
func Plan(records []*nostr.Event) Planned {
	p := Planned{Total: len(records)}
	plain := map[string]identity{}
	for _, e := range records {
		d := dTag(e)
		if cache.PlainAddress(d) == "" {
			if u, err := url.Parse(d); err == nil && u.Hostname() != "" {
				if id, ok := identityOf(e); ok {
					plain[cache.PlainAddressOfURL(u)] = id
				}
			}
		}
	}
	var ours, rest []string
	for _, e := range records {
		d := dTag(e)
		key := cache.PlainAddress(d)
		if key == "" {
			continue
		}
		id, ok := identityOf(e)
		pid, havePlain := plain[key]
		switch {
		case !ok:
			p.NoNIP11++
		case !havePlain:
			p.NoPlain++
		case id != pid:
			p.Differ++
		default:
			if u, _ := url.Parse(d); u != nil && strings.EqualFold(u.Hostname(), Ours) {
				ours = append(ours, d)
			} else {
				rest = append(rest, d)
			}
		}
	}
	sort.Strings(ours)
	sort.Strings(rest)
	p.Retract = append(ours, rest...)
	return p
}

// DeletionEvents signs one kind 5 per batch of addresses, each address an
// "a" tag 30166:<pubkey>:<address>.
func DeletionEvents(sk string, targets []string, batch int, now time.Time) ([]*nostr.Event, error) {
	pk, err := nostr.GetPublicKey(sk)
	if err != nil {
		return nil, fmt.Errorf("public key: %w", err)
	}
	var out []*nostr.Event
	for i := 0; i < len(targets); i += batch {
		j := min(i+batch, len(targets))
		ev := &nostr.Event{Kind: 5, CreatedAt: nostr.Timestamp(now.Unix()), Content: "made-up relay address", Tags: nostr.Tags{{"k", fmt.Sprint(KindRelayRecord)}}}
		for _, d := range targets[i:j] {
			ev.Tags = append(ev.Tags, nostr.Tag{"a", fmt.Sprintf("%d:%s:%s", KindRelayRecord, pk, d)})
		}
		if err := ev.Sign(sk); err != nil {
			return nil, fmt.Errorf("sign: %w", err)
		}
		out = append(out, ev)
	}
	return out, nil
}

// Options for Run.
type Options struct {
	Targets   []string
	SecretKey string // never printed
	PubKey    string // for the dry run's lines
	First     int    // first batch, read back before anything else (default 10)
	Batch     int    // later batches (default 50)
	Interval  time.Duration
	DryRun    bool
	Continue  bool // go on after the first batch was read back
	Out       io.Writer
	Send      func(context.Context, *nostr.Event) error
	Verify    func(ctx context.Context, deleted []string) error // gone, and nothing else
	Now       func() time.Time
}

// Run takes the targets back as Options says.
func Run(ctx context.Context, o Options) error {
	if o.First <= 0 {
		o.First = 10
	}
	if o.Batch <= 0 {
		o.Batch = 50
	}
	if o.Interval <= 0 {
		o.Interval = 10 * time.Second
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.DryRun {
		for _, d := range o.Targets {
			fmt.Fprintf(o.Out, "would delete %d:%s:%s\n", KindRelayRecord, o.PubKey, d)
		}
		fmt.Fprintf(o.Out, "dry run: %d records; nothing sent\n", len(o.Targets))
		return nil
	}
	if h := o.Now().UTC().Hour(); h >= 2 && h < 4 {
		return errors.New("refusing to run between 02:00 and 04:00 UTC")
	}
	if len(o.Targets) == 0 {
		return nil
	}
	first := o.Targets[:min(o.First, len(o.Targets))]
	evs, err := DeletionEvents(o.SecretKey, first, len(first), o.Now())
	if err != nil {
		return err
	}
	if err := o.Send(ctx, evs[0]); err != nil {
		return fmt.Errorf("first batch: %w", err)
	}
	fmt.Fprintf(o.Out, "sent first batch of %d (%s)\n", len(first), evs[0].ID)
	if o.Verify != nil {
		if err := o.Verify(ctx, first); err != nil {
			return fmt.Errorf("first batch read back: %w", err)
		}
		fmt.Fprintln(o.Out, "first batch read back: gone, nothing else")
	}
	if !o.Continue {
		fmt.Fprintf(o.Out, "stopped after the first batch; %d left\n", len(o.Targets)-len(first))
		return nil
	}
	rest := o.Targets[len(first):]
	for i := 0; i < len(rest); i += o.Batch {
		batch := rest[i:min(i+o.Batch, len(rest))]
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(o.Interval):
		}
		if h := o.Now().UTC().Hour(); h >= 2 && h < 4 {
			return fmt.Errorf("stopped at 02:00 UTC with %d left", len(rest)-i)
		}
		evs, err := DeletionEvents(o.SecretKey, batch, len(batch), o.Now())
		if err != nil {
			return err
		}
		if err := o.Send(ctx, evs[0]); err != nil {
			return fmt.Errorf("batch at %d: %w (stopped, %d left)", len(first)+i, err, len(rest)-i)
		}
		fmt.Fprintf(o.Out, "sent %d (%d left)\n", len(batch), len(rest)-i-len(batch))
	}
	return nil
}

// ErrNoAnswer means a relay did not finish answering (CLOSED, connection
// lost, time out): never the same as "no records".
var ErrNoAnswer = errors.New("relay did not finish answering")

// query returns the stored events for filter, or ErrNoAnswer unless the relay
// said it was done (EOSE). A partial list never passes for the whole one.
func query(ctx context.Context, relay *nostr.Relay, f nostr.Filter) ([]*nostr.Event, error) {
	sub, err := relay.Subscribe(ctx, nostr.Filters{f})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNoAnswer, err)
	}
	defer sub.Unsub()
	var evs []*nostr.Event
	for {
		select {
		case ev, ok := <-sub.Events:
			if !ok {
				return nil, fmt.Errorf("%w: subscription ended", ErrNoAnswer)
			}
			evs = append(evs, ev)
		case <-sub.EndOfStoredEvents:
			return evs, nil
		case reason := <-sub.ClosedReason:
			return nil, fmt.Errorf("%w: CLOSED: %s", ErrNoAnswer, reason)
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: %w", ErrNoAnswer, ctx.Err())
		}
	}
}

// Records reads every kind 30166 record by pubkey from the relay, a page of
// at most 1000 at a time going back in time.
func Records(ctx context.Context, relay *nostr.Relay, pubkey string) ([]*nostr.Event, error) {
	seen := map[string]*nostr.Event{}
	until := nostr.Now() + 1
	for {
		pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		page, err := query(pctx, relay, nostr.Filter{Kinds: []int{KindRelayRecord}, Authors: []string{pubkey}, Until: &until, Limit: 1000})
		cancel()
		if err != nil {
			return nil, err
		}
		oldest := until
		for _, e := range page {
			if prev, ok := seen[e.ID]; !ok || prev == nil {
				seen[e.ID] = e
			}
			if e.CreatedAt < oldest {
				oldest = e.CreatedAt
			}
		}
		if len(page) < 1000 || oldest >= until {
			break
		}
		until = oldest // same-second records may repeat; deduped by id
	}
	out := make([]*nostr.Event, 0, len(seen))
	for _, e := range seen {
		out = append(out, e)
	}
	return out, nil
}

// Verifier checks, after a batch, that its records are gone and that every
// other record is still there.
func Verifier(relay *nostr.Relay, pubkey string, before int) func(context.Context, []string) error {
	return func(ctx context.Context, deleted []string) error {
		qctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		left, err := query(qctx, relay, nostr.Filter{Kinds: []int{KindRelayRecord}, Authors: []string{pubkey}, Tags: nostr.TagMap{"d": deleted}})
		cancel()
		if err != nil {
			return err
		}
		if len(left) != 0 {
			return fmt.Errorf("%d of %d records still there", len(left), len(deleted))
		}
		all, err := Records(ctx, relay, pubkey)
		if err != nil {
			return err
		}
		if len(all) < before-len(deleted) {
			return fmt.Errorf("%d records left; want at least %d (%d before, %d deleted): something else went too", len(all), before-len(deleted), before, len(deleted))
		}
		return nil
	}
}
