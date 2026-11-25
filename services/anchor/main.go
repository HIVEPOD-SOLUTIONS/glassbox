// Command anchor is a worker that, every N seconds or M records, fetches the
// latest signed checkpoint from the log service and anchors it on ME Network
// via the glassbox-anchor contract, then logs checkpoint.anchor.
//
// The chain is behind the Anchorer interface so other connectors can be added
// without touching the core.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"strconv"
	"time"
)

// Checkpoint is a signed log head.
type Checkpoint struct {
	LogID      string
	Size       uint64
	Root       []byte
	SignedNote string
}

// Anchorer writes a checkpoint to an external chain and returns the tx hash.
type Anchorer interface {
	Anchor(ctx context.Context, cp Checkpoint) (txHash string, err error)
}

func main() {
	every := time.Duration(envInt("ANCHOR_EVERY_SECONDS", 300)) * time.Second
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	log.Printf("anchor worker: every %s", every)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			// TODO: GET {LOG_URL}/checkpoint; skip if size <= last anchored;
			// call the ME connector; append checkpoint.anchor; publish checkpoint.anchored.
			log.Println("anchor tick (not implemented)")
		}
	}
}

func envInt(k string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(k)); err == nil && v > 0 {
		return v
	}
	return def
}
