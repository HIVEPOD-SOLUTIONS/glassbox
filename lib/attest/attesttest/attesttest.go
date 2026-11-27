// Package attesttest builds SYNTHETIC AWS-Nitro-shaped attestation documents signed by a test
// certificate authority. It exists so the verifiers, the API and the browser can be exercised end
// to end without AWS. Nothing here is, or can be mistaken for, a real attestation: documents it
// makes chain to a test root that production builds never trust (see TestRootEnv in package attest).
package attesttest

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"crypto/x509/pkix"
	_ "embed"
	"encoding/asn1"
	"encoding/pem"
	"fmt"
	"math/big"
	"time"

	"github.com/fxamacker/cbor/v2"
)

//go:embed testroot.crt
var testRootPEM []byte

// TestRootPEM is the committed, deterministic test root certificate ("Glassbox TEST root, not AWS").
func TestRootPEM() string { return string(testRootPEM) }

// testRootKey derives the test root's private key from a fixed seed. It is public on purpose: the
// root only ever signs synthetic chains, and the API refuses it unless ATTEST_TEST_ROOT_PEM is set
// outside production.
func testRootKey() *ecdsa.PrivateKey { return deriveKey("glassbox-attest-test-root-v1") }

func deriveKey(label string) *ecdsa.PrivateKey {
	h := sha512.Sum512([]byte(label))
	c := elliptic.P384()
	n := new(big.Int).Sub(c.Params().N, big.NewInt(1))
	d := new(big.Int).SetBytes(h[:])
	d.Mod(d, n).Add(d, big.NewInt(1))
	k := &ecdsa.PrivateKey{D: d}
	k.PublicKey.Curve = c
	k.PublicKey.X, k.PublicKey.Y = c.ScalarBaseMult(d.FillBytes(make([]byte, 48)))
	return k
}

// RootTemplate is the (unsigned) test root certificate, used once to create testroot.crt.
func RootTemplate() *x509.Certificate {
	return &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "glassbox.test-enclaves-root (SYNTHETIC, NOT AWS)", Organization: []string{"Glassbox test"}},
		NotBefore:             time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:              time.Date(2120, 1, 1, 0, 0, 0, 0, time.UTC),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		SignatureAlgorithm:    x509.ECDSAWithSHA384,
	}
}

// MakeTestRoot creates the PEM that is committed as testroot.crt (run once; signatures are random).
func MakeTestRoot() (string, error) {
	k := testRootKey()
	t := RootTemplate()
	der, err := x509.CreateCertificate(rand.Reader, t, t, &k.PublicKey, k)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), nil
}

// PKIOptions shape a synthetic chain. The zero value is a valid chain: test root, one intermediate,
// a leaf valid from Now-1h for ten years.
type PKIOptions struct {
	Now             time.Time // default: now
	Intermediates   int       // 0 means 1; use NoIntermediates for none
	NoIntermediates bool      // chain is root -> leaf
	FreshRoot       bool      // use a random root instead of the committed test root ("wrong root")
	LeafNotBefore   time.Time
	LeafNotAfter    time.Time
	LeafIsCA        bool
	LeafCritical    bool // add an unknown critical extension to the leaf
	MidNotCA        bool // the first intermediate lacks CA basicConstraints
	MidNoCertSign   bool // the first intermediate's keyUsage lacks keyCertSign
	LeafNoSig       bool // leaf keyUsage lacks digitalSignature
	LeafP256        bool // the leaf key is P-256, not P-384
	MidPathLen0     bool // first intermediate has pathLen 0 (with 2+ intermediates this is a violation)
}

// PKI is a synthetic chain and the leaf key that signs documents.
type PKI struct {
	RootDER  []byte
	RootPEM  string
	CABundle [][]byte // [root, intermediates...]
	LeafDER  []byte
	LeafKey  *ecdsa.PrivateKey
	OtherKey *ecdsa.PrivateKey // an unrelated key, for "wrong signer"
}

func newKey() *ecdsa.PrivateKey {
	k, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		panic(err)
	}
	return k
}

var serial int64 = 100

func sign(tmpl, parent *x509.Certificate, pub *ecdsa.PublicKey, parentKey *ecdsa.PrivateKey) []byte {
	serial++
	tmpl.SerialNumber = big.NewInt(serial)
	tmpl.SignatureAlgorithm = x509.ECDSAWithSHA384
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, pub, parentKey)
	if err != nil {
		panic(err)
	}
	return der
}

// NewPKI builds a chain. It panics on failure: it is test support.
func NewPKI(o PKIOptions) *PKI {
	now := o.Now
	if now.IsZero() {
		now = time.Now()
	}
	var rootKey *ecdsa.PrivateKey
	var rootDER []byte
	var rootCert *x509.Certificate
	if o.FreshRoot {
		rootKey = newKey()
		t := RootTemplate()
		t.Subject.CommonName = "glassbox.test-other-root (SYNTHETIC)"
		rootDER = sign(t, t, &rootKey.PublicKey, rootKey)
	} else {
		rootKey = testRootKey()
		b, _ := pem.Decode(testRootPEM)
		rootDER = b.Bytes
	}
	rootCert, _ = x509.ParseCertificate(rootDER)
	p := &PKI{RootDER: rootDER, RootPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: rootDER})), OtherKey: newKey()}
	p.CABundle = [][]byte{rootDER}

	parent, parentKey := rootCert, rootKey
	n := o.Intermediates
	if n == 0 {
		n = 1
	}
	if o.NoIntermediates {
		n = 0
	}
	for i := 0; i < n; i++ {
		k := newKey()
		t := &x509.Certificate{
			Subject:               pkix.Name{CommonName: fmt.Sprintf("glassbox.test-intermediate-%d (SYNTHETIC)", i+1)},
			NotBefore:             now.Add(-24 * time.Hour),
			NotAfter:              now.Add(24 * 365 * 10 * time.Hour),
			IsCA:                  !(o.MidNotCA && i == 0),
			BasicConstraintsValid: true,
			KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		}
		if o.MidNoCertSign && i == 0 {
			t.KeyUsage = x509.KeyUsageCRLSign
		}
		if o.MidPathLen0 && i == 0 {
			t.MaxPathLen, t.MaxPathLenZero = 0, true
		}
		der := sign(t, parent, &k.PublicKey, parentKey)
		p.CABundle = append(p.CABundle, der)
		parent, _ = x509.ParseCertificate(der)
		parentKey = k
	}

	p.LeafKey = newKey()
	if o.LeafP256 {
		p.LeafKey, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	}
	nb, na := o.LeafNotBefore, o.LeafNotAfter
	if nb.IsZero() {
		nb = now.Add(-time.Hour)
	}
	if na.IsZero() {
		na = now.Add(24 * 365 * 10 * time.Hour)
	}
	lt := &x509.Certificate{
		Subject:               pkix.Name{CommonName: "i-0synthetic0000000.enclave (SYNTHETIC)"},
		NotBefore:             nb,
		NotAfter:              na,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  o.LeafIsCA,
	}
	if o.LeafNoSig {
		lt.KeyUsage = x509.KeyUsageKeyEncipherment
	}
	if o.LeafIsCA {
		lt.KeyUsage |= x509.KeyUsageCertSign
	}
	if o.LeafCritical {
		lt.ExtraExtensions = []pkix.Extension{{Id: asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 99999, 1}, Critical: true, Value: []byte{0x05, 0x00}}}
	}
	p.LeafDER = sign(lt, parent, &p.LeafKey.PublicKey, parentKey)
	return p
}

// DocOptions describe the document. Zero values mean a normal Nitro-shaped document.
type DocOptions struct {
	ModuleID    string
	TimestampMS uint64
	PCRs        map[uint8][]byte
	PublicKey   []byte
	UserData    []byte
	Nonce       []byte
	Digest      string // default "SHA384"
	Alg         int64  // default -35
	NoTag       bool   // emit the COSE_Sign1 untagged
	SignWith    *ecdsa.PrivateKey
	// Mutate may change the payload map before encoding.
	Mutate func(map[string]any)
	// TamperPayload flips a byte inside the signed payload after signing.
	TamperPayload bool
}

// PCR returns 48 deterministic bytes for a label, for tests.
func PCR(label string) []byte {
	h := sha512.Sum384([]byte(label))
	return h[:]
}

// DefaultPCRs are three measured PCRs (0,1,2) plus PCR8 and the zero PCRs the way a real Nitro
// enclave reports them (PCR3 to PCR7 and above are zero or application-specific).
func DefaultPCRs() map[uint8][]byte {
	return map[uint8][]byte{0: PCR("image"), 1: PCR("kernel"), 2: PCR("app"), 3: make([]byte, 48), 4: PCR("instance"), 8: PCR("signing-cert")}
}

var encMode, _ = cbor.CanonicalEncOptions().EncMode()

// Build produces a COSE_Sign1 attestation document signed by the leaf key.
func (p *PKI) Build(o DocOptions) []byte {
	if o.ModuleID == "" {
		o.ModuleID = "i-0synthetic0000000-enc0synthetic00000000"
	}
	if o.TimestampMS == 0 {
		o.TimestampMS = uint64(time.Now().UnixMilli())
	}
	if o.PCRs == nil {
		o.PCRs = DefaultPCRs()
	}
	if o.Digest == "" {
		o.Digest = "SHA384"
	}
	if o.Alg == 0 {
		o.Alg = -35
	}
	pcrs := map[uint64][]byte{}
	for k, v := range o.PCRs {
		pcrs[uint64(k)] = v
	}
	payload := map[string]any{
		"module_id": o.ModuleID, "digest": o.Digest, "timestamp": o.TimestampMS, "pcrs": pcrs,
		"certificate": p.LeafDER, "cabundle": p.CABundle,
		"public_key": nilIfEmpty(o.PublicKey), "user_data": nilIfEmpty(o.UserData), "nonce": nilIfEmpty(o.Nonce),
	}
	if o.Mutate != nil {
		o.Mutate(payload)
	}
	pb, err := encMode.Marshal(payload)
	must(err)
	prot, err := encMode.Marshal(map[int]int64{1: o.Alg})
	must(err)

	key := o.SignWith
	if key == nil {
		key = p.LeafKey
	}
	h := sha512.Sum384(sigStructure(prot, pb))
	r, s, err := ecdsa.Sign(rand.Reader, key, h[:])
	must(err)
	sig := append(r.FillBytes(make([]byte, 48)), s.FillBytes(make([]byte, 48))...)

	if o.TamperPayload {
		// Flip a byte inside the first PCR value (a 48-byte string) without changing any length.
		i := indexOf(pb, o.PCRs[0])
		pb = append([]byte{}, pb...)
		pb[i+5] ^= 0xff
	}
	arr := []any{prot, map[int]int{}, pb, sig}
	var out []byte
	if o.NoTag {
		out, err = encMode.Marshal(arr)
	} else {
		out, err = encMode.Marshal(cbor.Tag{Number: 18, Content: arr})
	}
	must(err)
	return out
}

func nilIfEmpty(b []byte) any {
	if b == nil {
		return nil
	}
	return b
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func indexOf(hay, needle []byte) int {
	for i := 0; i+len(needle) <= len(hay); i++ {
		if string(hay[i:i+len(needle)]) == string(needle) {
			return i
		}
	}
	panic("needle not found")
}

func sigStructure(protected, payload []byte) []byte {
	out, err := encMode.Marshal([]any{"Signature1", protected, []byte{}, payload})
	must(err)
	return out
}

// Enclave simulates the enclave's ed25519 identity.
type Enclave struct {
	Pub  ed25519.PublicKey
	Priv ed25519.PrivateKey
}

// NewEnclave makes a fresh enclave key.
func NewEnclave() *Enclave {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	must(err)
	return &Enclave{pub, priv}
}

// OutputHashRaw is the 32-byte SHA-256 of an output (the attested user_data).
func OutputHashRaw(output []byte) []byte {
	h := sha256.Sum256(output)
	return h[:]
}

func signEd(k ed25519.PrivateKey, msg []byte) []byte { return ed25519.Sign(k, msg) }
