// Command attestctl verifies AWS Nitro attestation documents and aws-nitro receipts offline.
//
//	attestctl root                                   print the pinned AWS Nitro root's SHA-256
//	attestctl verify -doc FILE [-receipt FILE] [-policy FILE] [-now UNIX]
//
// FILE for -doc is the raw COSE document or its base64. -receipt is JSON with model_digest,
// input_hash, output_hash and attestation (an inference.receipt body works). -policy is a model
// manifest's attestation_policy JSON. -now defaults to the current time; to check an old receipt use
// the receipt's own ts (certificates are checked at that moment, as in the browser verifier).
// The trust root is the pinned AWS root unless ATTEST_TEST_ROOT_PEM is set (tests only; refused when
// GLASSBOX_ENV=production). Exit status 0 means every requested check passed.
package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"glassbox/lib/attest"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "root":
		r, err := attest.RootsFromEnv(os.Getenv)
		if err != nil {
			fatal(err)
		}
		fmt.Printf("%s test=%v\n", r.SHA256(), r.Test)
	case "verify":
		verify(os.Args[2:])
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: attestctl root | verify -doc FILE [-receipt FILE] [-policy FILE] [-now UNIX]")
	os.Exit(2)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "attestctl:", err)
	os.Exit(1)
}

func readJSON(path string, v any) {
	raw, err := os.ReadFile(path)
	if err != nil {
		fatal(err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		fatal(fmt.Errorf("%s: %w", path, err))
	}
}

func verify(args []string) {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	doc := fs.String("doc", "", "attestation document (raw COSE or base64)")
	rcpt := fs.String("receipt", "", "receipt JSON")
	pol := fs.String("policy", "", "attestation_policy JSON")
	now := fs.Int64("now", time.Now().Unix(), "Unix seconds to judge the document at")
	_ = fs.Parse(args)
	if *doc == "" {
		usage()
	}
	raw, err := os.ReadFile(*doc)
	if err != nil {
		fatal(err)
	}
	if t := bytes.TrimSpace(raw); len(t) > 0 && t[0] != 0xd2 && t[0] != 0x84 {
		if b, err := base64.StdEncoding.DecodeString(string(t)); err == nil {
			raw = b
		}
	}
	roots, err := attest.RootsFromEnv(os.Getenv)
	if err != nil {
		fatal(err)
	}
	req := attest.Request{DocumentB64: base64.StdEncoding.EncodeToString(raw), Now: *now}
	if roots.Test {
		fmt.Fprintln(os.Stderr, "WARNING: trusting a TEST root (ATTEST_TEST_ROOT_PEM), not AWS")
		req.RootPEM = &roots.PEM
	}
	if *rcpt != "" {
		var r attest.Receipt
		readJSON(*rcpt, &r)
		req.Receipt = &r
	}
	if *pol != "" {
		var p attest.Policy
		readJSON(*pol, &p)
		req.Policy = &p
	}
	sum, err := attest.Verify(req)
	if err != nil {
		e := err.(*attest.Error)
		out, _ := json.MarshalIndent(map[string]any{"ok": false, "error": e.Code, "detail": e.Detail, "meaning": attest.Explain(e.Code)}, "", "  ")
		fmt.Println(string(out))
		os.Exit(1)
	}
	out, _ := json.MarshalIndent(map[string]any{"ok": true, "summary": sum}, "", "  ")
	fmt.Println(string(out))
}
