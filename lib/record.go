package lib

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"
)

// Record is the log record envelope (specs/log-record.schema.json).
type Record struct {
	V       int            `json:"v"`
	Type    string         `json:"type"`
	TS      string         `json:"ts"`
	Charity string         `json:"charity"`
	Subject string         `json:"subject"`
	Body    map[string]any `json:"body"`
	Prev    string         `json:"prev,omitempty"`
	Signer  string         `json:"signer"`
	Sig     string         `json:"sig"`
}

// Entry is a record at a position in the log.
type Entry struct {
	Index    uint64 `json:"index"`
	LeafHash string `json:"leaf_hash"`
	Record   Record `json:"record"`
}

var RecordTypes = map[string]bool{
	"rule.publish": true, "donation.received": true, "case.decision": true,
	"delegation.grant": true, "delegation.revoke": true, "agent.action": true,
	"gateway.block": true, "payout.sent": true, "appeal.opened": true,
	"appeal.resolved": true, "model.manifest": true, "inference.receipt": true,
	"checkpoint.anchor": true, "treasury.admin": true, "payout.resolution": true,
}

// AnyRecordType is the explicit, dev-only wildcard a log signer binding can carry. The log refuses it
// unless GLASSBOX_DEV_KEYS=1.
const AnyRecordType = "*"

// RoleRecordTypes is the set of record types each signing role writes: the binding the log enforces
// for the dev signers, and the table to copy into LOG_ALLOWED_SIGNERS (did=type|type) in production.
// The charity root key signs delegations; the programme lead (and any registered staff key) signs
// rule.publish; the rules key signs decisions.
var RoleRecordTypes = map[string][]string{
	RoleAPI:       {"donation.received", "appeal.opened", "appeal.resolved", "payout.resolution"},
	RoleRules:     {"case.decision"},
	RoleCharity:   {"delegation.grant", "delegation.revoke"},
	RoleGateway:   {"agent.action", "gateway.block"},
	RoleAnchor:    {"checkpoint.anchor"},
	RolePayout:    {"payout.sent"},
	RoleChainSync: {"treasury.admin"},
	RoleProgLead:  {"rule.publish"},
	RoleInference: {"inference.receipt"},
	RolePublisher: {"model.manifest"},
}

var (
	didRe  = regexp.MustCompile(`^did:[a-z0-9]+:.+$`)
	hashRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// NewRecord builds an unsigned v1 record stamped with the current time.
func NewRecord(typ, charityDID, subject string, body map[string]any) Record {
	return Record{V: 1, Type: typ, TS: time.Now().UTC().Format(time.RFC3339), Charity: charityDID, Subject: subject, Body: body}
}

// signingBytes is JCS(envelope without sig).
func (r Record) signingBytes() ([]byte, error) {
	r.Sig = ""
	raw, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	delete(m, "sig")
	return JCS(m)
}

// SigningBytes is the message a signature covers: JCS of the envelope without sig, with Signer as set.
// A passkey is asked to sign its SHA-256 as the WebAuthn challenge.
func (r Record) SigningBytes() ([]byte, error) { return r.signingBytes() }

// SigningSize is the length in bytes of the message that Sign signs (the JCS form of the envelope
// without sig, with Signer as currently set). AWS KMS Ed25519 keys sign at most 4096 bytes, so
// callers and tests use it to check a record fits (see docs/kms.md).
func (r Record) SigningSize() (int, error) {
	b, err := r.signingBytes()
	return len(b), err
}

// Sign sets Signer and Sig.
func (r *Record) Sign(s *Signer) error {
	r.Signer = s.DID
	msg, err := r.signingBytes()
	if err != nil {
		return err
	}
	sig, err := s.SignE(msg)
	if err != nil {
		return fmt.Errorf("sign %s record: %w", r.Type, err)
	}
	r.Sig = sig
	return nil
}

// VerifySignature checks Sig against Signer.
func (r Record) VerifySignature() error {
	msg, err := r.signingBytes()
	if err != nil {
		return err
	}
	return VerifySig(r.Signer, r.Sig, msg)
}

// LeafHash is SHA-256(0x00 || JCS(envelope)) (RFC 6962 leaf prefix).
func (r Record) LeafHash() ([]byte, error) {
	raw, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	c, err := JCSRaw(raw)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	h.Write([]byte{0x00})
	h.Write(c)
	return h.Sum(nil), nil
}

// Validate checks the envelope against specs/log-record.schema.json, without the signature.
func (r Record) Validate() error {
	switch {
	case r.V != 1:
		return errors.New("v must be 1")
	case !RecordTypes[r.Type]:
		return fmt.Errorf("unknown record type %q", r.Type)
	case !didRe.MatchString(r.Charity):
		return errors.New("charity must be a DID")
	case r.Subject == "":
		return errors.New("subject is required")
	case r.Body == nil:
		return errors.New("body is required")
	case !didRe.MatchString(r.Signer):
		return errors.New("signer must be a DID")
	case r.Prev != "" && !hashRe.MatchString(r.Prev):
		return errors.New("prev must be sha256:<hex>")
	}
	if _, err := time.Parse(time.RFC3339, r.TS); err != nil {
		return errors.New("ts must be an RFC 3339 timestamp")
	}
	return nil
}
