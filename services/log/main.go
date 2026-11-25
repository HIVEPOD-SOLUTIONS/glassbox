// Command log is the Glassbox transparency log: an append-only Merkle log
// (Trillian Tessera tiles on S3/MinIO) that issues signed checkpoints and
// inclusion/consistency proofs. See spec sections 5 and 7.
package main

import (
	"log"
	"net/http"
	"os"
)

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", ok)

	// Internal: append a signed record; returns index + leaf hash.
	mux.HandleFunc("POST /v1/entries", todo)
	// Public, read-only.
	mux.HandleFunc("GET /checkpoint", todo)
	mux.HandleFunc("GET /tile/{level}/{index}", todo)
	mux.HandleFunc("GET /v1/proof/inclusion", todo)   // ?index=&size=
	mux.HandleFunc("GET /v1/proof/consistency", todo) // ?from=&to=

	addr := envOr("LOG_ADDR", ":8081")
	log.Printf("log service listening on %s", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}

func ok(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) }

func todo(w http.ResponseWriter, _ *http.Request) {
	http.Error(w, "not implemented", http.StatusNotImplemented)
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
