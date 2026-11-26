// Command log is the Glassbox transparency log: an append-only Merkle log (RFC 6962 hashing)
// that issues signed checkpoints and inclusion/consistency proofs, and serves immutable hash
// tiles so mirrors and verifiers can check it without trusting this process. Storage is a local
// append-only file; swapping in Trillian Tessera tiles on S3/MinIO only touches store.go.
// See spec sections 5 and 7.
package main

import (
	"log"
	"os"
	"path/filepath"
	"strings"

	"glassbox/lib"
)

func main() {
	signer, err := lib.SignerFromEnv(lib.RoleLog)
	if err != nil {
		log.Fatal(err)
	}
	l, err := OpenLog(lib.EnvOr("LOG_ID", "glassbox"), signer, lib.EnvOr("LOG_DATA_DIR", "./data"))
	if err != nil {
		log.Fatal(err)
	}

	allowed := map[string]bool{}
	for _, d := range strings.Split(os.Getenv("LOG_ALLOWED_SIGNERS"), ",") {
		if d = strings.TrimSpace(d); d != "" {
			allowed[d] = true
		}
	}
	if os.Getenv("GLASSBOX_DEV_KEYS") == "1" {
		for _, role := range []string{lib.RoleAPI, lib.RoleRules, lib.RoleGateway, lib.RoleAnchor, lib.RolePayout, lib.RoleCharity, lib.RoleProgLead, lib.RoleInference, lib.RolePublisher} {
			allowed[lib.DevSigner(role).DID] = true
		}
	}
	signersFile := ""
	if dir := lib.EnvOr("LOG_DATA_DIR", "./data"); dir != "" {
		signersFile = filepath.Join(dir, "signers.txt")
		if b, err := os.ReadFile(signersFile); err == nil {
			for _, d := range strings.Fields(string(b)) {
				allowed[d] = true
			}
		}
	}
	if len(allowed) == 0 {
		log.Fatal("no allowed signers: set LOG_ALLOWED_SIGNERS (comma-separated DIDs)")
	}

	srv := &Server{log: l, allowed: allowed, appendTk: os.Getenv("INTERNAL_TOKEN"), signers: signersFile}
	log.Printf("log %q signer %s size %d", lib.EnvOr("LOG_ID", "glassbox"), signer.DID, l.Size())
	lib.Serve("log service", lib.EnvOr("LOG_ADDR", ":8081"), srv.Routes())
}
