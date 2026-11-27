package attest

import (
	"fmt"
	"sort"

	"github.com/fxamacker/cbor/v2"
)

// Document is a parsed COSE_Sign1 attestation document.
type Document struct {
	ModuleID    string
	TimestampMS uint64
	PCRs        map[uint8][]byte
	Certificate []byte
	CABundle    [][]byte
	PublicKey   []byte
	UserData    []byte
	Nonce       []byte

	protected, payload, signature []byte
}

var decMode = func() cbor.DecMode {
	m, err := cbor.DecOptions{
		DupMapKey:       cbor.DupMapKeyEnforcedAPF,
		IndefLength:     cbor.IndefLengthForbidden,
		MaxNestedLevels: 16,
		TagsMd:          cbor.TagsAllowed,
	}.DecMode()
	if err != nil {
		panic(err)
	}
	return m
}()

func decodeOne(b []byte) (any, error) {
	var v any
	rest, err := decMode.UnmarshalFirst(b, &v)
	if err != nil {
		return nil, err
	}
	if len(rest) != 0 {
		return nil, fmt.Errorf("trailing bytes")
	}
	return v, nil
}

func textKey(m map[any]any, k string) (any, bool) {
	v, ok := m[k]
	return v, ok
}

// bytesField reads an optional (or required) byte string field, bounded to MaxBlob.
func bytesField(m map[any]any, k string, required bool) ([]byte, *Error) {
	v, ok := textKey(m, k)
	if !ok || v == nil {
		if !required {
			return nil, nil
		}
		return nil, fail("doc_malformed", "%s is missing or not a byte string", k)
	}
	b, ok := v.([]byte)
	if !ok {
		return nil, fail("doc_malformed", "%s is missing or not a byte string", k)
	}
	if len(b) > MaxBlob {
		return nil, fail("doc_field_size", "%s is %d bytes (at most %d)", k, len(b), MaxBlob)
	}
	return b, nil
}

// ParseDocument decodes COSE_Sign1 and the attestation document and applies the field rules that
// need no cryptography (order of checks is the same as the Rust crate's).
func ParseDocument(b []byte) (*Document, *Error) {
	if len(b) > MaxDocument {
		return nil, fail("doc_field_size", "document is %d bytes (at most %d)", len(b), MaxDocument)
	}
	top, err := decodeOne(b)
	if err != nil {
		return nil, fail("cbor_malformed", "%v", err)
	}
	if t, ok := top.(cbor.Tag); ok {
		if t.Number != 18 {
			return nil, fail("cose_malformed", "CBOR tag %d, want 18 (COSE_Sign1) or none", t.Number)
		}
		top = t.Content
	}
	parts, ok := top.([]any)
	if !ok {
		return nil, fail("cose_malformed", "COSE_Sign1 must be a CBOR array")
	}
	const shape = "COSE_Sign1 must be [protected bstr, unprotected map, payload bstr, signature bstr]"
	if len(parts) != 4 {
		return nil, fail("cose_malformed", shape)
	}
	protected, ok1 := parts[0].([]byte)
	_, ok2 := parts[1].(map[any]any)
	payload, ok3 := parts[2].([]byte)
	signature, ok4 := parts[3].([]byte)
	if !(ok1 && ok2 && ok3 && ok4) {
		return nil, fail("cose_malformed", shape)
	}
	hdr, err := decodeOne(protected)
	if err != nil {
		return nil, fail("cose_malformed", "protected header: %v", err)
	}
	hm, _ := hdr.(map[any]any)
	if alg, ok := hm[uint64(1)]; !ok || alg != int64(-35) {
		return nil, fail("cose_alg", "protected header alg is not ES384 (-35)")
	}
	if len(signature) != 96 {
		return nil, fail("cose_malformed", "signature is %d bytes, ES384 needs 96", len(signature))
	}

	dv, err := decodeOne(payload)
	if err != nil {
		return nil, fail("doc_malformed", "payload: %v", err)
	}
	m, ok := dv.(map[any]any)
	if !ok {
		return nil, fail("doc_malformed", "payload is not a CBOR map")
	}
	d := &Document{protected: protected, payload: payload, signature: signature}

	if d.ModuleID, ok = m["module_id"].(string); !ok {
		return nil, fail("doc_malformed", "module_id is missing or not text")
	}
	digest, ok := m["digest"].(string)
	if !ok {
		return nil, fail("doc_malformed", "digest is missing or not text")
	}
	if d.TimestampMS, ok = m["timestamp"].(uint64); !ok {
		return nil, fail("doc_malformed", "timestamp is missing or not an unsigned integer")
	}
	pcrMap, ok := m["pcrs"].(map[any]any)
	if !ok {
		return nil, fail("doc_malformed", "pcrs is missing or not a map")
	}
	var e *Error
	if d.Certificate, e = bytesField(m, "certificate", true); e != nil {
		return nil, e
	}
	bundle, ok := m["cabundle"].([]any)
	if !ok {
		return nil, fail("doc_malformed", "cabundle is missing or not an array")
	}
	if d.PublicKey, e = bytesField(m, "public_key", false); e != nil {
		return nil, e
	}
	if d.UserData, e = bytesField(m, "user_data", false); e != nil {
		return nil, e
	}
	if d.Nonce, e = bytesField(m, "nonce", false); e != nil {
		return nil, e
	}

	if digest != "SHA384" {
		return nil, fail("doc_digest", "digest is %q, want \"SHA384\"", digest)
	}
	if d.TimestampMS == 0 {
		return nil, fail("doc_timestamp", "timestamp is zero")
	}
	if len(pcrMap) == 0 || len(pcrMap) > 32 {
		return nil, fail("doc_pcrs", "%d PCRs, want 1 to 32", len(pcrMap))
	}
	d.PCRs = map[uint8][]byte{}
	for k, v := range pcrMap {
		i, ok1 := k.(uint64)
		b, ok2 := v.([]byte)
		if !ok1 || !ok2 {
			return nil, fail("doc_pcrs", "a PCR entry is not (uint index, byte string)")
		}
		if i > 31 {
			return nil, fail("doc_pcrs", "PCR index %d is above 31", i)
		}
		if len(b) != PCRLen {
			return nil, fail("doc_pcrs", "PCR%d is %d bytes, want %d", i, len(b), PCRLen)
		}
		d.PCRs[uint8(i)] = b
	}
	if d.ModuleID == "" || len(d.ModuleID) > MaxModuleID {
		return nil, fail("doc_field_size", "module_id is empty or too long")
	}
	if len(bundle) == 0 || len(bundle) > MaxCABundle {
		return nil, fail("doc_field_size", "cabundle has %d certificates, want 1 to %d", len(bundle), MaxCABundle)
	}
	for _, c := range bundle {
		cb, ok := c.([]byte)
		if !ok {
			return nil, fail("doc_malformed", "a cabundle entry is not a byte string")
		}
		if len(cb) == 0 || len(cb) > MaxBlob {
			return nil, fail("doc_field_size", "a cabundle certificate is %d bytes (1 to %d)", len(cb), MaxBlob)
		}
		d.CABundle = append(d.CABundle, cb)
	}
	if len(d.Certificate) == 0 {
		return nil, fail("doc_field_size", "certificate is empty")
	}
	return d, nil
}

// SigStructure is the COSE Sig_structure: ["Signature1", protected, h”, payload].
func SigStructure(protected, payload []byte) []byte {
	out := []byte{0x84, 0x6a}
	out = append(out, "Signature1"...)
	out = appendBstr(out, protected)
	out = appendBstr(out, nil)
	return appendBstr(out, payload)
}

func appendBstr(out, b []byte) []byte {
	n := uint64(len(b))
	switch {
	case n < 24:
		out = append(out, 0x40|byte(n))
	case n <= 0xff:
		out = append(out, 0x58, byte(n))
	case n <= 0xffff:
		out = append(out, 0x59, byte(n>>8), byte(n))
	default:
		out = append(out, 0x5a, byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
	}
	return append(out, b...)
}

func sortedPCRs(m map[uint8][]byte) []uint8 {
	ks := make([]uint8, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Slice(ks, func(i, j int) bool { return ks[i] < ks[j] })
	return ks
}
