// Command eventtail prints Glassbox events from NATS JetStream as they arrive, one JSON line each. Use it
// to see that the optional events (docs/nats.md) are flowing.
//
//	NATS_URL=nats://localhost:4222 go run ./events/cmd/eventtail            # new events only
//	NATS_URL=nats://localhost:4222 go run ./events/cmd/eventtail -all       # everything the stream still holds
//	NATS_URL=... NATS_CREDS_FILE=... go run ./events/cmd/eventtail -subject 'glassbox.alert.>'
package main

import (
	"crypto/tls"
	"crypto/x509"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"

	"github.com/nats-io/nats.go"
)

func main() {
	all := flag.Bool("all", false, "start from the oldest event the stream holds instead of new events only")
	subject := flag.String("subject", "glassbox.>", "subject filter")
	stream := flag.String("stream", "GLASSBOX", "stream name")
	flag.Parse()

	url := os.Getenv("NATS_URL")
	if url == "" {
		log.Fatal("set NATS_URL, for example nats://localhost:4222")
	}
	opts := []nats.Option{nats.Name("glassbox-eventtail")}
	if f := os.Getenv("NATS_CREDS_FILE"); f != "" {
		opts = append(opts, nats.UserCredentials(f))
	}
	if f := os.Getenv("NATS_CA_FILE"); f != "" {
		pem, err := os.ReadFile(f)
		if err != nil {
			log.Fatal(err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			log.Fatal("NATS_CA_FILE holds no PEM certificate")
		}
		opts = append(opts, nats.Secure(&tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}))
	}
	nc, err := nats.Connect(url, opts...)
	if err != nil {
		log.Fatal(err)
	}
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		log.Fatal(err)
	}
	deliver := nats.DeliverNew()
	if *all {
		deliver = nats.DeliverAll()
	}
	sub, err := js.Subscribe(*subject, func(m *nats.Msg) {
		fmt.Printf("%s %s\n", m.Subject, m.Data)
	}, nats.BindStream(*stream), deliver, nats.OrderedConsumer())
	if err != nil {
		log.Fatal(err)
	}
	defer sub.Unsubscribe()
	log.Printf("eventtail: listening on %s in stream %s (Ctrl-C to stop)", *subject, *stream)
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt)
	<-c
}
