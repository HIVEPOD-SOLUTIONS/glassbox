// Command staff-enroll is the operator's break-glass path for passkeys: it creates a single-use
// enrollment link for a named staff member straight in the database, for when nobody can sign in
// as an admin (the last admin lost their authenticator, or STAFF_AUTH=passkey was switched on
// before anyone enrolled). It needs the same DATABASE_URL the API uses and writes the same audit
// event, marked as made by an operator. See docs/passkeys.md.
//
//	DATABASE_URL=... CHARITY_ID=charity_demo go run ./cmd/staff-enroll -staff stf_admin -base-url https://charity.example.org
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"glassbox/services/api/internal/enrollment"
)

func main() {
	staff := flag.String("staff", "", "staff id to enrol (required)")
	ttl := flag.Duration("ttl", time.Hour, "how long the link works")
	base := flag.String("base-url", "", "web app origin, to print a ready-to-open link")
	flag.Parse()
	url := os.Getenv("DATABASE_URL")
	if url == "" || *staff == "" {
		log.Fatal("usage: DATABASE_URL=... [CHARITY_ID=...] staff-enroll -staff <id> [-ttl 1h] [-base-url https://...]")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		log.Fatal("DATABASE_URL is not usable")
	}
	defer pool.Close()
	charity := os.Getenv("CHARITY_ID")
	if charity == "" {
		charity = "charity_demo"
	}
	if err := run(ctx, pool, os.Stdout, charity, *staff, *base, *ttl); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, pool *pgxpool.Pool, out io.Writer, charity, staff, base string, ttl time.Duration) error {
	if ttl <= 0 || ttl > 7*24*time.Hour {
		return fmt.Errorf("-ttl must be between 1s and 168h")
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT set_config('app.charity_id', $1, true)`, charity); err != nil {
		return err
	}
	token, exp, name, err := enrollment.Create(ctx, tx, charity, staff, "", ttl)
	if err == pgx.ErrNoRows {
		return fmt.Errorf("no staff member %q in charity %q", staff, charity)
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	fmt.Fprintf(out, "Enrollment for %s (%s), valid until %s, single use.\n", name, staff, exp.UTC().Format(time.RFC3339))
	if base != "" {
		fmt.Fprintf(out, "%s/charity/enroll?token=%s\n", base, token)
	} else {
		fmt.Fprintf(out, "token: %s\n", token)
	}
	return nil
}
