package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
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

// retireSuperseded retires the published versions that the newest in-effect version replaces.
func (a *App) retireSuperseded(ctx context.Context, tx pgx.Tx, ruleID string) error {
	_, inEffect, err := a.activeRule(ctx, tx, ruleID)
	if err != nil {
		return nil // nothing is in effect yet, so nothing is superseded
	}
	_, err = tx.Exec(ctx, `UPDATE rules SET status='retired' WHERE charity_id=$1 AND rule_id=$2 AND status='published' AND version < $3`,
		a.charityID, ruleID, inEffect.def.Version)
	return err
}

// ---- rules ----

func (a *App) createRule(w http.ResponseWriter, r *http.Request, s Staff) error {
	// Who drafted it is recorded so a different person must publish it, which only means something if the name is real.
	if err := a.requireSessionStaff(s); err != nil {
		return err
	}
	var raw json.RawMessage
	if !lib.ReadJSON(w, r, &raw) {
		return nil
	}
	c, err := ParseRule(raw)
	if err != nil {
		return fail(http.StatusUnprocessableEntity, "%v", err)
	}
	if c.def.MaxAward <= 0 {
		return fail(http.StatusUnprocessableEntity, "max_award_usd is required: the most this rule may award to one case (an appeal may not overturn a decision above it either)")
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
		_, err := tx.Exec(r.Context(), `INSERT INTO rules (id, charity_id, rule_id, version, body, status, created_by) VALUES ($1,$2,$3,$4,$5,'draft',$6)`,
			id, a.charityID, c.def.RuleID, c.def.Version, json.RawMessage(canon), s.ID)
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
	if err := a.requireSessionStaff(s); err != nil {
		return err
	}
	var rec lib.Record
	if !lib.ReadJSON(w, r, &rec) {
		return nil
	}
	id := r.PathValue("id")
	var out map[string]any
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var body []byte
		var status, createdBy string
		if err := tx.QueryRow(r.Context(), `SELECT body, status, COALESCE(created_by,'') FROM rules WHERE id=$1 FOR UPDATE`, id).Scan(&body, &status, &createdBy); err != nil {
			return err
		}
		if status != "draft" {
			return fail(http.StatusConflict, "rule is %s, not draft", status)
		}
		// The rule decides how much every case is paid, so the person who drafted it cannot be the one who publishes it
		// (a draft from before this was recorded has no author and is not held to it). Development may do both.
		if createdBy != "" && createdBy == s.ID && !a.dev {
			return fail(http.StatusForbidden, "a rule must be published by a different person than the one who drafted it")
		}
		c, err := ParseRule(body)
		if err != nil {
			return err
		}
		canon, _ := lib.JCSRaw(body)
		b := rec.Body
		// The approver signs with a passkey of their own, or with the Ed25519 key recorded for them.
		keys, err := signingKeysOf(r.Context(), tx, s.ID)
		if err != nil {
			return err
		}
		viaPasskey := false
		for _, k := range keys {
			viaPasskey = viaPasskey || k.DID == rec.Signer
		}
		switch {
		case s.SigningDID == "" && len(keys) == 0:
			return fail(http.StatusForbidden, "staff member has no signing key: add a passkey, or have an admin record an Ed25519 key for them")
		case rec.Type != "rule.publish" || rec.Charity != a.charityDID:
			return fail(http.StatusBadRequest, "record must be a rule.publish for this charity")
		case !viaPasskey && (s.SigningDID == "" || rec.Signer != s.SigningDID):
			return fail(http.StatusForbidden, "record must be signed by the approving staff member's own key")
		case viaPasskey != strings.HasPrefix(rec.Sig, lib.WebAuthnSigPrefix):
			return fail(http.StatusBadRequest, "a passkey's key signs with a passkey, an Ed25519 key with its seed")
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
		if viaPasskey {
			// The log only takes records from signers it was told about. Staff passkeys are not in its list until they publish.
			if err := a.ledger.RegisterSigner(r.Context(), rec.Signer, []string{"rule.publish"}); err != nil {
				return err
			}
		}
		res, err := a.ledger.Append(r.Context(), rec)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `UPDATE rules SET status='published', approved_by=$2, sig=$3, log_index=$4 WHERE id=$1`, id, s.ID, rec.Sig, int64(res.Index)); err != nil {
			return err
		}
		// A version is retired only when a newer one is already in effect. A rule published for a
		// future date leaves the current one in force until then, so nothing stops in between.
		if err := a.retireSuperseded(r.Context(), tx, c.def.RuleID); err != nil {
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
		// The newest published version that has taken effect is the one deciding today; a published
		// version dated later is scheduled and changes nothing yet.
		effective := map[string]int{}
		var starts []time.Time
		for rows.Next() {
			var id, ruleID, status, approver, sig string
			var version int
			var body []byte
			var idx *int64
			if err := rows.Scan(&id, &ruleID, &version, &body, &status, &approver, &sig, &idx); err != nil {
				return err
			}
			start := time.Time{}
			if pc, err := ParseRule(body); err == nil {
				start, _ = time.Parse(time.RFC3339, pc.def.EffectiveFrom)
			}
			if status == "published" && !start.After(time.Now()) && version > effective[ruleID] {
				effective[ruleID] = version
			}
			starts = append(starts, start)
			out = append(out, map[string]any{"id": id, "rule_id": ruleID, "version": version, "status": status, "approved_by": approver,
				"sig": sig, "log_index": idx, "rule": json.RawMessage(body), "source_hash": lib.SHA256Hex(mustJCS(body))})
		}
		for i, o := range out {
			published := o["status"] == "published"
			o["in_effect"] = published && o["version"] == effective[o["rule_id"].(string)]
			o["scheduled"] = published && starts[i].After(time.Now())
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
		// source_hash and the author are what a second person needs to review and publish someone else's draft.
		rows, err := tx.Query(r.Context(), `SELECT r.id, r.rule_id, r.version, r.body, COALESCE(r.created_by,''), COALESCE(s.display_name,'')
			FROM rules r LEFT JOIN staff s ON s.id = r.created_by WHERE r.status='draft' ORDER BY r.rule_id, r.version`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, ruleID, by, author string
			var version int
			var body []byte
			if err := rows.Scan(&id, &ruleID, &version, &body, &by, &author); err != nil {
				return err
			}
			canon, _ := lib.JCSRaw(body)
			out = append(out, map[string]any{"id": id, "rule_id": ruleID, "version": version, "status": "draft", "rule": json.RawMessage(body),
				"source_hash": lib.SHA256Hex(canon), "created_by": by, "author": author})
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
		Email   string         `json:"email"`
		Name    string         `json:"name"`
		Facts   map[string]any `json:"facts"`
		// NotifySMS and NotifyEmail choose how the applicant is reached. Left out, each is on when its contact
		// detail was given (a phone number keeps meaning "text me", as before).
		NotifySMS   *bool `json:"notify_sms"`
		NotifyEmail *bool `json:"notify_email"`
		// PayoutAddress is an optional chain address. When present it is what the treasury
		// contract pays, and what the approval's recipient commitment binds.
		PayoutAddress *string `json:"payout_address"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	var payoutAddr *string
	if in.PayoutAddress != nil {
		if err := validatePayoutAddress(*in.PayoutAddress); err != nil {
			return err
		}
		if err := a.checkPayoutIdentity(r.Context(), *in.PayoutAddress); err != nil {
			return err
		}
		payoutAddr = in.PayoutAddress
	}
	if in.Channel == "" {
		in.Channel = "web"
	}
	if in.Channel != "web" && in.Channel != "sms" {
		return fail(http.StatusBadRequest, "channel must be web or sms")
	}
	email := ""
	if strings.TrimSpace(in.Email) != "" {
		var err error
		if email, err = normalizeEmail(in.Email); err != nil {
			return err
		}
	}
	notifySMS, notifyEmail := strings.TrimSpace(in.Phone) != "", email != ""
	if in.NotifySMS != nil {
		if *in.NotifySMS && strings.TrimSpace(in.Phone) == "" {
			return fail(http.StatusBadRequest, "notify_sms needs a phone number")
		}
		notifySMS = *in.NotifySMS
	}
	if in.NotifyEmail != nil {
		if *in.NotifyEmail && email == "" {
			return fail(http.StatusBadRequest, "notify_email needs an email address")
		}
		notifyEmail = *in.NotifyEmail
	}
	var emailEnc []byte
	rcpID, appID, token := lib.NewID("rcp"), lib.NewID("case"), newToken("acc_")
	if email != "" {
		emailEnc = a.vault.Seal([]byte(email), rcpID)
	}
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
		if _, err := tx.Exec(r.Context(), `INSERT INTO recipients (id, charity_id, phone_enc, name_enc, salt_enc, payout_address, email_enc, notify_sms, notify_email, phone_hash) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
			rcpID, a.charityID, a.vault.Seal([]byte(in.Phone), rcpID), a.vault.Seal([]byte(in.Name), rcpID), a.vault.Seal(salt, rcpID), payoutAddr, emailEnc, notifySMS, notifyEmail, a.phoneHash(in.Phone)); err != nil {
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
		if err != nil {
			return err
		}
		return a.notifyCase(r.Context(), tx, appID, "identity_verified", nil, appID)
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
		// Someone supported recently who applies again is not refused, but a person looks before any payment (repeat.go).
		if d.Outcome == "approved" && !d.NeedsHuman {
			prior, err := a.repeatApplication(r.Context(), tx, appID)
			if err != nil {
				return err
			}
			if prior != "" {
				d.NeedsHuman = true
				d.ReasonText += " A staff member will check this case before any payment."
				if _, err := tx.Exec(r.Context(), `UPDATE applications SET repeat_of=$2 WHERE id=$1`, appID, prior); err != nil {
					return err
				}
			}
		}
		if _, err := tx.Exec(r.Context(), `INSERT INTO decisions (id, charity_id, application_id, rule_version_id, outcome, amount, reason_code, reason_text, needs_human)
			VALUES ($1,$2,$3,$4,$5,NULLIF($6::numeric,0),$7,$8,$9)`, d.ID, a.charityID, appID, ruleRow, d.Outcome, d.Amount, d.ReasonCode, d.ReasonText, d.NeedsHuman); err != nil {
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
	return a.internalSrc.Match(tok)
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
		// The programme goes on the record so anyone can tell which pool a later payout drew on.
		var program string
		if err := tx.QueryRow(ctx, `SELECT program FROM applications WHERE id=$1`, d.AppID).Scan(&program); err != nil {
			return err
		}
		merged["program"] = program
		var fh *string
		_ = tx.QueryRow(ctx, `SELECT facts_hash FROM facts WHERE application_id=$1`, d.AppID).Scan(&fh)
		if fh != nil {
			merged["facts_hash"] = *fh
		}
		for k, v := range extra {
			merged[k] = v
		}
		extra = merged
		body := decisionRecordBody(*d, extra)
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
	if err := a.notifyDecision(ctx, tx, d); err != nil {
		return err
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

// commitment is SHA-256(salt || recipient || case_id) (spec 5.2). The middle input is the
// recipient's chain payout address when one is set, because the treasury contract recomputes the
// commitment from the revealed address; otherwise it is the internal recipient row id.
//
// The recipient row is locked FOR SHARE so a concurrent payout-address change (which takes the
// row FOR UPDATE and then checks for approvals) either finishes first, and this sees the new
// address, or waits and then finds this approval and is refused.
func (a *App) commitment(ctx context.Context, tx pgx.Tx, appID string) (string, error) {
	salt, middle, err := a.recipientCommitmentInputs(ctx, tx, appID, true)
	if err != nil {
		return "", err
	}
	return lib.SHA256Hex(append(append(append([]byte{}, salt...), middle...), appID...)), nil
}

// recipientCommitmentInputs returns the salt and the commitment's middle input for a case.
func (a *App) recipientCommitmentInputs(ctx context.Context, tx pgx.Tx, appID string, lock bool) (salt, middle []byte, err error) {
	q := `SELECT r.id, r.salt_enc, r.payout_address FROM applications ap JOIN recipients r ON r.id=ap.recipient_id WHERE ap.id=$1`
	if lock {
		q += ` FOR SHARE OF r`
	}
	var rcpID string
	var saltEnc []byte
	var addr *string
	if err := tx.QueryRow(ctx, q, appID).Scan(&rcpID, &saltEnc, &addr); err != nil {
		return nil, nil, err
	}
	salt, err = a.vault.Open(saltEnc, rcpID)
	if err != nil {
		return nil, nil, err
	}
	if addr != nil {
		return salt, []byte(*addr), nil
	}
	return salt, []byte(rcpID), nil
}

var payoutAddressRE = regexp.MustCompile(`^[a-z0-9]{1,83}1[a-z0-9]{6,}$`)

// validatePayoutAddress checks the shape of a bech32-style chain address. It cannot know which
// chain's prefix is right (that is deployment configuration); the contract and the connector
// reject an address the chain does not accept.
func validatePayoutAddress(s string) error {
	const msg = "payout_address must be a chain address: lowercase letters and digits only, no spaces, at most 128 characters"
	if s == "" || len(s) > 128 || !payoutAddressRE.MatchString(s) {
		return fail(http.StatusBadRequest, "%s", msg)
	}
	return nil
}

// setPayoutAddress lets the applicant add or correct their payout address, until an approval
// exists. After that the commitment in the signed approval is fixed, so a change is refused.
func (a *App) setPayoutAddress(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		PayoutAddress string `json:"payout_address"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	if err := validatePayoutAddress(in.PayoutAddress); err != nil {
		return err
	}
	if err := a.checkPayoutIdentity(r.Context(), in.PayoutAddress); err != nil {
		return err
	}
	appID := r.PathValue("id")
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		if err := a.applicantOwns(r, tx, appID); err != nil {
			return err
		}
		var rcpID string
		var cur *string
		if err := tx.QueryRow(r.Context(), `SELECT r.id, r.payout_address FROM applications ap JOIN recipients r ON r.id=ap.recipient_id WHERE ap.id=$1 FOR UPDATE OF r`, appID).Scan(&rcpID, &cur); err != nil {
			return err
		}
		if cur != nil && *cur == in.PayoutAddress {
			return nil
		}
		var n int
		if err := tx.QueryRow(r.Context(), `SELECT count(*) FROM approvals a JOIN decisions d ON d.id=a.decision_id WHERE d.application_id=$1`, appID).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return fail(http.StatusConflict, "a payout approval has already been issued for this case, so the payout address can no longer change")
		}
		_, err := tx.Exec(r.Context(), `UPDATE recipients SET payout_address=$2 WHERE id=$1`, rcpID, in.PayoutAddress)
		return err
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]string{"payout_address": in.PayoutAddress})
	return nil
}

type Approval = lib.Approval

func (a *App) issueApproval(ctx context.Context, tx pgx.Tx, d decisionRow) error {
	com, err := a.commitment(ctx, tx, d.AppID)
	if err != nil {
		return err
	}
	ap := Approval{ChainID: a.approvalChainID, Treasury: a.approvalTreasury, CaseID: d.AppID, AmountUSD: d.Amount, RecipientCommitment: com, DecisionLeaf: d.LeafHash,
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
		if d.ReasonCode == "appeal_overturned" {
			// The second person for an overturn above the review threshold: not the one who overturned it.
			if err := a.requireSessionStaff(s); err != nil {
				return err
			}
			var resolver string
			err := tx.QueryRow(r.Context(), `SELECT COALESCE(reviewer_id,'') FROM appeals WHERE application_id=$1 AND status='resolved' ORDER BY resolved_log_index DESC NULLS LAST LIMIT 1`, d.AppID).Scan(&resolver)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if resolver == s.ID && !a.dev {
				return fail(http.StatusForbidden, "the person who overturned the appeal cannot also approve the payment: another staff member must")
			}
		}
		if in.Approve && evidenceRequired() {
			var n int
			if err := tx.QueryRow(r.Context(), `SELECT count(*) FROM case_evidence WHERE application_id=$1`, d.AppID).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return fail(http.StatusConflict, "this case has no supporting document: ask the applicant to attach one before it is approved")
			}
		}
		d.ReviewedBy = s.ID
		extra := map[string]any{"human_review": map[string]any{"reviewer_role": s.Role, "reviewer": s.ID, "approved": in.Approve}}
		if !in.Approve {
			d.Outcome, d.ReasonCode, d.ReasonText = "denied", "human_review_declined", "A staff member reviewed this case and declined the payment."
			d.Amount = 0
		}
		if _, err := tx.Exec(r.Context(), `UPDATE decisions SET outcome=$2, reason_code=$3, reason_text=$4, amount=NULLIF($5::numeric,0), reviewed_by=$6, reviewed_at=now(), log_index=NULL WHERE id=$1`,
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
		rows, err := tx.Query(r.Context(), `SELECT d.id, d.application_id, d.amount::float8, d.decided_at, COALESCE(ap.repeat_of,''), (SELECT count(*) FROM case_evidence ce WHERE ce.application_id=ap.id) FROM decisions d JOIN applications ap ON ap.id=d.application_id
			WHERE d.outcome='approved' AND d.needs_human AND d.reviewed_by IS NULL ORDER BY d.decided_at`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, app, repeatOf string
			var amt float64
			var at time.Time
			var evidence int
			if err := rows.Scan(&id, &app, &amt, &at, &repeatOf, &evidence); err != nil {
				return err
			}
			out = append(out, map[string]any{"decision_id": id, "case_id": app, "amount": amt, "opened": at.UTC().Format(time.RFC3339), "repeat_of": repeatOf, "evidence": evidence})
		}
		return rows.Err()
	})
	lib.WriteJSON(w, http.StatusOK, out)
	return err
}

func (a *App) listCases(w http.ResponseWriter, r *http.Request, _ Staff) error {
	out := []map[string]any{}
	var addrs []string // the payout address of out[i], "" for none; used only to look up ME IDs
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		rows, err := tx.Query(r.Context(), `SELECT ap.id, ap.program, ap.channel, ap.status, ap.created_at, r.identity_status,
			COALESCE(d.outcome,''), COALESCE(d.amount,0)::float8, COALESCE(d.reason_code,''), COALESCE(r.payout_address,''), COALESCE(ap.repeat_of,''), (SELECT count(*) FROM case_evidence ce WHERE ce.application_id=ap.id)
			FROM applications ap JOIN recipients r ON r.id=ap.recipient_id LEFT JOIN decisions d ON d.application_id=ap.id
			ORDER BY ap.created_at DESC LIMIT 200`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, program, channel, status, ident, outcome, reason, addr, repeatOf string
			var at time.Time
			var amt float64
			var evidence int
			if err := rows.Scan(&id, &program, &channel, &status, &at, &ident, &outcome, &amt, &reason, &addr, &repeatOf, &evidence); err != nil {
				return err
			}
			// The address itself is never sent to the staff page: only whether there is one (below)
			// and, from the Hub, where its ME ID stands.
			out = append(out, map[string]any{"case_id": id, "program": program, "channel": channel, "status": status, "created_at": at.UTC().Format(time.RFC3339),
				"identity_status": ident, "outcome": outcome, "amount": amt, "reason_code": reason, "has_wallet": addr != "", "repeat_of": repeatOf, "evidence": evidence})
			addrs = append(addrs, addr)
		}
		return rows.Err()
	})
	if err == nil {
		var want []string
		for _, ad := range addrs {
			if ad != "" {
				want = append(want, ad)
			}
		}
		if states := a.walletStates(r.Context(), want); states != nil {
			for i, ad := range addrs {
				if st, ok := states[ad]; ok {
					out[i]["wallet"] = st
				}
			}
		}
	}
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
		idx, _, err = a.record(r.Context(), a.apiKey, "appeal.opened", appID, appealOpenedBody(appID, id, d.ReasonCode), "")
		if err != nil {
			return err
		}
		if _, err = tx.Exec(r.Context(), `UPDATE appeals SET log_index=$2 WHERE id=$1`, id, int64(idx)); err != nil {
			return err
		}
		return a.notifyStaff(r.Context(), tx, rolesReview, "appeal_opened", nil, id)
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
	if in.Outcome == "overturned" {
		// The outcome becomes a signed approval. A fraction of a cent or a huge value would be paid
		// differently by different rails, so it must be a real, whole-cent amount.
		if _, err := lib.WholeCents(in.AmountUSD); err != nil {
			return fail(http.StatusBadRequest, "amount_usd: %v", err)
		}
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
		// An overturn becomes a decision with an amount the reviewer chose, so it is bounded by the rule's ceiling, and above the
		// rule's review threshold it is not approved on one person's word: it goes to the review queue, where a different staff
		// member must approve it (reviewDecision) before any approval is issued.
		needsSecond := false
		if in.Outcome == "overturned" {
			var ruleBody []byte
			if err := tx.QueryRow(r.Context(), `SELECT body FROM rules WHERE id=$1`, d.RuleVersionID).Scan(&ruleBody); err != nil {
				return err
			}
			rc, err := ParseRule(ruleBody)
			if err != nil {
				return err
			}
			if rc.def.MaxAward > 0 && in.AmountUSD > rc.def.MaxAward {
				return fail(http.StatusBadRequest, "an overturn may not exceed this programme's maximum award of $%.2f", rc.def.MaxAward)
			}
			if in.AmountUSD > rc.def.HumanReviewAbove {
				if err := a.requireSessionStaff(s); err != nil {
					return err
				}
				needsSecond = true
			}
		}
		body := appealResolvedBody(appID, r.PathValue("id"), s, in.Outcome, d.ReasonCode, in.AmountUSD)
		var leaf string
		idx, leaf, err = a.record(r.Context(), a.apiKey, "appeal.resolved", appID, body, d.LeafHash)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `UPDATE appeals SET status='resolved', outcome=$2, reviewer_id=$3, resolved_log_index=$4 WHERE id=$1`, r.PathValue("id"), in.Outcome, s.ID, int64(idx)); err != nil {
			return err
		}
		if err := a.notifyCase(r.Context(), tx, appID, "appeal_result", nil, r.PathValue("id")); err != nil {
			return err
		}
		if in.Outcome == "upheld" {
			_, err = tx.Exec(r.Context(), `UPDATE applications SET status='decided' WHERE id=$1`, appID)
			return err
		}
		i := int64(idx)
		reviewer, text := s.ID, "The decision was overturned on appeal by "+s.Name+"."
		if needsSecond {
			reviewer, text = "", text+" A second staff member must approve the payment before it can be made."
		}
		d.Outcome, d.Amount, d.ReasonCode, d.NeedsHuman, d.ReviewedBy, d.LogIndex, d.LeafHash = "approved", in.AmountUSD, "appeal_overturned", needsSecond, reviewer, &i, leaf
		if _, err := tx.Exec(r.Context(), `UPDATE decisions SET outcome='approved', amount=$2, reason_code='appeal_overturned', reason_text=$3, needs_human=$7, reviewed_by=NULLIF($4,''), reviewed_at=CASE WHEN $7 THEN NULL ELSE now() END, log_index=$5, leaf_hash=$6 WHERE id=$1`,
			d.ID, d.Amount, text, reviewer, i, leaf, needsSecond); err != nil {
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
