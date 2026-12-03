package events

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/nats-io/nats.go"
)

// jsSink is the real sink: a NATS connection and a JetStream context. Publishing waits for the
// stream's acknowledgement, so "sent" means the server stored the event.
type jsSink struct {
	nc *nats.Conn
	js nats.JetStreamContext
}

func connectJetStream(cfg Config) (sink, error) {
	opts := []nats.Option{
		nats.Name("glassbox-" + cfg.Service),
		nats.Timeout(cfg.Timeout),
		nats.MaxReconnects(-1), // keep trying for as long as the service runs
		nats.ReconnectWait(2 * time.Second),
		nats.NoEcho(),
	}
	if cfg.Creds != "" {
		opts = append(opts, nats.UserCredentials(cfg.Creds))
	}
	if cfg.CAFile != "" {
		pem, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("NATS_CA_FILE: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("NATS_CA_FILE holds no PEM certificate")
		}
		opts = append(opts, nats.Secure(&tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}))
	}
	nc, err := nats.Connect(cfg.URL, opts...)
	if err != nil {
		return nil, err
	}
	js, err := nc.JetStream(nats.MaxWait(cfg.Timeout))
	if err != nil {
		nc.Close()
		return nil, err
	}
	if err := ensureStream(js, cfg); err != nil {
		nc.Close()
		return nil, err
	}
	return &jsSink{nc: nc, js: js}, nil
}

// ensureStream uses the stream if it exists (an operator may have created it with their own limits),
// or another stream that already holds the subjects, and otherwise creates it: file storage, kept a week, old events discarded first, duplicates within
// two minutes dropped by event id.
func ensureStream(js nats.JetStreamContext, cfg Config) error {
	if _, err := js.StreamInfo(cfg.Stream); err == nil {
		return nil
	} else if !errors.Is(err, nats.ErrStreamNotFound) {
		return fmt.Errorf("stream %s: %w", cfg.Stream, err)
	}
	// An operator may already have a stream over these subjects under another name; JetStream refuses a
	// second one that overlaps, so publish into theirs.
	if name, err := js.StreamNameBySubject(Prefix + ">"); err == nil && name != "" {
		log.Printf("events: using the existing stream %s, which already holds %s>", name, Prefix)
		return nil
	}
	_, err := js.AddStream(&nats.StreamConfig{
		Name:       cfg.Stream,
		Subjects:   []string{Prefix + ">"},
		Storage:    nats.FileStorage,
		Retention:  nats.LimitsPolicy,
		Discard:    nats.DiscardOld,
		MaxAge:     7 * 24 * time.Hour,
		Duplicates: 2 * time.Minute,
		Replicas:   cfg.Replicas,
	})
	if err != nil && !errors.Is(err, nats.ErrStreamNameAlreadyInUse) {
		return fmt.Errorf("create stream %s: %w", cfg.Stream, err)
	}
	return nil
}

func (s *jsSink) publish(subject, id string, data []byte, timeout time.Duration) error {
	_, err := s.js.Publish(subject, data, nats.MsgId(id), nats.AckWait(timeout))
	return err
}

func (s *jsSink) close() { s.nc.Drain() }
