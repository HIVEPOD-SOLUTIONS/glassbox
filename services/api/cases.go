package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"glassbox/lib"
)

var (
	rolesRules  = []string{"program_lead", "admin"}
	rolesReview = []string{"reviewer", "program_lead", "admin"}
	rolesAdmin  = []string{"admin"}
	rolesAnyone = []string{}
)

// activeRule returns the newest published rule for a programme that has taken effect.
func (a *App) activeRule(ctx context.Context, tx pgx.Tx, ruleID string) (rowID string, c *compiled, err error) {
	rows, err := tx.Query(ctx, `SELECT id, body FROM rules WHERE charity_id=$1 AND rule_id=$2 AND status='published' ORDER BY version DESC`, a.charityID, ruleID)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var body []byte
		if err := rows.Scan(&id, &body); err != nil {
			return "", nil, err
		}
		pc, err := ParseRule(body)
		if err != nil {
			return "", nil, err
		}
		if t, _ := time.Parse(time.RFC3339, pc.def.EffectiveFrom); !t.After(time.Now()) {
			return id, pc, nil
		}
	}
	return "", nil, fail(http.StatusUnprocessableEntity, "no published rule for programme %q", ruleID)
}

// ---- rules ----

func (a *App) createRule(w http.ResponseWriter, r *http.Request, s Staff) error {
	var raw json.RawMessage
	if !lib.ReadJSON(w, r, &raw) {
		return nil
	}
	c, err := ParseRule(raw)
	if err != nil {
		return fail(http.StatusUnprocessableEntity, "%v", err)
	}
	if _, err := a.factsSchema(c.def.FactsSchema); err != nil {
		return fail(http.StatusUnprocessableEntity, "%v", err)
	}
	canon, _ := lib.JCSRaw(raw)
	id := lib.NewID("rule")
	err = a.tx(r.Context(), func(tx pgx.Tx) error {
		var max int
		if err := tx.QueryRow(r.Context(), `SELECT COALESCE(MAX(version),0) FROM rules WHERE charity_id=$1 AND rule_id=$2`, a.charityID, c.def.RuleID).Scan(&max); err != nil {
			return err
		}
		if c.def.Version <= max {
			return fail(http.StatusConflict, "version %d already exists; the next version is %d", c.def.Version, max+1)
		}
		_, err := tx.Exec(r.Context(), `INSERT INTO rules (id, charity_id, rule_id, version, body, status) VALUES ($1,$2,$3,$4,$5,'draft')`,
			id, a.charityID, c.def.RuleID, c.def.Version, json.RawMessage(canon))
		return err
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusCreated, map[string]any{"id": id, "rule_id": c.def.RuleID, "version": c.def.Version, "status": "draft", "source_hash": lib.SHA256Hex(canon)})
	return nil
}

// publishRule takes the rule.publish record the named approver signed with their own key.
func (a *App) publishRule(w http.ResponseWriter, r *http.Request, s Staff) error {
	var rec lib.Record
	if !lib.ReadJSON(w, r, &rec) {
		return nil
	}
	id := r.PathValue("id")
	var out map[string]any
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var body []byte
		var status string
		if err := tx.QueryRow(r.Context(), `SELECT body, status FROM rules WHERE id=$1 FOR UPDATE`, id).Scan(&body, &status); err != nil {
			return err
		}
		if status != "draft" {
			return fail(http.StatusConflict, "rule is %s, not draft", status)
		}
		c, err := ParseRule(body)
		if err != nil {
			return err
		}
		canon, _ := lib.JCSRaw(body)
		b := rec.Body
		switch {
		case s.SigningDID == "":
			return fail(http.StatusForbidden, "staff member has no signing key")
		case rec.Type != "rule.publish" || rec.Charity != a.charityDID:
			return fail(http.StatusBadRequest, "record must be a rule.publish for this charity")
		case rec.Signer != s.SigningDID:
			return fail(http.StatusForbidden, "record must be signed by the approving staff member's own key")
		case rec.Subject != "rule_"+c.def.RuleID:
			return fail(http.StatusBadRequest, "subject must be rule_%s", c.def.RuleID)
		case b["rule_id"] != c.def.RuleID || b["version"] != float64(c.def.Version) ||
			b["source_hash"] != lib.SHA256Hex(canon) || b["effective_from"] != c.def.EffectiveFrom || b["amount_expr"] != c.def.Amount:
			return fail(http.StatusBadRequest, "record body does not match the draft rule (rule_id, version, source_hash, amount_expr, effective_from)")
		}
		if err := rec.Validate(); err != nil {
			return fail(http.StatusBadRequest, "%v", err)
		}
		if err := rec.VerifySignature(); err != nil {
			return fail(http.StatusBadRequest, "signature: %v", err)
		}
		res, err := a.ledger.Append(r.Context(), rec)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `UPDATE rules SET status='retired' WHERE charity_id=$1 AND rule_id=$2 AND status='published'`, a.charityID, c.def.RuleID); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `UPDATE rules SET status='published', approved_by=$2, sig=$3, log_index=$4 WHERE id=$1`, id, s.ID, rec.Sig, int64(res.Index)); err != nil {
			return err
		}
		out = map[string]any{"id": id, "status": "published", "log_index": res.Index, "leaf_hash": res.LeafHash}
		return nil
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (a *App) listRules(w http.ResponseWriter, r *http.Request) error {
	var out []map[string]any
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		rows, err := tx.Query(r.Context(), `SELECT r.id, r.rule_id, r.version, r.body, r.status, COALESCE(s.display_name,''), COALESCE(r.sig,''), r.log_index
			FROM rules r LEFT JOIN staff s ON s.id = r.approved_by
			WHERE r.status IN ('published','retired') ORDER BY r.rule_id, r.version DESC`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, ruleID, status, approver, sig string
			var version int
			var body []byte
			var idx *int64
			if err := rows.Scan(&id, &ruleID, &version, &body, &status, &approver, &sig, &idx); err != nil {
				return err
			}
			out = append(out, map[string]any{"id": id, "rule_id": ruleID, "version": version, "status": status, "approved_by": approver,
				"sig": sig, "log_index": idx, "rule": json.RawMessage(body), "source_hash": lib.SHA256Hex(mustJCS(body))})
		}
		return rows.Err()
	})
	if out == nil {
		out = []map[string]any{}
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return err
}

func mustJCS(raw []byte) []byte { c, _ := lib.JCSRaw(raw); return c }

func (a *App) listDrafts(w http.ResponseWriter, r *http.Request, _ Staff) error {
	out := []map[string]any{}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		rows, err := tx.Query(r.Context(), `SELECT id, rule_id, version, body FROM rules WHERE status='draft' ORDER BY rule_id, version`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, ruleID string
			var version int
			var body []byte
			if err := rows.Scan(&id, &ruleID, &version, &body); err != nil {
				return err
			}
			out = append(out, map[string]any{"id": id, "rule_id": ruleID, "version": version, "status": "draft", "rule": json.RawMessage(body)})
		}
		return rows.Err()
	})
	lib.WriteJSON(w, http.StatusOK, out)
	return err
}

// ---- applications ----

func (a *App) createApplication(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Program string         `json:"program"`
		Channel string         `json:"channel"`
		Phone   string         `json:"phone"`
		Name    string         `json:"name"`
		Facts   map[string]any `json:"facts"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	if in.Channel == "" {
		in.Channel = "web"
	}
	if in.Channel != "web" && in.Channel != "sms" {
		return fail(http.StatusBadRequest, "channel must be web or sms")
	}
	rcpID, appID, token := lib.NewID("rcp"), lib.NewID("case"), newToken("acc_")
	salt := make([]byte, 32)
	_, _ = rand.Read(salt)
	status := "open"
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		_, rule, err := a.activeRule(r.Context(), tx, in.Program)
		if err != nil {
			return err
		}
		var facts []byte
		if in.Facts != nil {
			schema, err := a.factsSchema(rule.def.FactsSchema)
			if err != nil {
				return err
			}
			if err := ValidateFacts(schema, in.Facts); err != nil {
				return fail(http.StatusUnprocessableEntity, "%v", err)
			}
			facts, _ = json.Marshal(in.Facts)
			status = "facts_pending"
		}
		if _, err := tx.Exec(r.Context(), `INSERT INTO recipients (id, charity_id, phone_enc, name_enc, salt_enc) VALUES ($1,$2,$3,$4,$5)`,
			rcpID, a.charityID, a.vault.Seal([]byte(in.Phone), rcpID), a.vault.Seal([]byte(in.Name), rcpID), a.vault.Seal(salt, rcpID)); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `INSERT INTO applications (id, charity_id, recipient_id, channel, status, program, access_token_hash) VALUES ($1,$2,$3,$4,$5,$6,$7)`,
			appID, a.charityID, rcpID, in.Channel, status, in.Program, hashToken(token)); err != nil {
			return err
		}
		if facts != nil {
			_, err = tx.Exec(r.Context(), `INSERT INTO facts (application_id, charity_id, schema_id, data) VALUES ($1,$2,$3,$4)`, appID, a.charityID, rule.def.FactsSchema, facts)
		}
		return err
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusCreated, map[string]any{"id": appID, "access_token": token, "status": status})
	return nil
}

// saveDraftFacts is the intake agent's tool: structured output goes in unconfirmed.
func (a *App) saveDraftFacts(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Facts   map[string]any `json:"facts"`
		Receipt string         `json:"extracted_by_receipt"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	appID := r.PathValue("id")
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var program, status string
		if err := tx.QueryRow(r.Context(), `SELECT program, status FROM applications WHERE id=$1 FOR UPDATE`, appID).Scan(&program, &status); err != nil {
			return err
		}
		if status != "open" && status != "facts_pending" {
			return fail(http.StatusConflict, "application is %s", status)
		}
		_, rule, err := a.activeRule(r.Context(), tx, program)
		if err != nil {
			return err
		}
		schema, err := a.factsSchema(rule.def.FactsSchema)
		if err != nil {
			return err
		}
		if err := ValidateFacts(schema, in.Facts); err != nil {
			return fail(http.StatusUnprocessableEntity, "%v", err)
		}
		data, _ := json.Marshal(in.Facts)
		if _, err := tx.Exec(r.Context(), `INSERT INTO facts (application_id, charity_id, schema_id, data, extracted_by_receipt)
			VALUES ($1,$2,$3,$4,NULLIF($5,'')) ON CONFLICT (application_id) DO UPDATE
			SET data=EXCLUDED.data, extracted_by_receipt=EXCLUDED.extracted_by_receipt, confirmed_at=NULL, facts_hash=NULL`,
			appID, a.charityID, rule.def.FactsSchema, data, in.Receipt); err != nil {
			return err
		}
		_, err = tx.Exec(r.Context(), `UPDATE applications SET status='facts_pending' WHERE id=$1`, appID)
		return err
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]string{"status": "facts_pending"})
	return nil
}

// confirmFacts: the applicant confirms or corrects the facts. Only confirmed facts reach a rule.
func (a *App) confirmFacts(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Facts map[string]any `json:"facts"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	appID := r.PathValue("id")
	var hash string
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		if err := a.applicantOwns(r, tx, appID); err != nil {
			return err
		}
		var program, status string
		if err := tx.QueryRow(r.Context(), `SELECT program, status FROM applications WHERE id=$1 FOR UPDATE`, appID).Scan(&program, &status); err != nil {
			return err
		}
		if status == "decided" || status == "paid" || status == "appeal" {
			return fail(http.StatusConflict, "application is already %s", status)
		}
		_, rule, err := a.activeRule(r.Context(), tx, program)
		if err != nil {
			return err
		}
		schema, err := a.factsSchema(rule.def.FactsSchema)
		if err != nil {
			return err
		}
		facts := in.Facts
		if facts == nil { // confirm the draft as it stands
			var data []byte
			if err := tx.QueryRow(r.Context(), `SELECT data FROM facts WHERE application_id=$1`, appID).Scan(&data); errors.Is(err, pgx.ErrNoRows) {
				return fail(http.StatusUnprocessableEntity, "no facts to confirm: send them in the request")
			} else if err != nil {
				return err
			}
			_ = json.Unmarshal(data, &facts)
		}
		if err := ValidateFacts(schema, facts); err != nil {
			return fail(http.StatusUnprocessableEntity, "%v", err)
		}
		canon, _ := lib.JCS(facts)
		hash = lib.SHA256Hex(canon)
		data, _ := json.Marshal(facts)
		if _, err := tx.Exec(r.Context(), `INSERT INTO facts (application_id, charity_id, schema_id, data, confirmed_at, facts_hash)
			VALUES ($1,$2,$3,$4,now(),$5) ON CONFLICT (application_id) DO UPDATE SET data=EXCLUDED.data, confirmed_at=now(), facts_hash=EXCLUDED.facts_hash`,
			appID, a.charityID, rule.def.FactsSchema, data, hash); err != nil {
			return err
		}
		_, err = tx.Exec(r.Context(), `UPDATE applications SET status='confirmed' WHERE id=$1`, appID)
		return err
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]string{"status": "confirmed", "facts_hash": hash})
	return nil
}

// verifyIdentity is the staff step that lets a payout proceed (recipient_verified in the token).
func (a *App) verifyIdentity(w http.ResponseWriter, r *http.Request, s Staff) error {
	appID := r.PathValue("id")
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		tag, err := tx.Exec(r.Context(), `UPDATE recipients SET identity_status='verified' WHERE id=(SELECT recipient_id FROM applications WHERE id=$1)`, appID)
		if err == nil && tag.RowsAffected() == 0 {
			return pgx.ErrNoRows
		}
		return err
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]string{"identity_status": "verified"})
	return nil
}

type decisionRow struct {
	ID, AppID, RuleVersionID, Outcome, ReasonCode, ReasonText string
	Amount                                                    float64
	NeedsHuman                                                bool
	LogIndex                                                  *int64
	LeafHash                                                  string
	ReviewedBy                                                string
}

const decisionCols = `id, application_id, rule_version_id, outcome, COALESCE(amount,0)::float8, COALESCE(reason_code,''), COALESCE(reason_text,''), needs_human, log_index, COALESCE(leaf_hash,''), COALESCE(reviewed_by,'')`

func scanDecision(row pgx.Row) (decisionRow, error) {
	var d decisionRow
	err := row.Scan(&d.ID, &d.AppID, &d.RuleVersionID, &d.Outcome, &d.Amount, &d.ReasonCode, &d.ReasonText, &d.NeedsHuman, &d.LogIndex, &d.LeafHash, &d.ReviewedBy)
	return d, err
}

func (d decisionRow) view() map[string]any {
	m := map[string]any{"id": d.ID, "case_id": d.AppID, "outcome": d.Outcome, "amount": d.Amount, "reason_code": d.ReasonCode,
		"reason_text": d.ReasonText, "needs_human": d.NeedsHuman && d.ReviewedBy == "", "log_index": d.LogIndex}
	return m
}

// evaluate runs the current published rule on confirmed facts. Idempotent: a second call returns
// the existing decision.
func (a *App) evaluate(w http.ResponseWriter, r *http.Request) error {
	appID := r.PathValue("id")
	var d decisionRow
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		if !a.isInternalOrStaff(r) {
			if err := a.applicantOwns(r, tx, appID); err != nil {
				return err
			}
		}
		var program, status string
		if err := tx.QueryRow(r.Context(), `SELECT program, status FROM applications WHERE id=$1 FOR UPDATE`, appID).Scan(&program, &status); err != nil {
			return err
		}
		if existing, err := scanDecision(tx.QueryRow(r.Context(), `SELECT `+decisionCols+` FROM decisions WHERE application_id=$1 FOR UPDATE`, appID)); err == nil {
			d = existing
			return a.completeDecision(r.Context(), tx, &d, "case.decision", nil)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if status != "confirmed" {
			return fail(http.StatusConflict, "facts must be confirmed before evaluation (status is %s)", status)
		}
		ruleRow, rule, err := a.activeRule(r.Context(), tx, program)
		if err != nil {
			return err
		}
		var data []byte
		if err := tx.QueryRow(r.Context(), `SELECT data FROM facts WHERE application_id=$1 AND confirmed_at IS NOT NULL`, appID).Scan(&data); err != nil {
			return err
		}
		var facts map[string]any
		if err := json.Unmarshal(data, &facts); err != nil {
			return err
		}
		out, err := rule.Evaluate(facts)
		if err != nil {
			return err
		}
		d = decisionRow{ID: lib.NewID("dec"), AppID: appID, RuleVersionID: ruleRow, Outcome: out.Outcome, Amount: out.Amount,
			ReasonCode: out.ReasonCode, ReasonText: out.ReasonText, NeedsHuman: out.NeedsHuman}
		if _, err := tx.Exec(r.Context(), `INSERT INTO decisions (id, charity_id, application_id, rule_version_id, outcome, amount, reason_code, reason_text, needs_human)
			VALUES ($1,$2,$3,$4,$5,NULLIF($6,0),$7,$8,$9)`, d.ID, a.charityID, appID, ruleRow, d.Outcome, d.Amount, d.ReasonCode, d.ReasonText, d.NeedsHuman); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `UPDATE applications SET status='decided' WHERE id=$1`, appID); err != nil {
			return err
		}
		extra := map[string]any{"rule": out.RuleVersion, "rule_id": rule.def.RuleID, "rule_version": rule.def.Version, "facts_hash": out.FactsHash}
		return a.completeDecision(r.Context(), tx, &d, "case.decision", extra)
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, d.view())
	return nil
}

func (a *App) isInternalOrStaff(r *http.Request) bool {
	tok, _ := cutBearer(r.Header.Get("Authorization"))
	if tok == "" {
		return false
	}
	return (a.internalTk != "" && tok == a.internalTk)
}

func cutBearer(h string) (string, bool) {
	const p = "Bearer "
	if len(h) > len(p) && h[:len(p)] == p {
		return h[len(p):], true
	}
	return "", false
}

// completeDecision makes the decision's current state public and, where allowed, payable:
// it appends the log record if that has not happened, then issues a payout approval for an
// approved decision that needs no (or already has) human review. Safe to call repeatedly.
func (a *App) completeDecision(ctx context.Context, tx pgx.Tx, d *decisionRow, typ string, extra map[string]any) error {
	if d.LogIndex == nil {
		merged := map[string]any{}
		var data []byte
		if err := tx.QueryRow(ctx, `SELECT body FROM rules WHERE id=$1`, d.RuleVersionID).Scan(&data); err != nil {
			return err
		}
		if c, err := ParseRule(data); err == nil {
			merged["rule"] = c.def.RuleID + "@" + itoa(c.def.Version)
			merged["rule_id"], merged["rule_version"] = c.def.RuleID, c.def.Version
		}
		var fh *string
		_ = tx.QueryRow(ctx, `SELECT facts_hash FROM facts WHERE application_id=$1`, d.AppID).Scan(&fh)
		if fh != nil {
			merged["facts_hash"] = *fh
		}
		for k, v := range extra {
			merged[k] = v
		}
		extra = merged
		body := map[string]any{"case_id": d.AppID, "outcome": d.Outcome, "reason_code": d.ReasonCode, "needs_human": d.NeedsHuman && d.ReviewedBy == ""}
		if d.Amount > 0 {
			body["amount"] = d.Amount
		}
		for k, v := range extra {
			body[k] = v
		}
		prev := ""
		if d.LeafHash != "" {
			prev = d.LeafHash
		}
		idx, leaf, err := a.record(ctx, a.rulesKey, typ, d.AppID, body, prev)
		if err != nil {
			return err
		}
		i := int64(idx)
		d.LogIndex, d.LeafHash = &i, leaf
		if _, err := tx.Exec(ctx, `UPDATE decisions SET log_index=$2, leaf_hash=$3 WHERE id=$1`, d.ID, i, leaf); err != nil {
			return err
		}
	}
	if d.Outcome == "approved" && (!d.NeedsHuman || d.ReviewedBy != "") {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM approvals WHERE decision_id=$1`, d.ID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return a.issueApproval(ctx, tx, *d)
		}
	}
	return nil
}

func itoa(i int) string { return strconv.Itoa(i) }

// commitment is SHA-256(salt || recipient_internal_id || case_id) (spec 5.2).
func (a *App) commitment(ctx context.Context, tx pgx.Tx, appID string) (string, error) {
	var rcpID string
	var saltEnc []byte
	if err := tx.QueryRow(ctx, `SELECT r.id, r.salt_enc FROM applications ap JOIN recipients r ON r.id=ap.recipient_id WHERE ap.id=$1`, appID).Scan(&rcpID, &saltEnc); err != nil {
		return "", err
	}
	salt, err := a.vault.Open(saltEnc, rcpID)
	if err != nil {
		return "", err
	}
	return lib.SHA256Hex(append(append(append([]byte{}, salt...), rcpID...), appID...)), nil
}

type Approval = lib.Approval

func (a *App) issueApproval(ctx context.Context, tx pgx.Tx, d decisionRow) error {
	com, err := a.commitment(ctx, tx, d.AppID)
	if err != nil {
		return err
	}
	ap := Approval{CaseID: d.AppID, AmountUSD: d.Amount, RecipientCommitment: com, DecisionLeaf: d.LeafHash,
		Expires: time.Now().Add(a.approvalTT).UTC().Format(time.RFC3339)}
	if err := ap.Sign(a.rulesKey); err != nil {
		return err
	}
	payload, _ := json.Marshal(ap)
	exp, _ := time.Parse(time.RFC3339, ap.Expires)
	_, err = tx.Exec(ctx, `INSERT INTO approvals (id, charity_id, decision_id, payload, sig, expires_at) VALUES ($1,$2,$3,$4,$5,$6)`,
		lib.NewID("apr"), a.charityID, d.ID, payload, ap.Sig, exp)
	return err
}

// reviewDecision: a named staff member approves or declines a payout above the review threshold.
func (a *App) reviewDecision(w http.ResponseWriter, r *http.Request, s Staff) error {
	var in struct {
		Approve bool   `json:"approve"`
		Note    string `json:"note"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	var d decisionRow
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var err error
		if d, err = scanDecision(tx.QueryRow(r.Context(), `SELECT `+decisionCols+` FROM decisions WHERE id=$1 FOR UPDATE`, r.PathValue("id"))); err != nil {
			return err
		}
		if d.Outcome != "approved" || !d.NeedsHuman || d.ReviewedBy != "" {
			return fail(http.StatusConflict, "decision is not waiting for human review")
		}
		d.ReviewedBy = s.ID
		extra := map[string]any{"human_review": map[string]any{"reviewer_role": s.Role, "reviewer": s.ID, "approved": in.Approve}}
		if !in.Approve {
			d.Outcome, d.ReasonCode, d.ReasonText = "denied", "human_review_declined", "A staff member reviewed this case and declined the payment."
			d.Amount = 0
		}
		if _, err := tx.Exec(r.Context(), `UPDATE decisions SET outcome=$2, reason_code=$3, reason_text=$4, amount=NULLIF($5,0), reviewed_by=$6, reviewed_at=now(), log_index=NULL WHERE id=$1`,
			d.ID, d.Outcome, d.ReasonCode, d.ReasonText, d.Amount, s.ID); err != nil {
			return err
		}
		d.LogIndex = nil
		if !in.Approve {
			// amount was zeroed for the record; keep the requested amount out of the log
			d.NeedsHuman = false
		}
		return a.completeDecision(r.Context(), tx, &d, "case.decision", extra)
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, d.view())
	return nil
}

func (a *App) reviewQueue(w http.ResponseWriter, r *http.Request, _ Staff) error {
	out := []map[string]any{}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		rows, err := tx.Query(r.Context(), `SELECT id, application_id, amount::float8, decided_at FROM decisions
			WHERE outcome='approved' AND needs_human AND reviewed_by IS NULL ORDER BY decided_at`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, app string
			var amt float64
			var at time.Time
			if err := rows.Scan(&id, &app, &amt, &at); err != nil {
				return err
			}
			out = append(out, map[string]any{"decision_id": id, "case_id": app, "amount": amt, "opened": at.UTC().Format(time.RFC3339)})
		}
		return rows.Err()
	})
	lib.WriteJSON(w, http.StatusOK, out)
	return err
}

func (a *App) listCases(w http.ResponseWriter, r *http.Request, _ Staff) error {
	out := []map[string]any{}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		rows, err := tx.Query(r.Context(), `SELECT ap.id, ap.program, ap.channel, ap.status, ap.created_at, r.identity_status,
			COALESCE(d.outcome,''), COALESCE(d.amount,0)::float8, COALESCE(d.reason_code,'')
			FROM applications ap JOIN recipients r ON r.id=ap.recipient_id LEFT JOIN decisions d ON d.application_id=ap.id
			ORDER BY ap.created_at DESC LIMIT 200`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, program, channel, status, ident, outcome, reason string
			var at time.Time
			var amt float64
			if err := rows.Scan(&id, &program, &channel, &status, &at, &ident, &outcome, &amt, &reason); err != nil {
				return err
			}
			out = append(out, map[string]any{"case_id": id, "program": program, "channel": channel, "status": status, "created_at": at.UTC().Format(time.RFC3339),
				"identity_status": ident, "outcome": outcome, "amount": amt, "reason_code": reason})
		}
		return rows.Err()
	})
	lib.WriteJSON(w, http.StatusOK, out)
	return err
}

// getApplication is the applicant's own view: status, facts and the decision in plain language.
func (a *App) getApplication(w http.ResponseWriter, r *http.Request) error {
	appID := r.PathValue("id")
	out := map[string]any{"id": appID}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		if err := a.applicantOwns(r, tx, appID); err != nil {
			return err
		}
		var program, status string
		if err := tx.QueryRow(r.Context(), `SELECT program, status FROM applications WHERE id=$1`, appID).Scan(&program, &status); err != nil {
			return err
		}
		out["program"], out["status"] = program, status
		var data []byte
		var confirmed *time.Time
		if err := tx.QueryRow(r.Context(), `SELECT data, confirmed_at FROM facts WHERE application_id=$1`, appID).Scan(&data, &confirmed); err == nil {
			out["facts"], out["facts_confirmed"] = json.RawMessage(data), confirmed != nil
		}
		if d, err := scanDecision(tx.QueryRow(r.Context(), `SELECT `+decisionCols+` FROM decisions WHERE application_id=$1`, appID)); err == nil {
			out["decision"] = d.view()
		}
		var tx_ref *string
		if err := tx.QueryRow(r.Context(), `SELECT tx_ref FROM payouts WHERE decision_id=(SELECT id FROM decisions WHERE application_id=$1) AND status='sent'`, appID).Scan(&tx_ref); err == nil {
			out["payout"] = map[string]any{"status": "sent", "tx_ref": tx_ref}
		}
		return nil
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

// ---- appeals ----

func (a *App) openAppeal(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Reason string `json:"reason"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	appID := r.PathValue("id")
	id := lib.NewID("apl")
	var idx uint64
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		if err := a.applicantOwns(r, tx, appID); err != nil {
			return err
		}
		var status string
		if err := tx.QueryRow(r.Context(), `SELECT status FROM applications WHERE id=$1 FOR UPDATE`, appID).Scan(&status); err != nil {
			return err
		}
		d, err := scanDecision(tx.QueryRow(r.Context(), `SELECT `+decisionCols+` FROM decisions WHERE application_id=$1`, appID))
		if err != nil || status != "decided" || d.Outcome != "denied" {
			return fail(http.StatusConflict, "only a declined decision can be appealed")
		}
		if _, err := tx.Exec(r.Context(), `INSERT INTO appeals (id, charity_id, application_id, reason_text) VALUES ($1,$2,$3,$4)`, id, a.charityID, appID, in.Reason); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `UPDATE applications SET status='appeal' WHERE id=$1`, appID); err != nil {
			return err
		}
		idx, _, err = a.record(r.Context(), a.apiKey, "appeal.opened", appID, map[string]any{"case_id": appID, "appeal_id": id, "reason_code": d.ReasonCode}, "")
		if err != nil {
			return err
		}
		_, err = tx.Exec(r.Context(), `UPDATE appeals SET log_index=$2 WHERE id=$1`, id, int64(idx))
		return err
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusCreated, map[string]any{"id": id, "status": "open", "log_index": idx})
	return nil
}

func (a *App) listAppeals(w http.ResponseWriter, r *http.Request, _ Staff) error {
	out := []map[string]any{}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		rows, err := tx.Query(r.Context(), `SELECT a.id, a.application_id, a.status, a.opened_at, COALESCE(a.reason_text,''), COALESCE(a.outcome,''), COALESCE(d.reason_code,'')
			FROM appeals a LEFT JOIN decisions d ON d.application_id=a.application_id ORDER BY a.opened_at DESC`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, app, status, reason, outcome, code string
			var at time.Time
			if err := rows.Scan(&id, &app, &status, &at, &reason, &outcome, &code); err != nil {
				return err
			}
			out = append(out, map[string]any{"id": id, "case_id": app, "status": status, "opened_at": at.UTC().Format(time.RFC3339), "reason": reason, "outcome": outcome, "decision_reason_code": code})
		}
		return rows.Err()
	})
	lib.WriteJSON(w, http.StatusOK, out)
	return err
}

// resolveAppeal: a named reviewer upholds the decision or overturns it with an amount. An overturn
// becomes a normal approved decision, so it still needs an approval and the same payout checks.
func (a *App) resolveAppeal(w http.ResponseWriter, r *http.Request, s Staff) error {
	var in struct {
		Outcome   string  `json:"outcome"` // upheld | overturned
		Reason    string  `json:"reason"`
		AmountUSD float64 `json:"amount_usd"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	if in.Outcome != "upheld" && in.Outcome != "overturned" {
		return fail(http.StatusBadRequest, "outcome must be upheld or overturned")
	}
	if in.Outcome == "overturned" && in.AmountUSD <= 0 {
		return fail(http.StatusBadRequest, "amount_usd is required to overturn")
	}
	var idx uint64
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var appID, status string
		if err := tx.QueryRow(r.Context(), `SELECT application_id, status FROM appeals WHERE id=$1 FOR UPDATE`, r.PathValue("id")).Scan(&appID, &status); err != nil {
			return err
		}
		if status != "open" {
			return fail(http.StatusConflict, "appeal is already resolved")
		}
		d, err := scanDecision(tx.QueryRow(r.Context(), `SELECT `+decisionCols+` FROM decisions WHERE application_id=$1 FOR UPDATE`, appID))
		if err != nil {
			return err
		}
		body := map[string]any{"case_id": appID, "appeal_id": r.PathValue("id"), "reviewer_role": s.Role, "reviewer": s.ID, "outcome": in.Outcome, "reason_code": d.ReasonCode}
		if in.Outcome == "overturned" {
			body["amount"] = in.AmountUSD
		}
		var leaf string
		idx, leaf, err = a.record(r.Context(), a.apiKey, "appeal.resolved", appID, body, d.LeafHash)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `UPDATE appeals SET status='resolved', outcome=$2, reviewer_id=$3, resolved_log_index=$4 WHERE id=$1`, r.PathValue("id"), in.Outcome, s.ID, int64(idx)); err != nil {
			return err
		}
		if in.Outcome == "upheld" {
			_, err = tx.Exec(r.Context(), `UPDATE applications SET status='decided' WHERE id=$1`, appID)
			return err
		}
		i := int64(idx)
		d.Outcome, d.Amount, d.ReasonCode, d.NeedsHuman, d.ReviewedBy, d.LogIndex, d.LeafHash = "approved", in.AmountUSD, "appeal_overturned", false, s.ID, &i, leaf
		if _, err := tx.Exec(r.Context(), `UPDATE decisions SET outcome='approved', amount=$2, reason_code='appeal_overturned', reason_text=$3, needs_human=false, reviewed_by=$4, reviewed_at=now(), log_index=$5, leaf_hash=$6 WHERE id=$1`,
			d.ID, d.Amount, "The decision was overturned on appeal by "+s.Name+".", s.ID, i, leaf); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `UPDATE applications SET status='decided' WHERE id=$1`, appID); err != nil {
			return err
		}
		return a.completeDecision(r.Context(), tx, &d, "case.decision", nil)
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]any{"status": "resolved", "log_index": idx})
	return nil
}

// me reports who the staff credentials belong to; the web app uses it to sign people in.
func (a *App) me(w http.ResponseWriter, _ *http.Request, s Staff) error {
	lib.WriteJSON(w, http.StatusOK, s)
	return nil
}
