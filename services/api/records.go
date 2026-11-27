package main

import (
	"time"

	"glassbox/lib/delegation"
)

// Body builders for the records the API signs. They are separate functions so a test can build the
// largest legal body of each type and check it fits the 4096-byte AWS KMS RAW signing limit
// (see docs/kms.md, "Message-size limit"). Every variable-length value that reaches a body is
// bounded where it enters the system (rule_id and reason codes in ParseRule, delegation tools in
// createDelegation); everything else is a fixed-shape id, DID or hash.

// Limits that keep record bodies far below the 4096-byte signing limit.
const (
	maxRuleIDLen     = 64 // rule_id, and so the programme name an application uses
	maxReasonCodeLen = 64 // a rule's reason codes (map keys in "reasons")
	maxDelegTools    = 32 // tools in one delegation
	maxToolNameLen   = 32 // one tool name, e.g. "treasury.pay"
)

// decisionRecordBody is the body of case.decision. merged carries rule, rule_id, rule_version,
// program, facts_hash and, for a human review, human_review.
func decisionRecordBody(d decisionRow, merged map[string]any) map[string]any {
	body := map[string]any{"case_id": d.AppID, "outcome": d.Outcome, "reason_code": d.ReasonCode, "needs_human": d.NeedsHuman && d.ReviewedBy == ""}
	if d.Amount > 0 {
		body["amount"] = d.Amount
	}
	for k, v := range merged {
		body[k] = v
	}
	return body
}

func appealOpenedBody(appID, appealID, reasonCode string) map[string]any {
	return map[string]any{"case_id": appID, "appeal_id": appealID, "reason_code": reasonCode}
}

func appealResolvedBody(appID, appealID string, s Staff, outcome, reasonCode string, amountUSD float64) map[string]any {
	body := map[string]any{"case_id": appID, "appeal_id": appealID, "reviewer_role": s.Role, "reviewer": s.ID, "outcome": outcome, "reason_code": reasonCode}
	if outcome == "overturned" {
		body["amount"] = amountUSD
	}
	return body
}

func donationReceivedBody(id string, amount float64, currency, program, trackingHash string) map[string]any {
	return map[string]any{"donation_id": id, "amount": amount, "currency": currency, "program": program, "tracking_commitment": "sha256:" + trackingHash}
}

func delegationGrantBody(id, agentDID, tokenHash, grantedBy string, in delegationIn, caps delegation.Caps, expiry time.Time) map[string]any {
	return map[string]any{
		"delegation_id": id, "agent": agentDID, "token_hash": tokenHash, "granted_by": grantedBy,
		"caps":   map[string]any{"tools": caps.Tools, "per_tx_usd": in.PerTxUSD, "per_period_usd": in.PerPeriod, "period_secs": in.PeriodSecs},
		"expiry": expiry.Format(time.RFC3339)}
}

func delegationRevokeBody(id, tokenHash, revokedBy string) map[string]any {
	return map[string]any{"delegation_id": id, "token_hash": tokenHash, "revoked_by": revokedBy}
}
