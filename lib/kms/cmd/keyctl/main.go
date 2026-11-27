// Command keyctl derives public identifiers from AWS KMS keys and wraps the two secrets that
// must exist in process memory. It never creates, deletes, rotates or changes a KMS key and never
// prints key material; create keys with the aws CLI (see docs/kms.md).
//
//	keyctl did --key KEY
//	    did:key of an Ed25519 (ECC_NIST_EDWARDS25519) key: what the log's allowed signers list,
//	    LOG_SIGNER_DID and CHARITY_DID take. Needs kms:GetPublicKey. With --raw-b64 it prints the
//	    raw 32-byte public key in base64 instead (the contracts' log_pubkey / rules_pubkey).
//	keyctl address --key KEY --prefix me
//	    Cosmos address of a secp256k1 (ECC_SECG_P256K1) key: what the contracts' operator, admin
//	    and agent lists take. Needs kms:GetPublicKey.
//	keyctl wrap-vault-key --key KEY
//	    kms:GenerateDataKey on a symmetric key with the vault encryption context; prints only the
//	    ciphertext (GLASSBOX_VAULT_KEY_CIPHERTEXT) and discards the plaintext. Run it once.
//	keyctl wrap-charity-seed --key KEY
//	    The same for the Biscuit/charity root seed (GLASSBOX_CHARITY_SEED_CIPHERTEXT); the seed is
//	    KMS-generated and discarded. The charity DID goes to standard error.
//
// KEY is a key id, key ARN or alias. Credentials come from the default AWS chain.
package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"glassbox/lib"
	"glassbox/lib/chain"
	"glassbox/lib/kms"
)

const usage = `keyctl: read-only helpers for Glassbox's AWS KMS keys (never creates or deletes keys)

  keyctl did --key KEY [--raw-b64]          did:key of an Ed25519 KMS key (or its raw public key, base64)
  keyctl address --key KEY --prefix me      Cosmos address of a secp256k1 KMS key
  keyctl wrap-vault-key --key KEY           KMS-wrapped vault data key (ciphertext only)
  keyctl wrap-charity-seed --key KEY        KMS-wrapped charity/Biscuit root seed (ciphertext only; DID on stderr)

KEY is a key id, ARN or alias. Uses the default AWS credential chain and AWS_REGION.
`

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr, nil); err != nil {
		fmt.Fprintln(os.Stderr, "keyctl:", err)
		os.Exit(1)
	}
}

// run executes one subcommand. A nil client means the default AWS client, created only after
// the arguments have been checked.
func run(ctx context.Context, args []string, out, errOut io.Writer, kc kms.Client) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(errOut, usage)
		if len(args) == 0 {
			return errors.New("a subcommand is required")
		}
		return nil
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	fs.SetOutput(errOut)
	keyID := fs.String("key", "", "KMS key id, ARN or alias")
	prefix := fs.String("prefix", "", "bech32 address prefix (address only)")
	raw := fs.Bool("raw-b64", false, "did only: print the raw 32-byte public key in base64 (the anchor contract's log_pubkey, the treasury's rules_pubkey) instead of the DID")
	cmd := args[0]
	switch cmd {
	case "did", "address", "wrap-vault-key", "wrap-charity-seed":
	default:
		return fmt.Errorf("unknown subcommand %q (try: did, address, wrap-vault-key, wrap-charity-seed)", cmd)
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if strings.TrimSpace(*keyID) == "" {
		return errors.New("--key is required")
	}
	if cmd == "address" && strings.TrimSpace(*prefix) == "" {
		return errors.New("--prefix is required (the chain's bech32 prefix)")
	}
	if cmd != "did" && *raw {
		return errors.New("--raw-b64 only applies to did")
	}
	if cmd != "address" && *prefix != "" {
		return errors.New("--prefix only applies to address")
	}
	if kc == nil {
		var err error
		if kc, err = kms.Default(ctx); err != nil {
			return err
		}
	}
	switch cmd {
	case "did":
		k, err := kms.NewEd25519Key(ctx, kc, *keyID)
		if err != nil {
			return err
		}
		if *raw {
			fmt.Fprintln(out, base64.StdEncoding.EncodeToString(k.Public()))
			break
		}
		fmt.Fprintln(out, lib.DIDFromPub(k.Public()))
	case "address":
		k, err := kms.NewSecp256k1Key(ctx, kc, *keyID)
		if err != nil {
			return err
		}
		addr, err := chain.AddressFromPubKey(*prefix, k.PubKey())
		if err != nil {
			return err
		}
		fmt.Fprintln(out, addr)
	case "wrap-vault-key":
		ct, pt, err := wrap(ctx, kc, *keyID, lib.VaultEncryptionContext())
		if err != nil {
			return err
		}
		zero(pt)
		fmt.Fprintln(out, ct)
	case "wrap-charity-seed":
		ct, pt, err := wrap(ctx, kc, *keyID, lib.CharityEncryptionContext())
		if err != nil {
			return err
		}
		did := lib.DIDFromPub(ed25519.NewKeyFromSeed(pt).Public().(ed25519.PublicKey))
		zero(pt)
		fmt.Fprintln(out, ct)
		fmt.Fprintln(errOut, "charity DID:", did)
	}
	return nil
}

// wrap asks KMS for a fresh 32-byte data key under the encryption context and returns the
// base64 ciphertext and the plaintext (the caller discards it; it is never printed).
func wrap(ctx context.Context, kc kms.Client, keyID string, ec map[string]string) (string, []byte, error) {
	pt, ct, err := kc.GenerateDataKey(ctx, keyID, 32, ec)
	if err != nil {
		return "", nil, err
	}
	if len(pt) != 32 || len(ct) == 0 {
		zero(pt)
		return "", nil, errors.New("KMS returned an unexpected data key")
	}
	return base64.StdEncoding.EncodeToString(ct), pt, nil
}

func zero(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
