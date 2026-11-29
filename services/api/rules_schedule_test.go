package main

import (
	"testing"
	"time"
)

// Publishing a rule version for a future date must not displace the one in force. Before this was
// fixed, publishing retired the current version at once, leaving nothing in effect until the new date:
// donations and applications were refused and the programme list advertised a rule that decided nothing.
func TestFutureDatedRuleDoesNotDisplaceTheCurrentOne(t *testing.T) {
	e := setup(t)
	e.publishRent() // version 1, in effect
	future := time.Now().AddDate(1, 0, 0).UTC().Format("2006-01-02T15:04:05Z")
	e.publishRentVersion(2, future)

	// The programme is offered under the version in effect, not the scheduled one.
	progs := e.list("/v1/programs", nil)
	if len(progs) != 1 || progs[0]["rule"] != "emergency-rent@1" {
		t.Fatalf("programmes should still be offered under version 1: %v", progs)
	}
	// Each programme carries the questions it asks, for the Find help page.
	fs, _ := progs[0]["facts_schema"].(map[string]any)
	props, _ := fs["properties"].(map[string]any)
	if _, ok := props["arrears_usd"]; !ok {
		t.Fatalf("programme should carry its fact schema: %v", progs[0])
	}

	// Giving still works.
	code, out := e.call("POST", "/v1/donations", nil, map[string]any{"program": "emergency-rent", "amount": 25})
	e.expect(201, code, out, "donate while a rule is scheduled")

	// Deciding still works, under version 1.
	_, _, dec := e.apply(facts(150, 2, 180))
	if dec["outcome"] != "approved" {
		t.Fatalf("decision while a rule is scheduled: %v", dec)
	}
	if b := e.log.body(dec["case_id"].(string), "case.decision"); b["rule"] != "emergency-rent@1" {
		t.Fatalf("decided under %v, want emergency-rent@1", b["rule"])
	}

	// The list says which version is in force and which is scheduled; neither is retired.
	byVersion := map[float64]map[string]any{}
	for _, r := range e.list("/v1/rules", nil) {
		byVersion[r["version"].(float64)] = r
	}
	v1, v2 := byVersion[1], byVersion[2]
	if v1["status"] != "published" || v1["in_effect"] != true || v1["scheduled"] != false {
		t.Fatalf("version 1 should be published and in effect: %v", v1)
	}
	if v2["status"] != "published" || v2["in_effect"] != false || v2["scheduled"] != true {
		t.Fatalf("version 2 should be published and scheduled: %v", v2)
	}
}

// A new version that is already in effect does supersede the old one.
func TestInEffectRuleRetiresThePreviousVersion(t *testing.T) {
	e := setup(t)
	e.publishRent()
	e.publishRentVersion(2, "2026-06-01T00:00:00Z")

	progs := e.list("/v1/programs", nil)
	if len(progs) != 1 || progs[0]["rule"] != "emergency-rent@2" {
		t.Fatalf("programmes should be offered under version 2: %v", progs)
	}
	byVersion := map[float64]map[string]any{}
	for _, r := range e.list("/v1/rules", nil) {
		byVersion[r["version"].(float64)] = r
	}
	if byVersion[1]["status"] != "retired" || byVersion[1]["in_effect"] != false {
		t.Fatalf("version 1 should be retired: %v", byVersion[1])
	}
	if byVersion[2]["status"] != "published" || byVersion[2]["in_effect"] != true {
		t.Fatalf("version 2 should be in effect: %v", byVersion[2])
	}
}
