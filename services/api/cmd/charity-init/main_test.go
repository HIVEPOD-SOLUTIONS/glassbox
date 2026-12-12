package main

import (
	"bytes"
	"context"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"glassbox/services/api/internal/enrollment"
	"glassbox/services/api/migrations"
)

const testRoot = "did:key:z6MkhaXgBZDvotDkL5257faiztiGiC2QtKLGpbnnEGta2doK"

func TestRun(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	// Its own schema: the api package's tests drop and rebuild `public` on this same database.
	schema := "init_" + strings.NewReplacer(".", "").Replace(time.Now().Format("150405.000000000"))
	admin, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if _, err := admin.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec(ctx, `DROP SCHEMA `+schema+` CASCADE`)
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := migrations.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := run(ctx, pool, &out, "charity_main", "Hope Relief Fund", testRoot, "stf_admin", "Ada Obi", "https://glassbox.example.org/", time.Hour); err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`https://glassbox\.example\.org/charity/enroll\?token=(pke_[A-Za-z0-9_-]{32})`).FindStringSubmatch(out.String())
	if m == nil {
		t.Fatalf("no link in output: %q", out.String())
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM charities WHERE id='charity_main' AND name='Hope Relief Fund' AND root_did=$1`, testRoot).Scan(&n); err != nil || n != 1 {
		t.Fatalf("charity row: %d %v", n, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM staff WHERE id='stf_admin' AND charity_id='charity_main' AND role='admin' AND display_name='Ada Obi'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("admin row: %d %v", n, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM staff_enrollments WHERE token_hash=$1 AND staff_id='stf_admin' AND used_at IS NULL`, enrollment.Hash(m[1])).Scan(&n); err != nil || n != 1 {
		t.Fatalf("enrollment row: %d %v", n, err)
	}

	// Running it again adds no second charity or administrator, and gives a fresh link.
	if err := run(ctx, pool, &out, "charity_main", "Hope Relief Fund", testRoot, "stf_admin", "Ada Obi", "", time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM charities), (SELECT count(*) FROM staff)`).Scan(&n, new(int)); err != nil || n != 1 {
		t.Fatalf("charities after a second run: %d %v", n, err)
	}

	for name, args := range map[string][]string{
		"bad charity id": {"Charity Main", "N", testRoot, "stf_admin", "A"},
		"no name":        {"charity_x", " ", testRoot, "stf_admin", "A"},
		"not a did":      {"charity_x", "N", "did:web:example.org", "stf_admin", "A"},
		"no admin name":  {"charity_x", "N", testRoot, "stf_admin", ""},
		"bad admin id":   {"charity_x", "N", testRoot, "Admin 1", "A"},
	} {
		if err := run(ctx, pool, &out, args[0], args[1], args[2], args[3], args[4], "", time.Hour); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := run(ctx, pool, &out, "charity_x", "N", testRoot, "stf_admin", "A", "", 0); err == nil {
		t.Error("zero ttl accepted")
	}
}
