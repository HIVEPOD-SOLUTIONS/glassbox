package main

import (
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"

	"glassbox/lib"
)

// Each allowed signer is bound to the record types it may append. A signer is a DID mapped to a set
// of types; the set holds lib.AnyRecordType ("*") only for an explicit dev-only opt-out.
//
// Binding syntax (LOG_ALLOWED_SIGNERS entries and signers.txt lines):
//
//	did:key:z6Mk...=donation.received|appeal.opened
//
// A bare DID (the old format) is an error in LOG_ALLOWED_SIGNERS and, in signers.txt, a signer bound to
// no types at all (it can append nothing until it is registered again with types). Never "all types".
type signerSet map[string]map[string]bool

// registrableTypes are the types the internal token may bind a NEW signer to at runtime
// (POST /v1/signers). Staff keys sign rule.publish; every other role's binding comes from
// configuration (LOG_ALLOWED_SIGNERS), so a stolen INTERNAL_TOKEN cannot mint a payout.sent signer.
var registrableTypes = map[string]bool{"rule.publish": true}

var errDevOnly = errors.New("dev-only")

// parseTypes validates a type list. "*" is accepted only when dev is true.
func parseTypes(types []string, dev bool) (map[string]bool, error) {
	out := map[string]bool{}
	for _, t := range types {
		t = strings.TrimSpace(t)
		switch {
		case t == "":
			continue
		case t == lib.AnyRecordType:
			if !dev {
				return nil, fmt.Errorf("%w: the %q (any record type) binding is refused unless GLASSBOX_DEV_KEYS=1", errDevOnly, lib.AnyRecordType)
			}
		case !lib.RecordTypes[t]:
			return nil, fmt.Errorf("unknown record type %q", t)
		}
		out[t] = true
	}
	return out, nil
}

// parseBinding parses "did=type|type". A missing "=types" part is an error.
func parseBinding(s string, dev bool) (string, map[string]bool, error) {
	did, list, ok := strings.Cut(strings.TrimSpace(s), "=")
	if !ok {
		return "", nil, fmt.Errorf("%q has no record types: write did=type|type (a bare DID no longer means any type)", s)
	}
	did = strings.TrimSpace(did)
	if err := lib.ValidSignerDID(did); err != nil {
		return "", nil, err
	}
	types, err := parseTypes(strings.Split(list, "|"), dev)
	if err != nil {
		return "", nil, err
	}
	if len(types) == 0 {
		return "", nil, fmt.Errorf("%q binds no record types", s)
	}
	return did, types, nil
}

func (ss signerSet) add(did string, types map[string]bool) {
	if ss[did] == nil {
		ss[did] = map[string]bool{}
	}
	for t := range types {
		ss[did][t] = true
	}
}

// permits reports whether the signer may append typ.
func (ss signerSet) permits(did, typ string) bool {
	ts := ss[did]
	return ts[typ] || ts[lib.AnyRecordType]
}

func typeList(types map[string]bool) string {
	var l []string
	for t := range types {
		l = append(l, t)
	}
	sort.Strings(l)
	if len(l) == 0 {
		return "(none)"
	}
	return strings.Join(l, ", ")
}

func (ss signerSet) covers(did string, types map[string]bool) bool {
	for t := range types {
		if !ss.permits(did, t) {
			return false
		}
	}
	return true
}

// loadSignersFile merges runtime-registered bindings. Old-format lines (a bare DID) bind no types.
func loadSignersFile(ss signerSet, data string, dev bool) error {
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !strings.Contains(line, "=") {
			if err := lib.ValidSignerDID(line); err != nil {
				return fmt.Errorf("signers.txt: %w", err)
			}
			log.Printf("log: signers.txt lists %s without record types (old format): it is bound to no types and can append nothing until registered again with types", line)
			ss.add(line, nil)
			continue
		}
		did, types, err := parseBinding(line, dev)
		if err != nil {
			return fmt.Errorf("signers.txt: %w", err)
		}
		ss.add(did, types)
	}
	return nil
}
