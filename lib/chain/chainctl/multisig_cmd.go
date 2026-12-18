package chainctl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"

	"glassbox/lib/chain"
)

const multisigUsage = `
The multisig that holds the admin authority (deployed by "deploy" when deploy.json has a "multisig" section). The signing key
is a MEMBER's key (ME_ADMIN_KMS_KEY or ME_ADMIN_KEY_HEX); the contract is --contract or ME_MULTISIG_CONTRACT. Every command
prints the transaction hash once the chain reports it included; status only reads.

  chainctl multisig propose --contract ADDR --execute-contract ADDR --msg-file F [--title T] [--description D]
        propose that the multisig execute F (the target contract's ExecuteMsg JSON, e.g. {"pause":{}}) on ADDR.
        Your own vote counts as a yes. Prints the hash, then proposal_id=N.
  chainctl multisig propose --contract ADDR --migrate-contract ADDR --code-id N --code-sha256 HEX --msg-file F
        propose that the multisig migrate ADDR to a stored code id (the multisig must be its CosmWasm admin).
        HEX is the sha256 of that code's wasm; the chain's recorded checksum for N must equal it.
  chainctl multisig propose --contract ADDR --update-admin-contract ADDR --new-admin ADDR --confirm-new-admin ADDR
        propose that the multisig hand the CosmWasm admin of a contract (the right to migrate it to any code) to a new account, normally
        a new multisig. IRREVERSIBLE once executed: only the new admin can ever change it again. The multisig must be that contract's
        current CosmWasm admin, the new admin must be a contract on the chain, and --confirm-new-admin must repeat it exactly.
  chainctl multisig vote    --contract ADDR --proposal N --vote yes|no|abstain|veto
  chainctl multisig execute --contract ADDR --proposal N      (anyone may send it once the proposal has passed)
        vote and execute first read the proposal from the multisig and print what it does; if it cannot be read, nothing is sent.
  chainctl multisig close   --contract ADDR --proposal N      (anyone, once an unpassed proposal has expired)
  chainctl multisig status  --contract ADDR [--proposal N]    (threshold, members and recent proposals; or one proposal and its votes)
`

// runMultisig handles the "multisig" command group.
func runMultisig(ctx context.Context, args []string, getenv func(string) string, out, errOut io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(errOut, usage, multisigUsage)
		if len(args) == 0 {
			return errors.New("multisig needs a subcommand")
		}
		return flag.ErrHelp
	}
	sub, rest := args[0], args[1:]
	fs := flag.NewFlagSet("chainctl multisig "+sub, flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, multisigUsage) }
	contract := fs.String("contract", "", "address of the multisig (default: ME_MULTISIG_CONTRACT)")
	yes := yesFlag(fs) // status only reads and ignores it
	var (
		execContract, migrateContract, msgFile, title, desc, voteStr, codeSHA *string
		updateContract, newAdmin, confirmAdmin                                *string
		codeID, proposal                                                      *uint64
	)
	switch sub {
	case "propose":
		execContract = fs.String("execute-contract", "", "contract the multisig will execute the message on")
		migrateContract = fs.String("migrate-contract", "", "contract the multisig will migrate")
		codeID = fs.Uint64("code-id", 0, "with --migrate-contract: the code id to migrate to")
		codeSHA = fs.String("code-sha256", "", "with --migrate-contract: sha256 (64 hex) the code id must hold on chain; required")
		updateContract = fs.String("update-admin-contract", "", "contract whose CosmWasm admin the multisig will hand to --new-admin")
		newAdmin = fs.String("new-admin", "", "with --update-admin-contract: the new CosmWasm admin (a contract, normally a new multisig); never empty")
		confirmAdmin = fs.String("confirm-new-admin", "", "with --update-admin-contract: the new admin again; must equal --new-admin (the handover cannot be undone)")
		msgFile = fs.String("msg-file", "", "file with the JSON message (ExecuteMsg, or MigrateMsg with --migrate-contract)")
		title = fs.String("title", "", "proposal title (default: names the action and the contract)")
		desc = fs.String("description", "", "proposal description (default: the exact message)")
	case "vote":
		proposal = fs.Uint64("proposal", 0, "proposal id")
		voteStr = fs.String("vote", "", "yes, no, abstain or veto")
	case "execute", "close":
		proposal = fs.Uint64("proposal", 0, "proposal id")
	case "status":
		proposal = fs.Uint64("proposal", 0, "show this proposal and its votes (default: the multisig's recent proposals)")
	default:
		fmt.Fprint(errOut, usage, multisigUsage)
		return fmt.Errorf("unknown subcommand multisig %q", sub)
	}
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	addr := strings.TrimSpace(*contract)
	if addr == "" {
		addr = strings.TrimSpace(getenv("ME_MULTISIG_CONTRACT"))
	}
	if addr == "" {
		return errors.New("--contract (or ME_MULTISIG_CONTRACT) is required")
	}
	proposalSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "proposal" {
			proposalSet = true
		}
	})

	if sub == "status" {
		return multisigStatus(ctx, addr, *proposal, proposalSet, getenv, out)
	}

	cfg, err := adminChainConfig(getenv)
	if err != nil {
		return err
	}
	if err := checkAddress(addr, cfg.Bech32Prefix); err != nil {
		return fmt.Errorf("--contract: %w", err)
	}
	client, err := chain.NewClient(cfg)
	if err != nil {
		return fmt.Errorf("chain configuration: %w", err)
	}
	var msg []byte
	var planLines []string // what the vote or execute is about, read from the multisig
	switch sub {
	case "propose":
		msg, err = buildProposal(ctx, client, cfg.Bech32Prefix, addr, *execContract, *migrateContract, *codeID, *codeSHA, *msgFile, *title, *desc, updateAdminArgs{*updateContract, *newAdmin, *confirmAdmin}, errOut)
	case "vote":
		if *proposal == 0 {
			return errors.New("--proposal is required (ids start at 1)")
		}
		msg, err = chain.MultisigVoteMsg(*proposal, *voteStr)
		if *voteStr == "" {
			err = errors.New("--vote is required: yes, no, abstain or veto")
		}
		if err == nil {
			planLines, err = proposalPlan(ctx, client, addr, *proposal, sub)
		}
	case "execute", "close":
		if *proposal == 0 {
			return errors.New("--proposal is required (ids start at 1)")
		}
		if sub == "execute" {
			msg, err = chain.MultisigExecuteMsg(*proposal)
			if err == nil {
				planLines, err = proposalPlan(ctx, client, addr, *proposal, sub)
			}
		} else {
			msg, err = chain.MultisigCloseMsg(*proposal)
		}
	}
	if err != nil {
		return err
	}
	lines := append([]string{"contract: " + addr, "action:   multisig " + sub + " " + string(msg)}, planLines...)
	if err := gateSend(ctx, client, cfg, getenv, *yes, errOut, lines...); err != nil {
		return err
	}
	r, err := client.ExecuteTx(ctx, addr, msg, nil)
	if err != nil {
		return fmt.Errorf("multisig %s: %w", sub, err)
	}
	fmt.Fprintln(out, r.Hash)
	if sub == "propose" {
		if id, ok := r.Attr("wasm", "proposal_id"); ok {
			fmt.Fprintf(out, "proposal_id=%s\n", id)
		}
	}
	return nil
}

// updateAdminArgs are the flags of a proposal that hands a contract's CosmWasm admin to another account.
type updateAdminArgs struct{ contract, newAdmin, confirm string }

// buildUpdateAdminProposal checks everything that can be checked before the multisig is asked to give up a contract: both addresses are
// valid, the new admin is repeated exactly and is a contract on this chain (an account nobody controls would make the contract
// unmigratable for good), it is not the multisig itself, and the multisig really is the contract's CosmWasm admin now (else the
// proposal would pass a vote and then fail to execute).
func buildUpdateAdminProposal(ctx context.Context, client *chain.Client, prefix, multisig string, u updateAdminArgs, title, desc string, errOut io.Writer) ([]byte, error) {
	if err := checkAddress(u.contract, prefix); err != nil {
		return nil, fmt.Errorf("--update-admin-contract: %w", err)
	}
	if err := checkAddress(u.newAdmin, prefix); err != nil {
		return nil, fmt.Errorf("--new-admin: %w", err)
	}
	if u.confirm != u.newAdmin {
		return nil, errors.New("--confirm-new-admin must equal --new-admin exactly: the handover cannot be undone")
	}
	if u.newAdmin == multisig {
		return nil, errors.New("--new-admin is the multisig that is proposing: that changes nothing")
	}
	if u.newAdmin == u.contract {
		return nil, errors.New("--new-admin is the contract itself, which can never sign for it")
	}
	if _, err := client.ContractInfo(ctx, u.newAdmin); err != nil {
		return nil, fmt.Errorf("--new-admin is not a contract on this chain (the new admin must be a multisig contract): %w", err)
	}
	info, err := client.ContractInfo(ctx, u.contract)
	if err != nil {
		return nil, fmt.Errorf("cannot read --update-admin-contract on this chain: %w", err)
	}
	if info.Admin != multisig {
		have := info.Admin
		if have == "" {
			have = "none (the contract is immutable)"
		}
		return nil, fmt.Errorf("the multisig %s is not the CosmWasm admin of %s (it is %s), so this proposal would fail when executed", multisig, u.contract, have)
	}
	cosmos, err := chain.WasmUpdateAdminCosmosMsg(u.contract, u.newAdmin)
	if err != nil {
		return nil, err
	}
	what := "hand the CosmWasm admin of " + u.contract + " to " + u.newAdmin
	if title == "" {
		title = what
	}
	if desc == "" {
		desc = "IRREVERSIBLE: after this the multisig can no longer migrate " + u.contract + "; only " + u.newAdmin + " can."
	}
	fmt.Fprintf(errOut, "proposing: %s\n  WARNING: this cannot be undone once executed. Only %s can ever change the admin again.\n", what, u.newAdmin)
	return chain.MultisigProposeMsg(title, desc, cosmos)
}

func buildProposal(ctx context.Context, client *chain.Client, prefix, multisig, execContract, migrateContract string, codeID uint64, codeSHA, msgFile, title, desc string, ua updateAdminArgs, errOut io.Writer) ([]byte, error) {
	if ua.contract != "" {
		if execContract != "" || migrateContract != "" || codeID != 0 || codeSHA != "" || msgFile != "" {
			return nil, errors.New("--update-admin-contract stands alone: it takes only --new-admin and --confirm-new-admin (and an optional title and description)")
		}
		return buildUpdateAdminProposal(ctx, client, prefix, multisig, ua, title, desc, errOut)
	}
	if ua.newAdmin != "" || ua.confirm != "" {
		return nil, errors.New("--new-admin and --confirm-new-admin are only for --update-admin-contract")
	}
	if (execContract == "") == (migrateContract == "") {
		return nil, errors.New("give exactly one of --execute-contract, --migrate-contract and --update-admin-contract")
	}
	body, err := readJSONFile("--msg-file", msgFile)
	if err != nil {
		return nil, err
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, body); err != nil {
		return nil, err
	}
	var cosmos json.RawMessage
	var what, codeLine string
	if execContract != "" {
		if err := checkAddress(execContract, prefix); err != nil {
			return nil, fmt.Errorf("--execute-contract: %w", err)
		}
		if codeID != 0 {
			return nil, errors.New("--code-id is only for --migrate-contract")
		}
		if codeSHA != "" {
			return nil, errors.New("--code-sha256 is only for --migrate-contract")
		}
		if cosmos, err = chain.WasmExecuteCosmosMsg(execContract, compact.Bytes()); err != nil {
			return nil, err
		}
		what = "execute " + variantName(compact.Bytes()) + " on " + execContract
	} else {
		if err := checkAddress(migrateContract, prefix); err != nil {
			return nil, fmt.Errorf("--migrate-contract: %w", err)
		}
		if codeID == 0 {
			return nil, errors.New("--code-id is required with --migrate-contract")
		}
		if codeLine, err = verifyCodeHash(ctx, client, codeID, codeSHA); err != nil {
			return nil, err
		}
		if cosmos, err = chain.WasmMigrateCosmosMsg(migrateContract, codeID, compact.Bytes()); err != nil {
			return nil, err
		}
		what = "migrate " + migrateContract + " to code " + strconv.FormatUint(codeID, 10)
	}
	if title == "" {
		title = what
	}
	if desc == "" {
		desc = compact.String()
	}
	fmt.Fprintf(errOut, "proposing: %s\n  message: %s\n", what, compact.String())
	if codeLine != "" {
		fmt.Fprintf(errOut, "  %s\n", codeLine)
	}
	return chain.MultisigProposeMsg(title, desc, cosmos)
}

// proposalPlan reads proposal id from the multisig and describes it for the plan, so a voter or executor sees what the
// multisig will do rather than only the id. A proposal that cannot be read refuses the command: nobody votes blind.
func proposalPlan(ctx context.Context, client *chain.Client, multisig string, id uint64, sub string) ([]string, error) {
	p, err := client.MultisigProposal(ctx, multisig, id)
	if err != nil {
		return nil, fmt.Errorf("multisig %s: cannot read proposal %d, so not sent: %w", sub, id, err)
	}
	lines := []string{fmt.Sprintf("proposal: %d %q, status %s", p.ID, p.Title, p.Status)}
	if p.Description != "" {
		lines = append(lines, "  description: "+p.Description)
	}
	for i, m := range p.Msgs {
		n := fmt.Sprintf("  message %d: ", i+1)
		switch m.Kind {
		case "execute":
			lines = append(lines, n+"execute on "+m.Contract+" with "+compactJSON(m.Msg))
		case "migrate":
			lines = append(lines, n+fmt.Sprintf("migrate %s to code %d with %s", m.Contract, m.CodeID, compactJSON(m.Msg)))
			if sum, err := client.CodeChecksum(ctx, m.CodeID); err != nil {
				lines = append(lines, fmt.Sprintf("    code: id %d, sha256 UNKNOWN (lookup failed: %v)", m.CodeID, err))
			} else {
				lines = append(lines, fmt.Sprintf("    code: id %d, sha256 %s", m.CodeID, sum))
			}
		case "update_admin":
			lines = append(lines, n+"hand the CosmWasm admin of "+m.Contract+" to "+m.NewAdmin+" (cannot be undone: only the new admin can change it again)")
			if info, err := client.ContractInfo(ctx, m.NewAdmin); err != nil {
				lines = append(lines, "    new admin: NOT A CONTRACT ON THIS CHAIN ("+err.Error()+")")
			} else {
				lines = append(lines, fmt.Sprintf("    new admin: a contract (code %d, label %q)", info.CodeID, info.Label))
			}
		default:
			lines = append(lines, n+"(not decoded) "+compactJSON(m.Raw))
		}
	}
	if len(p.Msgs) == 0 {
		lines = append(lines, "  (the proposal carries no messages)")
	}
	return lines, nil
}

// compactJSON is b on one line; text that is not JSON is shown as it is.
func compactJSON(b []byte) string {
	var c bytes.Buffer
	if json.Compact(&c, b) != nil {
		return string(b)
	}
	return c.String()
}

// variantName is the name of a one-key JSON object, for the default proposal title.
func variantName(msg []byte) string {
	var m map[string]json.RawMessage
	if json.Unmarshal(msg, &m) != nil || len(m) != 1 {
		return "message"
	}
	for k := range m {
		return k
	}
	return "message"
}

func multisigStatus(ctx context.Context, addr string, proposal uint64, proposalSet bool, getenv func(string) string, out io.Writer) error {
	client, err := readOnlyClient(getenv)
	if err != nil {
		return err
	}
	q := func(v any) (json.RawMessage, error) {
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		raw, err := client.SmartQuery(ctx, addr, b)
		if err != nil {
			return nil, fmt.Errorf("multisig status: %w", err)
		}
		return raw, nil
	}
	result := map[string]json.RawMessage{}
	if proposalSet {
		if proposal == 0 {
			return errors.New("--proposal ids start at 1")
		}
		var err error
		if result["proposal"], err = q(map[string]any{"proposal": map[string]uint64{"proposal_id": proposal}}); err != nil {
			return err
		}
		if result["votes"], err = q(map[string]any{"list_votes": map[string]any{"proposal_id": proposal}}); err != nil {
			return err
		}
	} else {
		for _, x := range []struct {
			key string
			q   any
		}{
			{"threshold", map[string]any{"threshold": struct{}{}}},
			{"voters", map[string]any{"list_voters": struct{}{}}},
			{"recent_proposals", map[string]any{"reverse_proposals": map[string]any{"limit": 20}}},
		} {
			var err error
			if result[x.key], err = q(x.q); err != nil {
				return err
			}
		}
	}
	enc, _ := json.Marshal(result)
	var b bytes.Buffer
	if err := json.Indent(&b, enc, "", "  "); err != nil {
		return err
	}
	fmt.Fprintln(out, b.String())
	return nil
}
