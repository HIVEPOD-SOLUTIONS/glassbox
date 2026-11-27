package attest

// Explain turns an error code into a plain-language sentence for a person. The web app has the
// same table (web/src/lib/attest.ts); a test keeps the two in step.
func Explain(code string) string {
	if s, ok := explanations[code]; ok {
		return s
	}
	return "the attestation could not be verified"
}

var explanations = map[string]string{
	"bad_request":              "the request was malformed",
	"cbor_malformed":           "the attestation document is not valid CBOR (it is damaged or cut short)",
	"cose_malformed":           "the attestation document is not a COSE_Sign1 signed message",
	"cose_alg":                 "the attestation document is not signed with ES384, which AWS Nitro uses",
	"doc_malformed":            "the attestation document is missing a required field or has one of the wrong type",
	"doc_digest":               "the attestation document does not use SHA-384 for its measurements",
	"doc_timestamp":            "the attestation document has no valid timestamp",
	"doc_pcrs":                 "the attestation document's measurements (PCRs) are malformed",
	"doc_field_size":           "a field of the attestation document is larger than AWS Nitro allows",
	"cert_parse":               "a certificate in the attestation document cannot be read",
	"chain_root_mismatch":      "the document's certificate chain does not start at the AWS Nitro root certificate, so it was not issued by AWS",
	"chain_alg":                "a certificate in the chain does not use ECDSA P-384 with SHA-384",
	"chain_expired":            "a certificate in the chain had expired when the document was checked",
	"chain_not_yet_valid":      "a certificate in the chain was not yet valid when the document was checked",
	"chain_critical_extension": "a certificate has a critical extension this verifier does not understand",
	"chain_not_ca":             "a certificate in the chain is not allowed to act as a certificate authority (or the signing certificate is one)",
	"chain_key_usage":          "a certificate in the chain is not allowed to be used this way",
	"chain_path_len":           "the certificate chain is longer than the certificates above it allow",
	"chain_signature":          "a certificate in the chain was not signed by the certificate above it",
	"cose_signature_invalid":   "the attestation document's signature does not verify against its certificate: it was altered or not signed by the enclave platform",
	"timestamp_future":         "the attestation document is dated in the future",
	"policy_type":              "the model manifest asks for an attestation type this verifier does not support",
	"policy_invalid":           "the model manifest's attestation policy is malformed",
	"pcr_missing":              "the attestation document does not report a measurement the manifest requires",
	"pcr_mismatch":             "the enclave image's measurement is not the one the model manifest allows",
	"stale":                    "the attestation document is older than the model manifest allows",
	"receipt_type":             "the receipt's attestation is not an aws-nitro attestation",
	"receipt_invalid":          "the receipt's attestation fields are malformed",
	"receipt_digest_mismatch":  "the receipt refers to a different attestation document than the one supplied",
	"receipt_pcr_mismatch":     "the measurements written in the receipt are not those in the attestation document",
	"user_data_mismatch":       "the attestation document does not attest this receipt's output",
	"public_key_mismatch":      "the attestation document is not for the enclave key that signed this receipt",
	"nonce_mismatch":           "the attestation document's nonce is not the expected one",
	"enclave_sig_invalid":      "the enclave's signature over this model call does not verify",
	"root_pin_failed":          "the trust root built into this verifier does not match the fingerprint AWS publishes",
}
