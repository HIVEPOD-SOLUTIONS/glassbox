package attesttest

import (
	"encoding/base64"
	"encoding/hex"
	"time"

	"glassbox/lib"
	"glassbox/lib/attest"
)

// Inference is one synthetic enclave run: a document, the receipt that goes with it and the policy
// a manifest would publish for the enclave image.
type Inference struct {
	Document []byte
	Receipt  attest.Receipt
	Policy   attest.Policy
}

// BuildInference has the enclave sign (model, input, output) and the synthetic NSM attest the
// output. Mutate may alter the document options (a fault to inject). The receipt's attestation
// echoes the document's PCRs, and the policy allows exactly that image for maxAge seconds.
func BuildInference(p *PKI, e *Enclave, ts time.Time, modelDigest, inputHash string, output []byte, mutate func(*DocOptions)) Inference {
	outHash := "sha256:" + hex.EncodeToString(OutputHashRaw(output))
	o := DocOptions{TimestampMS: uint64(ts.UnixMilli()), PublicKey: e.Pub, UserData: OutputHashRaw(output)}
	if mutate != nil {
		mutate(&o)
	}
	doc := p.Build(o)
	pcrs := o.PCRs
	if pcrs == nil {
		pcrs = DefaultPCRs()
	}
	r := attest.Receipt{ModelDigest: modelDigest, InputHash: inputHash, OutputHash: outHash}
	sig := ed25519Sign(e, attest.ReceiptMessage(r))
	r.Attestation = attest.Attestation{
		Type: "aws-nitro", Digest: attest.DigestOf(doc), EnclaveKey: lib.DIDFromPub(e.Pub),
		EnclaveSig: "ed25519:" + base64.StdEncoding.EncodeToString(sig),
		PCR0:       hex.EncodeToString(pcrs[0]), PCR1: hex.EncodeToString(pcrs[1]), PCR2: hex.EncodeToString(pcrs[2]),
	}
	pol := attest.Policy{Type: "aws-nitro", PCR0: r.Attestation.PCR0, PCR1: r.Attestation.PCR1, PCR2: r.Attestation.PCR2, MaxAgeSeconds: 3600}
	return Inference{Document: doc, Receipt: r, Policy: pol}
}

func ed25519Sign(e *Enclave, msg []byte) []byte {
	return signEd(e.Priv, msg)
}
