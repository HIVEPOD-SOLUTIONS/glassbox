package attest

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha512"
	"crypto/x509"
	"fmt"
)

// Extensions this verifier understands, so they may be critical: basicConstraints, keyUsage,
// subjectKeyIdentifier, authorityKeyIdentifier, extendedKeyUsage.
var knownCritical = map[string]bool{"2.5.29.19": true, "2.5.29.15": true, "2.5.29.14": true, "2.5.29.35": true, "2.5.29.37": true}

type parsedCert struct {
	c   *x509.Certificate
	key *ecdsa.PublicKey
}

func label(i, n int) string {
	switch {
	case i == 0:
		return "root certificate"
	case i == n-1:
		return "leaf certificate"
	}
	return fmt.Sprintf("intermediate certificate %d", i)
}

func parseCert(der []byte, what string) (*parsedCert, *Error) {
	c, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fail("cert_parse", "%s: %v", what, err)
	}
	pk, ok := c.PublicKey.(*ecdsa.PublicKey)
	if !ok || pk.Curve != elliptic.P384() {
		return nil, fail("chain_alg", "%s: public key is not ECDSA P-384", what)
	}
	if c.SignatureAlgorithm != x509.ECDSAWithSHA384 {
		return nil, fail("chain_alg", "%s: signature algorithm is not ecdsa-with-SHA384", what)
	}
	return &parsedCert{c, pk}, nil
}

// verifyChain validates [root] + cabundle[1..] + [leaf] against the pinned roots (DER) at now
// (Unix seconds) and returns the leaf. The rules are those of the Rust crate; see chain.rs.
func verifyChain(roots [][]byte, cabundle [][]byte, leaf []byte, now int64) (*parsedCert, *Error) {
	ders := append(append([][]byte{}, cabundle...), leaf)
	n := len(ders)
	certs := make([]*parsedCert, n)
	for i, d := range ders {
		pc, e := parseCert(d, label(i, n))
		if e != nil {
			return nil, e
		}
		certs[i] = pc
	}
	found := false
	for _, r := range roots {
		if bytes.Equal(r, ders[0]) {
			found = true
		}
	}
	if !found {
		return nil, fail("chain_root_mismatch", "the document's first CA certificate is not the pinned AWS Nitro root")
	}
	for i, pc := range certs {
		c, what := pc.c, label(i, n)
		if now < c.NotBefore.Unix() {
			return nil, fail("chain_not_yet_valid", "%s is not valid yet", what)
		}
		if now > c.NotAfter.Unix() {
			return nil, fail("chain_expired", "%s has expired", what)
		}
		for _, e := range c.Extensions {
			if e.Critical && !knownCritical[e.Id.String()] {
				return nil, fail("chain_critical_extension", "%s has an unknown critical extension %s", what, e.Id)
			}
		}
		if i < n-1 {
			if !c.BasicConstraintsValid {
				return nil, fail("chain_not_ca", "%s has no basicConstraints", what)
			}
			if !c.IsCA {
				return nil, fail("chain_not_ca", "%s is not a CA", what)
			}
			if c.KeyUsage != 0 && c.KeyUsage&x509.KeyUsageCertSign == 0 {
				return nil, fail("chain_key_usage", "%s may not sign certificates", what)
			}
			if c.MaxPathLen > 0 || (c.MaxPathLen == 0 && c.MaxPathLenZero) {
				if below := n - 2 - i; below > c.MaxPathLen {
					return nil, fail("chain_path_len", "%s allows %d CAs below it, the chain has %d", what, c.MaxPathLen, below)
				}
			}
		} else {
			if c.BasicConstraintsValid && c.IsCA {
				return nil, fail("chain_not_ca", "leaf certificate is a CA (it must be an end-entity certificate)")
			}
			if c.KeyUsage != 0 && c.KeyUsage&x509.KeyUsageDigitalSignature == 0 {
				return nil, fail("chain_key_usage", "leaf certificate may not make digital signatures")
			}
		}
		if i > 0 {
			h := sha512.Sum384(c.RawTBSCertificate)
			if !ecdsa.VerifyASN1(certs[i-1].key, h[:], c.Signature) {
				return nil, fail("chain_signature", "%s is not signed by the certificate above it", what)
			}
		}
	}
	return certs[n-1], nil
}
