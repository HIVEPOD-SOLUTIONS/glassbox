package events

import "strings"

// The events Glassbox publishes. Each has one subject and one body type, kept here so the services
// that publish and anything that reads agree. Bodies hold ids, statuses and counts only: never a token,
// a recipient, a phone number or a name.
//
//	log.<record type>        a record was appended to the transparency log         (log)     LogAppended
//	payout.sent              a payout finished and money moved                      (api)     Payout
//	payout.failed            a payout attempt failed                                (api)     Payout
//	alert.delegation_revoked staff revoked an agent's delegation                    (api)     DelegationRevoked
//	alert.gateway_block      the gateway refused an agent's call                    (gateway) GatewayBlock
//	alert.payout_resolution  staff proposed, applied or rejected the resolution of a stuck payout (api) PayoutResolution

// LogAppended is the body of log.<type>. The record's content is in the log; this only points to it.
type LogAppended struct {
	Index    uint64 `json:"index"`
	Type     string `json:"type"`
	Subject  string `json:"subject"`
	LeafHash string `json:"leaf_hash"`
	Signer   string `json:"signer"`
}

// Payout is the body of payout.sent and payout.failed.
type Payout struct {
	PayoutID    string `json:"payout_id"`
	Status      string `json:"status"`
	AmountCents int64  `json:"amount_cents"`
	Reason      string `json:"reason,omitempty"` // for a failure: the short reason code, never provider text
}

// DelegationRevoked is the body of alert.delegation_revoked.
type DelegationRevoked struct {
	DelegationID string `json:"delegation_id"`
	RevokedBy    string `json:"revoked_by"`
	LogIndex     uint64 `json:"log_index"`
}

// GatewayBlock is the body of alert.gateway_block.
type GatewayBlock struct {
	DelegationID string `json:"delegation_id,omitempty"`
	Tool         string `json:"tool"`
	FailedCheck  string `json:"failed_check"`
	LogIndex     uint64 `json:"log_index,omitempty"`
}

// LogSubject is the subject for a log record of the given type. A type with anything but lower-case
// letters, digits, underscore, dash and dots gives "", and Publish drops it.
func LogSubject(recordType string) string {
	if recordType == "" || strings.Trim(recordType, "abcdefghijklmnopqrstuvwxyz0123456789_-.") != "" {
		return ""
	}
	return "log." + recordType
}

// PayoutResolution is the body of alert.payout_resolution: a stuck payout's resolution was proposed (pending),
// approved and carried out (applied) or declined (rejected). The evidence reference stays in the database and
// the log, not here.
type PayoutResolution struct {
	ResolutionID string `json:"resolution_id"`
	PayoutID     string `json:"payout_id"`
	Outcome      string `json:"outcome"` // failed or sent
	Status       string `json:"status"`  // pending, applied or rejected
	LogIndex     *int64 `json:"log_index,omitempty"`
}
