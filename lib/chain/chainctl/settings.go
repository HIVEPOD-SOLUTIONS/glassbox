package chainctl

import (
	"errors"
	"flag"
	"fmt"

	"glassbox/lib/chain"
)

// settingsUsage documents the commands added with the upgradable settings, the ME ID policy and migrate.
const settingsUsage = `
Treasury settings that used to be fixed at deploy (same admin key rules and environment as above):

  chainctl treasury update-pausers [--add A,B] [--remove C]     (admin, immediate: a pauser can only stop payments)
  chainctl treasury propose-reserve --address ADDR              (effective after sweep_delay_secs)
  chainctl treasury apply-reserve | cancel-reserve              (apply: anyone, once due)
  chainctl treasury propose-delays --delay-secs N --sweep-delay-secs N
                                                                (shortening a delay waits the current longer delay; lengthening waits delay_secs)
  chainctl treasury apply-delays | cancel-delays
  chainctl treasury propose-me-id-policy --require true|false --min-kyc N [--regions a,b]   (N: 0 to 5; effective after delay_secs)
  chainctl treasury apply-me-id-policy | cancel-me-id-policy

Upgrading a contract (signs with the admin key; the sender must be the CosmWasm admin set when it was instantiated,
which with a multisig deployment is the multisig itself: use "multisig propose --migrate-contract" instead):

  chainctl update-admin --contract ADDR --new-admin ADDR --confirm-new-admin ADDR        (irreversible: the CosmWasm admin hands the right to migrate the contract to another account, which must be a contract, normally the multisig; signed by the CURRENT CosmWasm admin)
  chainctl migrate --contract ADDR --code-id N --code-sha256 HEX --msg-file F     (F: the MigrateMsg JSON, "{}" today; the code id must already be stored and HEX, the sha256 of its wasm, must equal the checksum the chain recorded for it: a migrate bypasses every delay)
`

func init() {
	add := func(name string, f func(fs *flag.FlagSet) func(string) ([]byte, error)) {
		adminCmds["treasury "+name] = adminCmd{"treasury", name, f}
	}
	add("update-pausers", listCmd(chain.TreasuryUpdatePausersMsg))
	add("propose-reserve", func(fs *flag.FlagSet) func(string) ([]byte, error) {
		a := fs.String("address", "", "chain address of the new reserve (the only address a sweep may pay)")
		return func(prefix string) ([]byte, error) {
			if err := checkAddress(*a, prefix); err != nil {
				return nil, fmt.Errorf("--address: %w", err)
			}
			return chain.ProposeReserveMsg(*a)
		}
	})
	add("apply-reserve", none(chain.ApplyReserveMsg))
	add("cancel-reserve", none(chain.CancelReserveMsg))
	add("propose-delays", func(fs *flag.FlagSet) func(string) ([]byte, error) {
		d := fs.String("delay-secs", "", "new delay for rules-key, rate, cap-raising and ME ID policy changes, in seconds (required)")
		sd := fs.String("sweep-delay-secs", "", "new delay for sweeps and reserve changes, in seconds (required)")
		return func(string) ([]byte, error) {
			if *d == "" || *sd == "" {
				return nil, errors.New("--delay-secs and --sweep-delay-secs are both required (no defaults); repeat the one you do not want to change")
			}
			dv, err := parseSecs("--delay-secs", *d)
			if err != nil {
				return nil, err
			}
			sv, err := parseSecs("--sweep-delay-secs", *sd)
			if err != nil {
				return nil, err
			}
			return chain.ProposeDelaysMsg(dv, sv)
		}
	})
	add("apply-delays", none(chain.ApplyDelaysMsg))
	add("cancel-delays", none(chain.CancelDelaysMsg))
	add("propose-me-id-policy", func(fs *flag.FlagSet) func(string) ([]byte, error) {
		req := fs.String("require", "", "true: Pay requires the recipient's ME ID; false: it does not (required)")
		kyc := fs.String("min-kyc", "", "minimum KYC level 0 to 5 (required)")
		regions := fs.String("regions", "", "comma-separated Hub region ids the treasury pays (e.g. me_earth,kenya); omit for any region. Proposing without it clears the current list")
		return func(string) ([]byte, error) {
			var r bool
			switch *req {
			case "true":
				r = true
			case "false":
			default:
				return nil, errors.New("--require must be true or false")
			}
			if *kyc == "" {
				return nil, errors.New("--min-kyc is required (0 to 5)")
			}
			k, err := parseSecs("--min-kyc", *kyc)
			if err != nil || k > chain.MaxKYC {
				return nil, fmt.Errorf("--min-kyc must be a whole number from 0 to %d", chain.MaxKYC)
			}
			rs, err := chain.ParseRegions(*regions)
			if err != nil {
				return nil, fmt.Errorf("--regions: %w", err)
			}
			return chain.ProposeMeIDPolicyRegionsMsg(r, uint8(k), rs)
		}
	})
	add("apply-me-id-policy", none(chain.ApplyMeIDPolicyMsg))
	add("cancel-me-id-policy", none(chain.CancelMeIDPolicyMsg))
}
