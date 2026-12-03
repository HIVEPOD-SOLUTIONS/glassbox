// Command chainsync reconciles the chain with the public log: it registers and revokes money
// delegations on the delegations contract, keeps the fee accounts funded and copies the contracts'
// admin events into the log. It sends nothing unless CHAINSYNC_DRY_RUN=0. See docs/kms.md.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"strings"

	"glassbox/lib"
	"glassbox/lib/chain"
	"glassbox/lib/secrets"
	"glassbox/services/chainsync/syncer"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	cfg, err := syncer.LoadConfig(ctx, os.Getenv, nil)
	if err != nil {
		log.Fatal("chainsync: ", err)
	}
	res, err := secrets.NewResolver(ctx, os.Getenv, nil)
	if err != nil {
		log.Fatal(err)
	}
	internal, err := res.Secret(ctx, "INTERNAL_TOKEN")
	if err != nil {
		log.Fatal(err)
	}
	if internal.Value() == "" && os.Getenv("GLASSBOX_DEV_KEYS") != "1" {
		log.Fatal("INTERNAL_TOKEN must be set (or GLASSBOX_DEV_KEYS=1 for local development): without it chainsync's calls to the log are unauthenticated")
	}
	admin, funderClient, err := cfg.Clients()
	if err != nil {
		log.Fatal("chainsync: ", err)
	}
	ledger, err := chain.OpenLedger(cfg.DataDir)
	if err != nil {
		log.Fatal("chainsync: ", err)
	}
	logClient := lib.NewLogClient(cfg.LogURL, internal.Value())
	logClient.TokenSource = internal
	funder := &chain.Funder{Client: funderClient, Policy: cfg.Funding, Ledger: ledger, Logf: log.Printf}
	s, err := syncer.New(cfg, logClient, admin, funder)
	if err != nil {
		log.Fatal("chainsync: ", err)
	}
	s.Logf = log.Printf
	res.Start(ctx)

	mode := "LIVE: transactions will be sent"
	if cfg.DryRun {
		mode = "DRY RUN: nothing will be sent (set CHAINSYNC_DRY_RUN=0 to act)"
	}
	log.Printf("chainsync: %s; chain %s; admin %s, funder %s, gateway %s; record signer %s; every %s; paused file %s",
		mode, cfg.AdminCfg.ChainID, admin.Address(), funderClient.Address(), cfg.GatewayAddress, cfg.RecordSigner.DID, cfg.Interval, cfg.PausedFile)
	log.Printf("chainsync: funding targets %s", strings.Join(cfg.Funding.Allowed, ", "))
	go lib.Serve("chainsync status", cfg.Addr, lib.CORS(s.Handler()))
	s.Loop(ctx)
}
