// Command anchor is a worker that, every N seconds or M records, fetches the latest signed
// checkpoint from the log service, checks it (signature, and a consistency proof against the last
// head it anchored, so a rewritten log is caught), anchors it on a chain through the Anchorer
// interface and logs checkpoint.anchor. See spec sections 7 and 10.1.
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"glassbox/lib"
	"glassbox/lib/secrets"
)

func main() {
	res, err := secrets.NewResolver(context.Background(), os.Getenv, nil)
	if err != nil {
		log.Fatal(err)
	}
	internal, err := res.Secret(context.Background(), "INTERNAL_TOKEN")
	if err != nil {
		log.Fatal(err)
	}
	if internal.Value() == "" && os.Getenv("GLASSBOX_DEV_KEYS") != "1" {
		log.Fatal("INTERNAL_TOKEN must be set (or GLASSBOX_DEV_KEYS=1 for local development): without it the anchor's calls to the log are unauthenticated")
	}
	signer, err := lib.SignerFromEnv(lib.RoleAnchor)
	if err != nil {
		log.Fatal(err)
	}
	logSigner := os.Getenv("LOG_SIGNER_DID")
	if logSigner == "" && os.Getenv("GLASSBOX_DEV_KEYS") == "1" {
		logSigner = lib.DevSigner(lib.RoleLog).DID
	}
	if logSigner == "" {
		log.Fatal("LOG_SIGNER_DID is required: the anchor must know which key signs the log's checkpoints")
	}
	charity := os.Getenv("CHARITY_DID")
	if charity == "" && os.Getenv("GLASSBOX_DEV_KEYS") == "1" {
		charity = lib.DevSigner(lib.RoleCharity).DID
	}
	if charity == "" {
		log.Fatal("CHARITY_DID is required")
	}

	logURL := lib.EnvOr("LOG_URL", "http://localhost:8081")
	dataDir := lib.EnvOr("ANCHOR_DATA_DIR", "./data")
	_ = os.MkdirAll(dataDir, 0o750)
	var anchorer Anchorer = MockAnchorer{Path: filepath.Join(dataDir, "mockchain.jsonl")}
	if os.Getenv("ANCHOR_CHAIN") == "me" {
		me, err := meAnchorerFromEnv(os.Getenv)
		if err != nil {
			log.Fatal(err)
		}
		log.Printf("anchor: ME chain %s, signing as %s, contract %s", os.Getenv("ME_CHAIN_ID"), me.Client.Address(), me.Contract)
		anchorer = me
	}
	logClient := lib.NewLogClient(logURL, internal.Value())
	logClient.TokenSource = internal
	w := &Worker{
		log: logClient, logURL: logURL, logSigner: logSigner, signer: signer, charity: charity,
		anchorer: anchorer, every: time.Duration(lib.EnvInt("ANCHOR_EVERY_SECONDS", 300)) * time.Second,
		minNew: uint64(lib.EnvInt("ANCHOR_EVERY_RECORDS", 100)), statePath: filepath.Join(dataDir, "state.json"), httpc: &http.Client{Timeout: 15 * time.Second},
	}
	if err := w.load(); err != nil {
		log.Fatal(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	res.Start(ctx)
	go func() {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /healthz", func(rw http.ResponseWriter, _ *http.Request) { rw.Write([]byte("ok")) })
		mux.HandleFunc("GET /status", w.status)
		mux.HandleFunc("GET /chain/{tx}", w.chain)
		lib.Serve("anchor status", lib.EnvOr("ANCHOR_ADDR", ":8083"), lib.CORS(mux))
	}()
	log.Printf("anchor worker: chain %s, every %s or %d records, signer %s", anchorer.Chain(), w.every, w.minNew, signer.DID)
	w.Run(ctx, time.Duration(lib.EnvInt("ANCHOR_POLL_SECONDS", 5))*time.Second)
}
