package attest

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"math/big"
	"strings"
)

func hexp(b []byte) *string {
	if b == nil {
		return nil
	}
	s := hex.EncodeToString(b)
	return &s
}

// PubFromDID decodes an ed25519 did:key (multibase z + base58btc of 0xed01 || key).
func PubFromDID(did string) (ed25519.PublicKey, bool) {
	rest, ok := strings.CutPrefix(did, "did:key:z")
	if !ok {
		return nil, false
	}
	raw, ok := b58decode(rest)
	if !ok || len(raw) != 34 || raw[0] != 0xed || raw[1] != 0x01 {
		return nil, false
	}
	return ed25519.PublicKey(raw[2:]), true
}

const b58alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

func b58decode(s string) ([]byte, bool) {
	n := new(big.Int)
	for _, c := range s {
		i := strings.IndexRune(b58alphabet, c)
		if i < 0 {
			return nil, false
		}
		n.Mul(n, big.NewInt(58)).Add(n, big.NewInt(int64(i)))
	}
	body := n.Bytes()
	zeros := len(s) - len(strings.TrimLeft(s, "1"))
	return append(make([]byte, zeros), body...), true
}

// Verify checks a document. Order of checks (a vector with one fault has exactly one expected
// error): structure, certificate chain, COSE signature, timestamp, policy, receipt, expectations.
func Verify(req Request) (*Summary, error) {
	s, e := verify(req)
	if e != nil {
		return nil, e
	}
	return s, nil
}

func verify(req Request) (*Summary, *Error) {
	bytesIn, err := b64(req.DocumentB64)
	if err != nil {
		return nil, fail("bad_request", "document_b64 is not base64")
	}
	doc, e := ParseDocument(bytesIn)
	if e != nil {
		return nil, e
	}
	var root []byte
	if req.RootPEM != nil {
		root, err = PEMToDER([]byte(*req.RootPEM))
		if err != nil {
			return nil, fail("bad_request", "root_pem is not a PEM certificate")
		}
	} else if root, err = PinnedRootDER(); err != nil {
		return nil, err.(*Error)
	}
	leaf, e := verifyChain([][]byte{root}, doc.CABundle, doc.Certificate, req.Now)
	if e != nil {
		return nil, e
	}
	if len(doc.signature) != 96 {
		return nil, fail("cose_signature_invalid", "malformed signature")
	}
	h := sha512.Sum384(SigStructure(doc.protected, doc.payload))
	r := new(big.Int).SetBytes(doc.signature[:48])
	sg := new(big.Int).SetBytes(doc.signature[48:])
	if r.Sign() == 0 || sg.Sign() == 0 {
		return nil, fail("cose_signature_invalid", "malformed signature")
	}
	if !ecdsa.Verify(leaf.key, h[:], r, sg) {
		return nil, fail("cose_signature_invalid", "the document is not signed by its leaf certificate")
	}
	horizon := new(big.Int).Mul(big.NewInt(req.Now+MaxFutureSkewSecs), big.NewInt(1000))
	if new(big.Int).SetUint64(doc.TimestampMS).Cmp(horizon) > 0 {
		return nil, fail("timestamp_future", "the document is dated in the future")
	}
	if req.Policy != nil {
		if e := checkPolicy(*req.Policy, doc, req.Now); e != nil {
			return nil, e
		}
	}
	if req.Receipt != nil {
		if e := checkReceipt(*req.Receipt, bytesIn, doc); e != nil {
			return nil, e
		}
	}
	if req.Expect != nil {
		if e := checkExpect(*req.Expect, doc); e != nil {
			return nil, e
		}
	}
	rs := sha256.Sum256(root)
	sum := &Summary{
		ModuleID: doc.ModuleID, TimestampMS: doc.TimestampMS, PCRs: map[string]string{},
		PublicKeyHex: hexp(doc.PublicKey), UserDataHex: hexp(doc.UserData), NonceHex: hexp(doc.Nonce),
		DocumentDigest: DigestOf(bytesIn), RootSHA256: hex.EncodeToString(rs[:]),
		ChainChecked: true, PolicyChecked: req.Policy != nil, ReceiptChecked: req.Receipt != nil,
	}
	for _, i := range sortedPCRs(doc.PCRs) {
		sum.PCRs[itoa(int(i))] = hex.EncodeToString(doc.PCRs[i])
	}
	return sum, nil
}

func itoa(i int) string { return big.NewInt(int64(i)).String() }

func isLowerHex96(v string) bool {
	_, ok := unhex(v)
	return len(v) == 96 && ok
}

func checkPolicy(p Policy, d *Document, now int64) *Error {
	if p.Type != "aws-nitro" {
		return fail("policy_type", "attestation policy type %q is not supported", p.Type)
	}
	if p.MaxAgeSeconds == 0 {
		return fail("policy_invalid", "max_age_seconds must be at least 1")
	}
	type pv struct {
		i uint8
		v string
	}
	want := []pv{{0, p.PCR0}, {1, p.PCR1}, {2, p.PCR2}}
	if p.PCR8 != nil {
		want = append(want, pv{8, *p.PCR8})
	}
	for _, w := range want {
		if !isLowerHex96(w.v) {
			return fail("policy_invalid", "policy pcr%d must be 96 lowercase hex characters", w.i)
		}
	}
	// A debug-mode enclave reports all-zero PCRs: they identify no image, so a policy may not allow them.
	for _, w := range want {
		if strings.Trim(w.v, "0") == "" {
			return fail("policy_invalid", "policy pcr%d is all zeros (a debug-mode enclave reports zero PCRs and proves nothing)", w.i)
		}
	}
	for _, w := range want {
		got, ok := d.PCRs[w.i]
		if !ok {
			return fail("pcr_missing", "the document has no PCR%d", w.i)
		}
		if hex.EncodeToString(got) != w.v {
			return fail("pcr_mismatch", "PCR%d is not the value the manifest allows", w.i)
		}
	}
	ageMS := new(big.Int).Sub(new(big.Int).Mul(big.NewInt(now), big.NewInt(1000)), new(big.Int).SetUint64(d.TimestampMS))
	limit := new(big.Int).Mul(new(big.Int).SetUint64(p.MaxAgeSeconds), big.NewInt(1000))
	if ageMS.Cmp(limit) > 0 {
		return fail("stale", "the attestation document is older than the manifest allows")
	}
	return nil
}

func checkReceipt(r Receipt, docBytes []byte, d *Document) *Error {
	a := r.Attestation
	if a.Type != "aws-nitro" {
		return fail("receipt_type", "receipt attestation type is not aws-nitro")
	}
	if a.Digest != DigestOf(docBytes) {
		return fail("receipt_digest_mismatch", "the receipt names a different attestation document")
	}
	type pv struct {
		i uint8
		v string
	}
	echo := []pv{{0, a.PCR0}, {1, a.PCR1}, {2, a.PCR2}}
	if a.PCR8 != nil {
		echo = append(echo, pv{8, *a.PCR8})
	}
	for _, e := range echo {
		if got, ok := d.PCRs[e.i]; !ok || hex.EncodeToString(got) != e.v {
			return fail("receipt_pcr_mismatch", "the receipt's pcr%d is not the document's", e.i)
		}
	}
	oh, ok := strings.CutPrefix(r.OutputHash, "sha256:")
	var ud []byte
	if ok {
		ud, ok = unhex(oh)
	}
	if !ok || len(ud) != 32 {
		return fail("receipt_invalid", "output_hash must be sha256:<64 hex>")
	}
	if string(d.UserData) != string(ud) || d.UserData == nil {
		return fail("user_data_mismatch", "the attested user_data is not this receipt's output hash")
	}
	pk, ok := PubFromDID(a.EnclaveKey)
	if !ok {
		return fail("receipt_invalid", "enclave_key must be an ed25519 did:key")
	}
	if d.PublicKey == nil || string(d.PublicKey) != string(pk) {
		return fail("public_key_mismatch", "the attested public key is not the receipt's enclave key")
	}
	sig := []byte(nil)
	if s, ok := strings.CutPrefix(a.EnclaveSig, "ed25519:"); ok {
		sig, _ = b64(s)
	}
	if len(sig) != ed25519.SignatureSize || !ed25519.Verify(pk, ReceiptMessage(r), sig) {
		return fail("enclave_sig_invalid", "the enclave's signature over the inference does not verify")
	}
	return nil
}

func checkExpect(e Expect, d *Document) *Error {
	cmp := func(want *string, got []byte, code, what string) *Error {
		if want == nil {
			return nil
		}
		if got == nil || hex.EncodeToString(got) != *want {
			return fail(code, "the document's %s is not the expected value", what)
		}
		return nil
	}
	if e := cmp(e.UserDataHex, d.UserData, "user_data_mismatch", "user_data"); e != nil {
		return e
	}
	if e := cmp(e.PublicKeyHex, d.PublicKey, "public_key_mismatch", "public_key"); e != nil {
		return e
	}
	return cmp(e.NonceHex, d.Nonce, "nonce_mismatch", "nonce")
}
