// Command charity-init creates a real charity and its first administrator in an empty database, and prints the
// administrator's one-time passkey link. It replaces the demo seed for a real deployment: it needs no shared staff
// token and no development keys, and writes only what you name. Safe to run again (it adds nothing twice).
//
//	DATABASE_URL=... go run ./cmd/charity-init -charity-id charity_main -name "Hope Relief Fund" \
//	    -root-did did:key:z6Mk... -admin-name "Ada Obi" -base-url https://glassbox.example.org
//
// -root-did is the charity's public identity (a did:key). Then create the second administrator from the portal
// (Staff, "Add a person"), so losing one authenticator does not lock you out. See deploy/README.md.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"glassbox/services/api/internal/enrollment"
	"glassbox/services/api/migrations"
)

var idRe = regexp.MustCompile(`^[a-z][a-z0-9_]{2,40}$`)

func main() {
	charity := flag.String("charity-id", "", "charity id; must equal the API's CHARITY_ID (required)")
	name := flag.String("name", "", "the charity's name (required)")
	root := flag.String("root-did", "", "the charity's public did:key (required)")
	admin := flag.String("admin-name", "", "the first administrator's name (required)")
	adminID := flag.String("admin-id", "stf_admin", "the first administrator's staff id")
	ttl := flag.Duration("ttl", time.Hour, "how long the passkey link works")
	base := flag.String("base-url", "", "web app origin, to print a ready-to-open link")
	flag.Parse()
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		log.Fatal("DATABASE_URL is required")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		log.Fatal("DATABASE_URL is not usable")
	}
	defer pool.Close()
	if err := migrations.Apply(ctx, pool); err != nil {
		log.Fatal(err)
	}
	if err := run(ctx, pool, os.Stdout, *charity, *name, *root, *adminID, *admin, *base, *ttl); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, pool *pgxpool.Pool, out io.Writer, charity, name, root, adminID, adminName, base string, ttl time.Duration) error {
	switch {
	case !idRe.MatchString(charity):
		return fmt.Errorf("-charity-id must be lower-case letters, digits and _ (3 to 41 characters)")
	case strings.TrimSpace(name) == "" || strings.TrimSpace(adminName) == "":
		return fmt.Errorf("-name and -admin-name are required")
	case !strings.HasPrefix(root, "did:key:z") || len(root) < 20:
		return fmt.Errorf("-root-did must be a did:key")
	case !idRe.MatchString(adminID):
		return fmt.Errorf("-admin-id must be lower-case letters, digits and _")
	case ttl <= 0 || ttl > 7*24*time.Hour:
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
	if _, err := tx.Exec(ctx, `INSERT INTO charities (id, name, root_did) VALUES ($1,$2,$3) ON CONFLICT (id) DO NOTHING`, charity, strings.TrimSpace(name), root); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO staff (id, charity_id, display_name, role) VALUES ($1,$2,$3,'admin') ON CONFLICT (id) DO NOTHING`, adminID, charity, strings.TrimSpace(adminName)); err != nil {
		return err
	}
	token, exp, who, err := enrollment.Create(ctx, tx, charity, adminID, "", ttl)
	if err == pgx.ErrNoRows {
		return fmt.Errorf("no staff member %q in charity %q (is %q already used by another charity?)", adminID, charity, adminID)
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	fmt.Fprintf(out, "Charity %s is ready. Passkey link for %s (%s), valid until %s, single use:\n", charity, who, adminID, exp.UTC().Format(time.RFC3339))
	if base != "" {
		fmt.Fprintf(out, "%s/charity/enroll?token=%s\n", strings.TrimRight(base, "/"), token)
	} else {
		fmt.Fprintf(out, "token: %s\n", token)
	}
	return nil
}
