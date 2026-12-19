package main

// What can be announced, and to whom (docs/notifications.md, "Every role"). Each event is for one kind of person, a donor, an applicant or a member of
// staff (some staff events are only for certain roles), and says very little: an amount, a programme, a count. It never names a recipient, a case
// or a payout provider, in the same spirit as the donor notices. The settings screens list these, so a person can switch single events off.

import (
	"fmt"
	"slices"
)

const (
	kindDonor     = "donor"
	kindApplicant = "applicant"
	kindStaff     = "staff"
)

var notifyChannels = []string{"email", "sms", "push"}

type notifyEvent struct {
	Key     string
	Kind    string
	Roles   []string // staff events only: who gets it (empty: every role)
	Label   string   // what the settings screen calls it
	Subject string   // the email subject and the push title
	Text    func(p map[string]any) string
	// NoEmail leaves the email channel to another path: a donor's gift receipt and "your gift was used" email already have their own switches
	// and worker (donor_notify.go), so the engine sends those two as text and push only. It never sends them twice.
	NoEmail bool
}

func usd(p map[string]any) string {
	c, _ := p["cents"].(int64)
	if c == 0 {
		if f, ok := p["cents"].(float64); ok { // read back from the outbox's JSON
			c = int64(f)
		}
	}
	return fmt.Sprintf("$%d.%02d", c/100, c%100)
}

func str(p map[string]any, k string) string { s, _ := p[k].(string); return s }

var notifyCatalog = []notifyEvent{
	{Key: "gift_receipt", Kind: kindDonor, NoEmail: true, Label: "A gift of mine is recorded", Subject: "Your Glassbox gift receipt",
		Text: func(p map[string]any) string {
			return fmt.Sprintf("Thank you. Your gift of %s to %s was recorded.", usd(p), str(p, "program"))
		}},
	{Key: "gift_used", Kind: kindDonor, NoEmail: true, Label: "A payout uses my gift", Subject: "Your gift helped fund a payout",
		Text: func(p map[string]any) string {
			return fmt.Sprintf("A payout drew on your gift to %s. Your share of it was %s.", str(p, "program"), usd(p))
		}},
	{Key: "topup_done", Kind: kindDonor, Label: "A top-up reaches my wallet", Subject: "Your top-up is in your wallet",
		Text: func(p map[string]any) string { return fmt.Sprintf("Your top-up of %s is in your wallet.", usd(p)) }},
	{Key: "cashout_done", Kind: kindDonor, Label: "A cash-out is sent", Subject: "Your cash-out was sent",
		Text: func(p map[string]any) string {
			return fmt.Sprintf("Your cash-out of %s was sent to your phone.", usd(p))
		}},

	{Key: "decision_made", Kind: kindApplicant, Label: "A decision is made on my application", Subject: "A decision on your application",
		Text: func(map[string]any) string {
			return "A decision was made on your application. Open Glassbox and use your case code to read it."
		}},
	{Key: "identity_verified", Kind: kindApplicant, Label: "Staff verify my identity", Subject: "Your identity was verified",
		Text: func(map[string]any) string { return "Staff verified your identity, so a payment can now go ahead." }},
	{Key: "payout_sent", Kind: kindApplicant, Label: "A payment is sent to me", Subject: "A payment was sent to you",
		Text: func(p map[string]any) string {
			return fmt.Sprintf("A payment of %s was sent for your application.", usd(p))
		}},
	{Key: "appeal_result", Kind: kindApplicant, Label: "My appeal is decided", Subject: "Your appeal was decided",
		Text: func(map[string]any) string {
			return "Your appeal was decided. Open Glassbox and use your case code to read the result."
		}},

	{Key: "case_review", Kind: kindStaff, Roles: rolesReview, Label: "A case needs a person to review it", Subject: "A case needs review",
		Text: func(map[string]any) string { return "A case is waiting for a person to review it." }},
	{Key: "evidence_added", Kind: kindStaff, Roles: rolesReview, Label: "Proof is added to a case waiting for review", Subject: "Proof was added to a case",
		Text: func(map[string]any) string {
			return "An applicant added supporting documents to a case that is waiting for review."
		}},
	{Key: "appeal_opened", Kind: kindStaff, Roles: rolesReview, Label: "A decision is appealed", Subject: "A decision was appealed",
		Text: func(map[string]any) string { return "An applicant appealed a decision. It is waiting for a reviewer." }},
	{Key: "payout_stuck", Kind: kindStaff, Roles: rolesProposers, Label: "A payout needs a person", Subject: "A payout needs a person",
		Text: func(map[string]any) string {
			return "A payout has had no answer from its provider for a while. It needs a person to resolve it."
		}},
	{Key: "treasury_action", Kind: kindStaff, Roles: rolesAdmin, Label: "A treasury action waits for approval", Subject: "A treasury action needs approval",
		Text: func(map[string]any) string { return "A treasury action is waiting for a second admin to approve it." }},
	{Key: "delegation_expiring", Kind: kindStaff, Roles: rolesAdmin, Label: "An agent's permission is about to expire", Subject: "An agent's permission expires soon",
		Text: func(map[string]any) string {
			return "An agent's permission expires within 3 days. Issue a new one and register it on chain, or its payments will stop."
		}},
}

func eventByKey(key string) *notifyEvent {
	for i := range notifyCatalog {
		if notifyCatalog[i].Key == key {
			return &notifyCatalog[i]
		}
	}
	return nil
}

// eventsFor lists what a person of this kind (and, for staff, this role) can be told about.
func eventsFor(kind, role string) []notifyEvent {
	var out []notifyEvent
	for _, e := range notifyCatalog {
		if e.Kind != kind {
			continue
		}
		if kind == kindStaff && len(e.Roles) > 0 && !slices.Contains(e.Roles, role) {
			continue
		}
		out = append(out, e)
	}
	return out
}
