package attest

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// TestRootEnv names the only switch that makes a verifier trust a root other than the pinned AWS
// Nitro root. It is for tests and local development. It REPLACES the AWS root (it does not add to
// it), it is refused when GLASSBOX_ENV is production or prod or keys come from AWS KMS, and
// without it every verifier uses the pinned AWS root.
const TestRootEnv = "ATTEST_TEST_ROOT_PEM"

// Roots is the trust anchor a verifier is configured with.
type Roots struct {
	DER  []byte
	PEM  string // the PEM to pass as Request.RootPEM; empty for the pinned AWS root
	Test bool   // true only when the test root was enabled explicitly
}

// SHA256 is the hex SHA-256 of the root certificate.
func (r Roots) SHA256() string {
	s := sha256.Sum256(r.DER)
	return hex.EncodeToString(s[:])
}

// RootsFromEnv returns the pinned AWS root unless ATTEST_TEST_ROOT_PEM is set. Setting it in a
// production environment is an error, not a silent fallback: a service must refuse to start.
func RootsFromEnv(getenv func(string) string) (Roots, error) {
	pemText := strings.TrimSpace(getenv(TestRootEnv))
	if pemText == "" {
		der, err := PinnedRootDER()
		if err != nil {
			return Roots{}, err
		}
		return Roots{DER: der}, nil
	}
	env := strings.ToLower(strings.TrimSpace(getenv("GLASSBOX_ENV")))
	if env == "production" || env == "prod" || strings.EqualFold(getenv("GLASSBOX_KEY_PROVIDER"), "aws-kms") {
		return Roots{}, fmt.Errorf("%s is set but this is a production environment (GLASSBOX_ENV=%q, GLASSBOX_KEY_PROVIDER=%q): a test attestation root must never be trusted here; unset it", TestRootEnv, getenv("GLASSBOX_ENV"), getenv("GLASSBOX_KEY_PROVIDER"))
	}
	der, err := PEMToDER([]byte(pemText))
	if err != nil {
		return Roots{}, fmt.Errorf("%s is not a PEM certificate", TestRootEnv)
	}
	return Roots{DER: der, PEM: pemText, Test: true}, nil
}
