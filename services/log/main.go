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
	allowed, signersFile, err := allowedSigners(os.Getenv, dataDir)
	if err != nil {
		log.Fatal(err)
	}
	if len(allowed) == 0 {
		log.Fatal("no allowed signers: set LOG_ALLOWED_SIGNERS (comma-separated DIDs; with AWS KMS use the output of `keyctl did` for each service key)")
	}

	srv := &Server{log: l, allowed: allowed, appendTk: appendTk.Value(), appendSrc: appendTk, signers: signersFile, attestedTk: os.Getenv("LOG_ATTESTED_TOKEN")}
	log.Printf("log %q signer %s size %d", lib.EnvOr("LOG_ID", "glassbox"), signer.DID, l.Size())
	lib.Serve("log service", lib.EnvOr("LOG_ADDR", ":8081"), srv.Routes())
}

// allowedSigners decides which DIDs may append.
//
//   - LOG_ALLOWED_SIGNERS: comma-separated did:key values. With GLASSBOX_KEY_PROVIDER=aws-kms
//     these are the DIDs printed by `keyctl did --key <kms key>` for the api, rules, gateway,
//     anchor, ... keys (and the charity DID printed by `keyctl wrap-charity-seed`).
//   - GLASSBOX_DEV_KEYS=1 adds the public, deterministic dev DIDs. It is refused when KMS is
//     selected, because those keys are published in the source.
//   - <dataDir>/signers.txt holds signers registered at runtime (POST /v1/signers).
func allowedSigners(getenv func(string) string, dataDir string) (map[string]bool, string, error) {
	useKMS, err := kms.Selected(getenv)
	if err != nil {
		return nil, "", err
	}
	allowed := map[string]bool{}
	for _, d := range strings.Split(getenv("LOG_ALLOWED_SIGNERS"), ",") {
		if d = strings.TrimSpace(d); d != "" {
			if _, err := lib.PubFromDID(d); err != nil {
				return nil, "", fmt.Errorf("LOG_ALLOWED_SIGNERS: %w", err)
			}
			allowed[d] = true
		}
	}
	if getenv("GLASSBOX_DEV_KEYS") == "1" {
		if useKMS {
			return nil, "", fmt.Errorf("GLASSBOX_DEV_KEYS=1 is refused when %s=%s", kms.EnvProvider, kms.ProviderAWSKMS)
		}
		for _, role := range []string{lib.RoleAPI, lib.RoleRules, lib.RoleGateway, lib.RoleAnchor, lib.RolePayout, lib.RoleCharity, lib.RoleProgLead, lib.RoleInference, lib.RolePublisher, lib.RoleChainSync} {
			allowed[lib.DevSigner(role).DID] = true
		}
	}
	signersFile := ""
	if dataDir != "" {
		signersFile = filepath.Join(dataDir, "signers.txt")
		if b, err := os.ReadFile(signersFile); err == nil {
			for _, d := range strings.Fields(string(b)) {
				allowed[d] = true
			}
		}
	}
	return allowed, signersFile, nil
}
