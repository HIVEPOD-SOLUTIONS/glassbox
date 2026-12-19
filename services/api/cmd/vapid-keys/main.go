// Command vapid-keys makes the key pair that browser push needs (docs/notifications.md, "Every role"). Run it once and keep the private key secret:
//
//	go run ./cmd/vapid-keys
//
// Put the three lines it prints into the API's environment (.env.vm): VAPID_PUBLIC_KEY is public (the web app is given it), VAPID_PRIVATE_KEY is not.
// Changing the pair later makes every subscribed browser stop receiving until it subscribes again.
package main

import (
	"fmt"
	"log"

	"github.com/SherClockHolmes/webpush-go"
)

func main() {
	priv, pub, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("VAPID_PUBLIC_KEY=%s\nVAPID_PRIVATE_KEY=%s\nVAPID_SUBJECT=mailto:you@example.org   # change this to a real contact address\n", pub, priv)
}
