// Command staff-key makes the Ed25519 key a staff member signs rule.publish records with. The seed is
// written to a file only you can read, never printed; the public did:key is printed with the SQL that
// records it against the staff member. Run it on your own machine, not the server.
//
//	go run ./cmd/staff-key -out ./ada.seed
package main

import (
	"encoding/base64"
	"flag"
	"fmt"
	"log"
	"os"

	"glassbox/lib"
)

func main() {
	out := flag.String("out", "", "file to write the base64 seed to (required, must not exist)")
	flag.Parse()
	if *out == "" {
		log.Fatal("usage: staff-key -out <file>")
	}
	s, err := lib.GenerateSigner()
	if err != nil {
		log.Fatal(err)
	}
	f, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		log.Fatal(err)
	}
	if _, err := fmt.Fprintln(f, base64.StdEncoding.EncodeToString(s.Priv.Seed())); err != nil {
		log.Fatal(err)
	}
	if err := f.Close(); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Seed written to %s (keep it private; it is what you paste into Sign and publish).\n", *out)
	fmt.Printf("Public key: %s\n", s.DID)
	fmt.Printf("SQL: UPDATE staff SET signing_did = '%s' WHERE id = 'STAFF_ID';\n", s.DID)
}
