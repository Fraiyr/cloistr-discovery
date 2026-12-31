package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nbd-wtf/go-nostr"
	"github.com/nbd-wtf/go-nostr/nip19"

	"git.aegis-hq.xyz/coldforge/cloistr-discovery/internal/config"
	"git.aegis-hq.xyz/coldforge/cloistr-discovery/internal/retract"
)

// runRetract is `discovery retract-made-up [-apply [-continue]]`: take back
// the kind 30166 records published for made-up addresses. Dry run unless
// -apply; with -apply it sends the first batch, reads it back, and stops
// unless -continue. Started by hand in the pod. The key comes from the
// service's own config and is never printed.
func runRetract(args []string) error {
	fs := flag.NewFlagSet("retract-made-up", flag.ContinueOnError)
	apply := fs.Bool("apply", false, "send deletions (default: dry run)")
	cont := fs.Bool("continue", false, "go on after the first batch was read back")
	first := fs.Int("first", 10, "first batch, read back before anything else")
	batch := fs.Int("batch", 50, "later batches")
	every := fs.Duration("every", 10*time.Second, "pause between later batches")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	sk, err := secretKey(cfg.PrivateKey)
	if err != nil {
		return err
	}
	pk, err := nostr.GetPublicKey(sk)
	if err != nil {
		return fmt.Errorf("public key: %w", err)
	}
	if len(cfg.PublishRelays) != 1 {
		return fmt.Errorf("want exactly one publish relay, have %d", len(cfg.PublishRelays))
	}
	ctx := context.Background()
	relay, err := nostr.RelayConnect(ctx, cfg.PublishRelays[0])
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer relay.Close()

	records, err := retract.Records(ctx, relay, pk)
	if err != nil {
		return fmt.Errorf("read records: %w", err)
	}
	plan := retract.Plan(records)
	fmt.Printf("records %d; made up %d; stay: NIP-11 differs %d, no plain record %d, no NIP-11 %d\n",
		plan.Total, len(plan.Retract), plan.Differ, plan.NoPlain, plan.NoNIP11)

	send := func(ctx context.Context, ev *nostr.Event) error {
		err := relay.Publish(ctx, *ev)
		if err != nil && strings.Contains(err.Error(), "auth-required") {
			if aerr := relay.Auth(ctx, func(a *nostr.Event) error { return a.Sign(sk) }); aerr != nil {
				return aerr
			}
			err = relay.Publish(ctx, *ev)
		}
		return err
	}
	return retract.Run(ctx, retract.Options{
		Targets: plan.Retract, SecretKey: sk, PubKey: pk,
		First: *first, Batch: *batch, Interval: *every,
		DryRun: !*apply, Continue: *cont, Out: os.Stdout,
		Send: send, Verify: retract.Verifier(relay, pk, plan.Total),
	})
}

func secretKey(key string) (string, error) {
	if key == "" {
		return "", errors.New("no NOSTR_PRIVATE_KEY: this needs the service's own key")
	}
	if strings.HasPrefix(key, "nsec1") {
		_, data, err := nip19.Decode(key)
		if err != nil {
			return "", errors.New("NOSTR_PRIVATE_KEY is not a valid nsec")
		}
		return data.(string), nil
	}
	if len(key) != 64 {
		return "", errors.New("NOSTR_PRIVATE_KEY is not 64 hex characters")
	}
	return key, nil
}
