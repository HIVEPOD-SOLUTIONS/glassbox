// Command log is the Glassbox transparency log: an append-only Merkle log (RFC 6962 hashing)
// that issues signed checkpoints and inclusion/consistency proofs, and serves immutable hash
// tiles so mirrors and verifiers can check it without trusting this process. Storage is a local
// append-only file; swapping in Trillian Tessera tiles on S3/MinIO only touches store.go.
// See spec sections 5 and 7.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"glassbox/lib"
	"glassbox/lib/events"
	"glassbox/lib/kms"
	"glassbox/lib/secrets"
)

// maxLogIDLen keeps checkpoints and checkpoint.anchor records far below the 4096-byte KMS signing limit.
const maxLogIDLen = 64

func main() {
	ctx := context.Background()
	res, err := secrets.NewResolver(ctx, os.Getenv, nil)
	if err != nil {
		log.Fatal(err)
	}
	appendTk, err := res.Secret(ctx, "INTERNAL_TOKEN")
	if err != nil {
		log.Fatal(err)
	}
	if appendTk.Value() == "" && os.Getenv("GLASSBOX_DEV_KEYS") != "1" {
		log.Fatal("INTERNAL_TOKEN must be set (or GLASSBOX_DEV_KEYS=1 for local development): without it the log's append endpoint is open to any pod that can reach it")
	}
	res.Start(ctx)
	signer, err := lib.SignerFromEnv(lib.RoleLog)
	if err != nil {
		log.Fatal(err)
	}
	if id := lib.EnvOr("LOG_ID", "glassbox"); len(id) > maxLogIDLen {
		log.Fatalf("LOG_ID may be at most %d characters (it is written into every signed checkpoint and anchor record)", maxLogIDLen)
	}
	l, err := OpenLog(lib.EnvOr("LOG_ID", "glassbox"), signer, lib.EnvOr("LOG_DATA_DIR", "./data"))
	if err != nil {
		log.Fatal(err)
	}

	dataDir := lib.EnvOr("LOG_DATA_DIR", "./data")
	allowed, fixed, signersFile, err := allowedSigners(os.Getenv, dataDir)
	if err != nil {
		log.Fatal(err)
	}
	if len(allowed) == 0 {
		log.Fatal("no allowed signers: set LOG_ALLOWED_SIGNERS (comma-separated did=type|type bindings; with AWS KMS use the output of `keyctl did` for each service key)")
	}

	srv := &Server{log: l, allowed: allowed, fixed: fixed, dev: os.Getenv("GLASSBOX_DEV_KEYS") == "1", appendTk: appendTk.Value(), appendSrc: appendTk, signers: signersFile, attestedTk: os.Getenv("LOG_ATTESTED_TOKEN")}
	if srv.events, err = events.FromEnv(os.Getenv, "log", func() (string, error) {
		src, err := res.Secret(ctx, "NATS_URL")
		if err != nil {
			return "", err
		}
		return src.Value(), nil
	}); err != nil {
		log.Fatal(err)
	}
	log.Printf("nats events: %s", srv.events.State())
	log.Printf("log %q signer %s size %d", lib.EnvOr("LOG_ID", "glassbox"), signer.DID, l.Size())
	if pub := strings.TrimSpace(os.Getenv("LOG_PUBLIC_ADDR")); pub != "" {
		// the internet-facing, read-only listener (see PublicRoutes): route the ingress here, never to LOG_ADDR
		go lib.Serve("log public (read-only)", pub, srv.PublicRoutes())
	}
	lib.Serve("log service", lib.EnvOr("LOG_ADDR", ":8081"), srv.Routes())
}

// allowedSigners decides which DIDs may append, and which record types each may append.
//
//   - LOG_ALLOWED_SIGNERS: comma-separated did=type|type bindings (for example
//     did:key:z6Mk...=donation.received|appeal.opened). With GLASSBOX_KEY_PROVIDER=aws-kms the DIDs are
//     those printed by `keyctl did --key <kms key>`. A bare DID (the old format) stops the service: it
//     never means "any type". `*` as the type list is the dev-only opt-out, refused unless
//     GLASSBOX_DEV_KEYS=1.
//   - GLASSBOX_DEV_KEYS=1 adds the public, deterministic dev DIDs, each bound to its role's types
//     (lib.RoleRecordTypes). It is refused when KMS is selected, because those keys are published in
//     the source.
//   - <dataDir>/signers.txt holds signers registered at runtime (POST /v1/signers), one did=types line each.
//
// The second result lists the DIDs bound by configuration; runtime registration can not change those.
func allowedSigners(getenv func(string) string, dataDir string) (signerSet, map[string]bool, string, error) {
	useKMS, err := kms.Selected(getenv)
	if err != nil {
		return nil, nil, "", err
	}
	dev := getenv("GLASSBOX_DEV_KEYS") == "1"
	allowed := signerSet{}
	fixed := map[string]bool{}
	for _, b := range strings.Split(getenv("LOG_ALLOWED_SIGNERS"), ",") {
		if strings.TrimSpace(b) == "" {
			continue
		}
		did, types, err := parseBinding(b, dev)
		if err != nil {
			return nil, nil, "", fmt.Errorf("LOG_ALLOWED_SIGNERS: %w", err)
		}
		allowed.add(did, types)
		fixed[did] = true
	}
	if dev {
		if useKMS {
			return nil, nil, "", fmt.Errorf("GLASSBOX_DEV_KEYS=1 is refused when %s=%s", kms.EnvProvider, kms.ProviderAWSKMS)
		}
		for role, types := range lib.RoleRecordTypes {
			d := lib.DevSigner(role).DID
			allowed.add(d, map[string]bool{})
			for _, t := range types {
				allowed[d][t] = true
			}
			fixed[d] = true
		}
	}
	signersFile := ""
	if dataDir != "" {
		signersFile = filepath.Join(dataDir, "signers.txt")
		if b, err := os.ReadFile(signersFile); err == nil {
			if err := loadSignersFile(allowed, string(b), dev); err != nil {
				return nil, nil, "", err
			}
		}
	}
	return allowed, fixed, signersFile, nil
}
