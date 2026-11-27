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

func TestRun(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	// Its own schema: the api package's tests drop and rebuild `public` on this same database, and
	// `go test ./...` runs the two packages at the same time, so sharing it made both flaky.
	schema := "enroll_" + strings.ToLower(strings.NewReplacer("-", "", "_", "").Replace(time.Now().Format("150405.000000000")))
	schema = strings.NewReplacer(".", "").Replace(schema)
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
	for _, q := range []string{
		`INSERT INTO charities (id, name, root_did) VALUES ('charity_demo','Demo','did:key:z')`,
		`INSERT INTO staff (id, charity_id, display_name, role) VALUES ('stf_admin','charity_demo','Admin','admin')`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}

	var out bytes.Buffer
	if err := run(ctx, pool, &out, "charity_demo", "stf_admin", "https://charity.example.org", 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`https://charity\.example\.org/charity/enroll\?token=(pke_[A-Za-z0-9_-]{32})`).FindStringSubmatch(out.String())
	if m == nil {
		t.Fatalf("no link in output: %q", out.String())
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM staff_enrollments WHERE token_hash=$1 AND staff_id='stf_admin' AND created_by IS NULL AND used_at IS NULL
		AND expires_at BETWEEN now() + interval '119 minutes' AND now() + interval '121 minutes'`, enrollment.Hash(m[1])).Scan(&n); err != nil || n != 1 {
		t.Fatalf("enrollment row: %d %v", n, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM staff_auth_events WHERE kind='enrollment_created' AND staff_id='stf_admin' AND detail LIKE '%(operator)'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("audit event: %d %v", n, err)
	}
	if strings.Contains(out.String(), "token:") {
		t.Error("with -base-url the token is printed once, inside the link")
	}

	if err := run(ctx, pool, &out, "charity_demo", "stf_nobody", "", time.Hour); err == nil || !strings.Contains(err.Error(), "no staff member") {
		t.Errorf("unknown staff: %v", err)
	}
	if err := run(ctx, pool, &out, "charity_demo", "stf_admin", "", 0); err == nil {
		t.Error("zero ttl accepted")
	}
	if err := run(ctx, pool, &out, "other_charity", "stf_admin", "", time.Hour); err == nil {
		t.Error("an unknown charity was accepted")
	}
}
