// Command seed sets up a demo charity: staff, the emergency-rent rule (signed and published by the
// programme lead), agent delegations and test funds. It talks to a running api and log. Local
// development only: it uses the dev keys when GLASSBOX_DEV_KEYS=1.
package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"glassbox/lib"
	"glassbox/lib/secrets"
	"glassbox/services/api/migrations"
)

var (
	apiURL = lib.EnvOr("API_URL", "http://localhost:8080")
	// Set in main from the environment or, with GLASSBOX_SECRETS_PROVIDER=aws-secretsmanager,
	// from Secrets Manager (the seed runs once, so it does not need rotation).
	staffTk  string
	internal string
)

func main() {
	ctx := context.Background()
	res, err := secrets.NewResolver(ctx, os.Getenv, nil)
	check(err)
	st, err := res.Secret(ctx, "STAFF_TOKEN")
	check(err)
	in, err := res.Secret(ctx, "INTERNAL_TOKEN")
	check(err)
	dbSrc, err := res.DatabaseURL(ctx)
	check(err)
	staffTk, internal = st.Value(), in.Value()
	charityID := lib.EnvOr("CHARITY_ID", "charity_demo")
	charityKey := must(lib.SignerFromEnv(lib.RoleCharity))
	lead := must(lib.SignerFromEnv(lib.RoleProgLead))

	pool, err := pgxpool.New(ctx, dbSrc.Value())
	check(err)
	defer pool.Close()
	check(migrations.Apply(ctx, pool))

	tx, err := pool.Begin(ctx)
	check(err)
	exec := func(q string, a ...any) { _, err := tx.Exec(ctx, q, a...); check(err) }
	exec(`SELECT set_config('app.charity_id', $1, true)`, charityID)
	exec(`INSERT INTO charities (id, name, root_did) VALUES ($1,'Demo Relief Fund',$2) ON CONFLICT (id) DO NOTHING`, charityID, charityKey.DID)
	for _, s := range []struct{ id, name, role, did string }{
		{"stf_lead", "Programme Lead", "program_lead", lead.DID},
		{"stf_admin", "Charity Admin", "admin", ""},
		{"stf_reviewer", "Case Reviewer", "reviewer", ""},
	} {
		exec(`INSERT INTO staff (id, charity_id, display_name, role, signing_did) VALUES ($1,$2,$3,$4,NULLIF($5,'')) ON CONFLICT (id) DO NOTHING`, s.id, charityID, s.name, s.role, s.did)
	}
	check(tx.Commit(ctx))

	// The log must accept the lead's key before the lead signs a rule.
	lc := lib.NewLogClient(lib.EnvOr("LOG_URL", "http://localhost:8081"), internal)
	check(lc.RegisterSigner(ctx, lead.DID, []string{"rule.publish"}))

	// Draft and publish the rule, signed by the programme lead's own key.
	raw, err := os.ReadFile(filepath.Join(lib.EnvOr("SPECS_DIR", "../../specs"), "rules", "emergency-rent-v3.json"))
	check(err)
	var rule map[string]any
	check(json.Unmarshal(raw, &rule))
	rule["version"], rule["approved_by"], rule["effective_from"] = 1, lead.DID, "2026-01-01T00:00:00Z"
	rule["reason_texts"] = map[string]string{
		"income_too_high": "Monthly income is $300 or more, above this programme's limit.",
		"no_arrears":      "No rent arrears were reported, and this programme covers arrears only.",
		"eligible":        "Eligible. Income is under $300 a month with at least one month of arrears.",
	}
	var draft map[string]any
	if code := call("POST", "/v1/rules", map[string]string{"X-Staff-Id": "stf_lead"}, true, rule, &draft); code == 201 {
		rec := lib.NewRecord("rule.publish", charityKey.DID, "rule_emergency-rent", map[string]any{
			"rule_id": "emergency-rent", "version": 1, "source_hash": draft["source_hash"], "amount_expr": rule["amount"], "effective_from": rule["effective_from"]})
		check(rec.Sign(lead))
		if code := call("POST", "/v1/rules/"+draft["id"].(string)+"/publish", map[string]string{"X-Staff-Id": "stf_lead"}, true, rec, nil); code != 200 {
			log.Fatalf("publish failed: %d", code)
		}
		fmt.Println("published emergency-rent v1")
	} else {
		fmt.Println("rule already exists; leaving it")
	}

	// Delegations for the two demo agents. Tokens are written to secrets/ (git-ignored), once.
	out := map[string]any{}
	for name, d := range map[string]map[string]any{
		"payout": {"agent_did": lib.DevSigner("payout-agent").DID, "tools": []string{"treasury.pay"}, "per_tx_usd": 250, "per_period_usd": 5000, "period_secs": 604800},
		// Finding work and moving money are separate permissions: a money token carries cap checks that only a payment can satisfy.
		"payout_reader": {"agent_did": lib.DevSigner("payout-agent").DID, "tools": []string{"approval.pending"}},
		"intake":        {"agent_did": lib.DevSigner("intake-agent").DID, "tools": []string{"sms.send", "facts.save_draft"}},
		"support":       {"agent_did": lib.DevSigner("support-agent").DID, "tools": []string{"case.status", "sms.send"}},
	} {
		var res map[string]any
		if code := call("POST", "/v1/delegations", map[string]string{"X-Staff-Id": "stf_admin"}, true, d, &res); code != 201 {
			log.Fatalf("delegation %s: %d", name, code)
		}
		out[name] = res
	}
	var don map[string]any
	if code := call("POST", "/v1/donations", nil, false, map[string]any{"program": "emergency-rent", "amount": 500, "currency": "USD", "donor_ref": "seed"}, &don); code != 201 {
		log.Fatalf("donation: %d", code)
	}
	out["donation"] = don
	check(os.MkdirAll("secrets", 0o700))
	b, _ := json.MarshalIndent(out, "", "  ")
	check(os.WriteFile("secrets/seed.json", b, 0o600))
	if os.Getenv("GLASSBOX_DEV_KEYS") == "1" {
		// Dev only: lets you sign rule.publish records from the web rule builder.
		fmt.Printf("dev programme lead signing seed (base64): %s\n", base64.StdEncoding.EncodeToString(lead.Priv.Seed()))
	}
	fmt.Printf("seeded. tracking page: /track/%v\ntokens written to secrets/seed.json\n", don["tracking_token"])
	_ = pgx.ErrNoRows
}

func call(method, path string, hdr map[string]string, staff bool, body, out any) int {
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, apiURL+path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	if staff {
		req.Header.Set("Authorization", "Bearer "+staffTk)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	check(err)
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode/100 == 2 {
		check(json.Unmarshal(data, out))
	}
	return resp.StatusCode
}

func must[T any](v T, err error) T { check(err); return v }

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
