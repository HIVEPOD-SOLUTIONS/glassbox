// Command api serves cases, rules, donations, appeals and donor tracking.
// It also hosts the rules engine (CEL via cel-go): POST /v1/evaluate/{id}
// runs the current signed rule on confirmed facts, logs case.decision and,
// if approved, signs a payout approval. See spec sections 5.3, 5.5 and 7.
package main

import (
	"log"
	"net/http"
	"os"
)

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", ok)

	// Rules: draft and publish (passkey-signed) versions.
	mux.HandleFunc("POST /v1/rules", todo)
	mux.HandleFunc("POST /v1/rules/{id}/publish", todo)

	// Applications (web; SMS arrives via webhook).
	mux.HandleFunc("POST /v1/applications", todo)
	mux.HandleFunc("POST /v1/applications/{id}/confirm", todo)
	mux.HandleFunc("POST /v1/applications/{id}/appeal", todo)

	// Rules engine: decision + signed payout approval.
	mux.HandleFunc("POST /v1/evaluate/{id}", todo)

	// Donations and donor tracking.
	mux.HandleFunc("POST /v1/donations", todo)
	mux.HandleFunc("GET /track/{token}", todo)

	addr := envOr("API_ADDR", ":8080")
	log.Printf("api listening on %s", addr)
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
