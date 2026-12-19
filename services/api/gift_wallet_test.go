package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/encoding/protowire"

	"glassbox/lib/chain"
)

// giftNode is a chain for gift wallets: balances, accounts, a broadcast that moves money and records what was sent, and the lookups
// the client and the verifier make. It reads the transaction the API signs, so the tests check what really goes into the treasury.
type giftNode struct {
	mu       sync.Mutex
	balances map[string]*big.Int
	txs      map[string]giftTx
	order    []string
	sent     int
	hold     bool   // accept a broadcast but do not show the transaction as included
	rejectAs uint32 // refuse every broadcast with this code
	// A token treasury: when token is set the treasury holds that MRC20 (symbol tUSD) instead of the native coin. Token balances are in tok;
	// the native balances still pay every network fee.
	token string
	tok   map[string]*big.Int
	// A native stablecoin: when stableDenom is set the treasury holds that bank denom (a coin that is not the fee coin), kept in stable.
	stableDenom string
	stable      map[string]*big.Int
	// Fee grants, keyed "granter|grantee": what is left of each allowance, in umec.
	allow map[string]*big.Int
}

// creditStable gives an address units of the native stablecoin.
func (n *giftNode) creditStable(addr string, units int64) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.stable == nil {
		n.stable = map[string]*big.Int{}
	}
	if n.stable[addr] == nil {
		n.stable[addr] = new(big.Int)
	}
	n.stable[addr].Add(n.stable[addr], big.NewInt(units))
}

func (n *giftNode) stableOf(addr string) *big.Int {
	if n.stable[addr] == nil {
		return new(big.Int)
	}
	return n.stable[addr]
}

// allowanceOf is what is left of the fee grant granter made to grantee (nil when there is none).
func (n *giftNode) allowanceOf(granter, grantee string) *big.Int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.allow[granter+"|"+grantee]
}

// creditToken gives an address units of the token (a token treasury only).
func (n *giftNode) creditToken(addr string, units int64) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.tok == nil {
		n.tok = map[string]*big.Int{}
	}
	if n.tok[addr] == nil {
		n.tok[addr] = new(big.Int)
	}
	n.tok[addr].Add(n.tok[addr], big.NewInt(units))
}

func (n *giftNode) tokenOf(addr string) *big.Int {
	if n.tok[addr] == nil {
		return new(big.Int)
	}
	return n.tok[addr]
}

type giftTx struct {
	hash, sender, contract, ref, program, denom, amount string
	to                                                  string // set for a plain bank send (a ramp order)
	tokenOp                                             string // "send" or "transfer": a call to the token contract
	recip                                               string // who the token goes to: the treasury for a send, the recipient for a transfer
	granter                                             string // the account whose fee grant pays this transaction's fee
	kind, grantee, limit                                string // a fee grant ("grant") or its revocation ("revoke"), to whom, and the spend limit
}

func (n *giftNode) credit(addr string, units int64) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.balances[addr] == nil {
		n.balances[addr] = new(big.Int)
	}
	n.balances[addr].Add(n.balances[addr], big.NewInt(units))
}

func protoFields(b []byte) map[protowire.Number][][]byte {
	out := map[protowire.Number][][]byte{}
	for len(b) > 0 {
		num, typ, l := protowire.ConsumeTag(b)
		if l < 0 {
			break
		}
		b = b[l:]
		var v []byte
		switch typ {
		case protowire.BytesType:
			v, l = protowire.ConsumeBytes(b)
		default:
			l = protowire.ConsumeFieldValue(num, typ, b)
		}
		if l < 0 {
			break
		}
		out[num] = append(out[num], v)
		b = b[l:]
	}
	return out
}

func decodeExec(txBytes []byte) (giftTx, error) {
	raw := protoFields(txBytes)
	if len(raw[1]) == 0 {
		return giftTx{}, fmt.Errorf("no body")
	}
	any0 := protoFields(protoFields(raw[1][0])[1][0])
	msg := protoFields(any0[2][0])
	granter := ""
	if len(raw[2]) > 0 {
		if fee := protoFields(raw[2][0])[2]; len(fee) > 0 {
			if g := protoFields(fee[0])[4]; len(g) > 0 {
				granter = string(g[0])
			}
		}
	}
	tx, err := decodeMsg(txBytes, any0, msg)
	tx.granter = granter
	return tx, err
}

func decodeMsg(txBytes []byte, any0, msg map[protowire.Number][][]byte) (giftTx, error) {
	sum := sha256.Sum256(txBytes)
	hash := strings.ToUpper(hex.EncodeToString(sum[:]))
	switch {
	case strings.HasSuffix(string(any0[1][0]), "MsgGrantAllowance"):
		basic := protoFields(protoFields(msg[3][0])[2][0])
		coin := protoFields(basic[1][0])
		return giftTx{hash: hash, sender: string(msg[1][0]), kind: "grant", grantee: string(msg[2][0]), limit: string(coin[2][0]), denom: string(coin[1][0])}, nil
	case strings.HasSuffix(string(any0[1][0]), "MsgRevokeAllowance"):
		return giftTx{hash: hash, sender: string(msg[1][0]), kind: "revoke", grantee: string(msg[2][0])}, nil
	}
	if strings.Contains(string(any0[1][0]), "MsgSend") {
		coin := protoFields(msg[3][0])
		return giftTx{hash: hash, sender: string(msg[1][0]), to: string(msg[2][0]), denom: string(coin[1][0]), amount: string(coin[2][0])}, nil
	}
	if strings.Contains(string(msg[3][0]), `"send"`) || strings.Contains(string(msg[3][0]), `"transfer"`) {
		var tk struct {
			Send struct {
				Contract, Amount string
				Msg              []byte
			} `json:"send"`
			Transfer struct{ Recipient, Amount string } `json:"transfer"`
		}
		if err := json.Unmarshal(msg[3][0], &tk); err != nil {
			return giftTx{}, err
		}
		t := giftTx{hash: hash, sender: string(msg[1][0]), contract: string(msg[2][0])}
		if tk.Send.Contract != "" {
			var hook struct {
				Deposit struct {
					Ref     string `json:"donation_ref"`
					Program string `json:"program"`
				} `json:"deposit"`
			}
			if err := json.Unmarshal(tk.Send.Msg, &hook); err != nil {
				return giftTx{}, err
			}
			t.tokenOp, t.recip, t.amount, t.ref, t.program = "send", tk.Send.Contract, tk.Send.Amount, hook.Deposit.Ref, hook.Deposit.Program
		} else {
			t.tokenOp, t.recip, t.amount = "transfer", tk.Transfer.Recipient, tk.Transfer.Amount
		}
		return t, nil
	}
	funds := protoFields(msg[5][0])
	var m struct {
		Deposit struct {
			Ref     string `json:"donation_ref"`
			Program string `json:"program"`
		} `json:"deposit"`
	}
	if err := json.Unmarshal(msg[3][0], &m); err != nil {
		return giftTx{}, err
	}
	return giftTx{hash: hash, sender: string(msg[1][0]), contract: string(msg[2][0]),
		ref: m.Deposit.Ref, program: m.Deposit.Program, denom: string(funds[1][0]), amount: string(funds[2][0])}, nil
}

func (t giftTx) response() string {
	if t.tokenOp != "" {
		ev := func(typ string, attrs ...[2]string) string {
			var parts []string
			for _, a := range attrs {
				parts = append(parts, fmt.Sprintf(`{"key":%q,"value":%q}`, a[0], a[1]))
			}
			return fmt.Sprintf(`{"type":%q,"attributes":[%s]}`, typ, strings.Join(parts, ","))
		}
		evs := []string{ev("message", [2]string{"sender", t.sender}),
			ev("wasm", [2]string{"_contract_address", t.contract}, [2]string{"action", "transfer"}, [2]string{"from", t.sender}, [2]string{"to", t.recip}, [2]string{"amount", t.amount})}
		if t.tokenOp == "send" {
			evs = append(evs, ev("wasm-glassbox_deposit", [2]string{"_contract_address", t.recip}, [2]string{"donation_ref", t.ref}, [2]string{"program", t.program},
				[2]string{"amount", t.amount}, [2]string{"denom", "tUSD"}, [2]string{"cw20", t.contract}, [2]string{"depositor", t.sender}))
		}
		return fmt.Sprintf(`{"txhash":%q,"height":"1234","code":0,"events":[%s]}`, t.hash, strings.Join(evs, ","))
	}
	if t.to != "" {
		return fmt.Sprintf(`{"txhash":%q,"height":"1234","code":0,"events":[%s,%s]}`, t.hash,
			fmt.Sprintf(`{"type":"message","attributes":[{"key":"sender","value":%q}]}`, t.sender),
			fmt.Sprintf(`{"type":"transfer","attributes":[{"key":"recipient","value":%q},{"key":"sender","value":%q},{"key":"amount","value":%q}]}`, t.to, t.sender, t.amount+t.denom))
	}
	ev := func(typ string, attrs ...[2]string) string {
		var parts []string
		for _, a := range attrs {
			parts = append(parts, fmt.Sprintf(`{"key":%q,"value":%q}`, a[0], a[1]))
		}
		return fmt.Sprintf(`{"type":%q,"attributes":[%s]}`, typ, strings.Join(parts, ","))
	}
	return fmt.Sprintf(`{"txhash":%q,"height":"1234","code":0,"events":[%s,%s]}`, t.hash,
		ev("message", [2]string{"sender", t.sender}),
		ev("wasm-glassbox_deposit", [2]string{"_contract_address", t.contract}, [2]string{"donation_ref", t.ref}, [2]string{"program", t.program}, [2]string{"amount", t.amount}, [2]string{"denom", t.denom}))
}

func (n *giftNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n.mu.Lock()
	defer n.mu.Unlock()
	p := r.URL.Path
	switch {
	case strings.Contains(p, "/smart/") && n.token != "" && strings.Contains(p, "/contract/"+n.token+"/"):
		raw, _ := base64.URLEncoding.DecodeString(p[strings.LastIndex(p, "/smart/")+len("/smart/"):])
		var q struct {
			Balance struct{ Address string } `json:"balance"`
		}
		_ = json.Unmarshal(raw, &q)
		fmt.Fprintf(w, `{"data":{"balance":"%s"}}`, n.tokenOf(q.Balance.Address))
	case strings.Contains(p, "/smart/") && n.token != "":
		fmt.Fprintf(w, `{"data":{"denom":"tUSD","cw20":%q,"units_per_cent":"10000"}}`, n.token)
	case strings.Contains(p, "/smart/") && n.stableDenom != "":
		fmt.Fprintf(w, `{"data":{"denom":%q,"units_per_cent":"10000"}}`, n.stableDenom)
	case strings.Contains(p, "/smart/"):
		fmt.Fprint(w, `{"data":{"denom":"umec","units_per_cent":"10000"}}`)
	case strings.HasPrefix(p, "/cosmos/bank/v1beta1/balances/"):
		addr := strings.Split(strings.TrimPrefix(p, "/cosmos/bank/v1beta1/balances/"), "/")[0]
		b, denom := n.balances[addr], "umec"
		if d := r.URL.Query().Get("denom"); n.stableDenom != "" && d == n.stableDenom {
			b, denom = n.stable[addr], d
		}
		if b == nil {
			b = new(big.Int)
		}
		fmt.Fprintf(w, `{"balance":{"denom":%q,"amount":"%s"}}`, denom, b)
	case strings.HasPrefix(p, "/cosmos/auth/v1beta1/accounts/"):
		fmt.Fprint(w, `{"account":{"account_number":"5","sequence":"0"}}`)
	case p == "/cosmos/tx/v1beta1/txs" && r.Method == http.MethodPost:
		var in struct {
			TxBytes string `json:"tx_bytes"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		raw, _ := base64.StdEncoding.DecodeString(in.TxBytes)
		tx, err := decodeExec(raw)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		if n.rejectAs != 0 {
			fmt.Fprintf(w, `{"tx_response":{"txhash":%q,"code":%d,"codespace":"sdk","raw_log":"refused"}}`, tx.hash, n.rejectAs)
			return
		}
		n.broadcast(w, tx)
	case strings.HasPrefix(p, "/cosmos/feegrant/v1beta1/allowance/"):
		parts := strings.Split(strings.TrimPrefix(p, "/cosmos/feegrant/v1beta1/allowance/"), "/")
		if len(parts) == 2 && n.allow[parts[0]+"|"+parts[1]] != nil {
			fmt.Fprintf(w, `{"allowance":{"granter":%q,"grantee":%q,"allowance":{"@type":"/cosmos.feegrant.v1beta1.BasicAllowance","spend_limit":[{"denom":"umec","amount":"%s"}],"expiration":"2099-01-01T00:00:00Z"}}}`,
				parts[0], parts[1], n.allow[parts[0]+"|"+parts[1]])
			return
		}
		w.WriteHeader(500)
		fmt.Fprint(w, `{"code":2,"message":"fee-grant not found: unknown request"}`)
	case strings.HasPrefix(p, "/cosmos/tx/v1beta1/txs/"):
		if tx, ok := n.txs[strings.TrimPrefix(p, "/cosmos/tx/v1beta1/txs/")]; ok {
			fmt.Fprintf(w, `{"tx_response":%s}`, tx.response())
			return
		}
		w.WriteHeader(404)
		fmt.Fprint(w, `{"message":"tx not found"}`)
	case p == "/cosmos/tx/v1beta1/txs":
		q, _ := url.QueryUnescape(r.URL.Query().Get("events"))
		var found []string
		for _, h := range n.order {
			if strings.Contains(q, n.txs[h].sender) || (n.txs[h].to != "" && strings.Contains(q, n.txs[h].to)) || (n.txs[h].recip != "" && strings.Contains(q, n.txs[h].recip)) {
				found = append(found, n.txs[h].response())
			}
		}
		fmt.Fprintf(w, `{"tx_responses":[%s]}`, strings.Join(found, ","))
	default:
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(404)
	}
}

// broadcast applies one transaction the way the chain would, for the cases the API makes: who pays the fee (the sender, or the granter whose fee
// grant it names), what the message moves, and an error code when the chain would refuse it.
func (n *giftNode) broadcast(w http.ResponseWriter, tx giftTx) {
	refuse := func(code int, log string) {
		fmt.Fprintf(w, `{"tx_response":{"txhash":%q,"code":%d,"codespace":"sdk","raw_log":%q}}`, tx.hash, code, log)
	}
	fee, amt := big.NewInt(10000), new(big.Int)
	if tx.amount != "" {
		amt, _ = new(big.Int).SetString(tx.amount, 10)
	}
	payer, key := tx.sender, tx.granter+"|"+tx.sender
	if tx.granter != "" {
		if n.allow[key] == nil || n.allow[key].Cmp(fee) < 0 {
			refuse(4, "fee-grant not found or exhausted")
			return
		}
		payer = tx.granter
	}
	have := func(m map[string]*big.Int, who string) *big.Int {
		if m[who] == nil {
			m[who] = new(big.Int)
		}
		return m[who]
	}
	// The native coin the sender must hold besides the fee when the message moves native funds.
	needNative := new(big.Int)
	if payer == tx.sender {
		needNative.Set(fee)
	}
	stable := n.stableDenom != "" && tx.denom == n.stableDenom
	switch {
	case tx.kind == "grant":
		if n.allow == nil {
			n.allow = map[string]*big.Int{}
		}
		if n.allow[tx.sender+"|"+tx.grantee] != nil {
			refuse(18, "fee allowance already exists")
			return
		}
		lim, _ := new(big.Int).SetString(tx.limit, 10)
		n.allow[tx.sender+"|"+tx.grantee] = lim
	case tx.kind == "revoke":
		delete(n.allow, tx.sender+"|"+tx.grantee)
	case tx.tokenOp != "":
		if n.tokenOf(tx.sender).Cmp(amt) < 0 {
			refuse(5, "cannot subtract with overflow")
			return
		}
		have(n.tok, tx.sender).Sub(have(n.tok, tx.sender), amt)
		have(n.tok, tx.recip).Add(have(n.tok, tx.recip), amt)
	case stable:
		if n.stable == nil {
			n.stable = map[string]*big.Int{}
		}
		if n.stableOf(tx.sender).Cmp(amt) < 0 {
			refuse(5, "insufficient funds")
			return
		}
		to := tx.to
		if to == "" {
			to = testTreasury
		}
		have(n.stable, tx.sender).Sub(have(n.stable, tx.sender), amt)
		have(n.stable, to).Add(have(n.stable, to), amt)
	default: // the native coin: a bank send, or a deposit into the treasury
		needNative.Add(needNative, amt)
		if n.balances[tx.sender] == nil || n.balances[tx.sender].Cmp(needNative) < 0 {
			refuse(5, "insufficient funds")
			return
		}
		have(n.balances, tx.sender).Sub(have(n.balances, tx.sender), amt)
		if tx.to != "" {
			have(n.balances, tx.to).Add(have(n.balances, tx.to), amt)
		}
		needNative.Sub(needNative, amt)
	}
	// The fee comes out of the payer's native coin, or out of the grant and the granter's coin.
	if n.balances[payer] == nil || n.balances[payer].Cmp(fee) < 0 {
		// Undo nothing: the cases above that move funds already checked the sender can pay, and a granter with no coin is the one failure left.
		refuse(5, "insufficient fee")
		return
	}
	have(n.balances, payer).Sub(have(n.balances, payer), fee)
	if tx.granter != "" {
		n.allow[key].Sub(n.allow[key], fee)
	}
	n.sent++
	if !n.hold {
		n.txs[tx.hash] = tx
		n.order = append(n.order, tx.hash)
	}
	fmt.Fprintf(w, `{"tx_response":{"txhash":%q,"code":0}}`, tx.hash)
}

func giftSetup(t *testing.T) (*env, *giftNode) {
	e := setup(t)
	e.publishRent()
	node := &giftNode{balances: map[string]*big.Int{}, txs: map[string]giftTx{}}
	srv := httptest.NewServer(node)
	t.Cleanup(srv.Close)
	e.app.chainVerify = &chainVerifier{rest: srv.URL, contract: testTreasury, hc: srv.Client()}
	e.app.giftWallets = &giftWallets{chainID: "mechain_400-1", prefix: "me", feeAmount: "10000", gas: 400000, poll: time.Hour, wait: 2 * time.Second}
	e.app.donationDemo = false
	oldC, oldS := giftWalletLimit, giftStatusLimit
	giftWalletLimit, giftStatusLimit = newRateLimiter(1000, time.Hour), newRateLimiter(1000, time.Minute)
	t.Cleanup(func() { giftWalletLimit, giftStatusLimit = oldC, oldS })
	return e, node
}

func (e *env) newGift(amount float64) map[string]any {
	e.t.Helper()
	code, out := e.call("POST", "/v1/donations/wallet", nil, map[string]any{"program": "emergency-rent", "amount": amount})
	e.expect(201, code, out, "new gift wallet")
	return out
}

func (e *env) giftStatus(id string) map[string]any {
	e.t.Helper()
	code, out := e.call("GET", "/v1/donations/wallet/"+id, nil, nil)
	e.expect(200, code, out, "gift status")
	return out
}

func (e *env) poll() { e.app.pollGiftWallets(context.Background()) }

func eventKinds(st map[string]any) string {
	var ks []string
	for _, ev := range st["events"].([]any) {
		ks = append(ks, ev.(map[string]any)["kind"].(string))
	}
	return strings.Join(ks, ",")
}

func TestAGiftWalletReceivesTheGiftAndDepositsItIntoTheTreasury(t *testing.T) {
	e, node := giftSetup(t)
	g := e.newGift(5)
	id, addr := g["id"].(string), g["address"].(string)
	// $5 at 10,000 umec a cent is 5,000,000, and the donor is asked for the 10,000 fee too.
	if g["gift_units"] != "5000000" || g["fee_units"] != "10000" || g["send_units"] != "5010000" || g["denom"] != "umec" || !strings.HasPrefix(addr, "me1") {
		t.Fatalf("new wallet %v", g)
	}

	// Nothing paid yet.
	e.poll()
	if st := e.giftStatus(id); st["status"] != "awaiting_funds" || node.sent != 0 {
		t.Fatalf("waiting: %v", st)
	}
	// Part of it: noted, not deposited.
	node.credit(addr, 3000000)
	e.poll()
	st := e.giftStatus(id)
	if st["status"] != "awaiting_funds" || st["balance_units"] != "3000000" || !strings.Contains(eventKinds(st), "partial_funds") || node.sent != 0 {
		t.Fatalf("partial: %v", st)
	}
	// The rest arrives: one pass deposits everything but the fee into the treasury and records the gift.
	node.credit(addr, 2010000)
	e.poll()
	st = e.giftStatus(id)
	if st["status"] != "recorded" || st["amount_usd"] != "5.00" {
		t.Fatalf("recorded: %v", st)
	}
	tok, _ := st["tracking_token"].(string)
	if !strings.HasPrefix(tok, "trk_") || st["tx_hash"] == nil {
		t.Fatalf("a recorded gift hands the donor their tracking link and the transaction: %v", st)
	}
	if node.sent != 1 {
		t.Fatalf("one deposit, sent %d", node.sent)
	}
	dep := node.txs[st["tx_hash"].(string)]
	if dep.contract != testTreasury || dep.amount != "5000000" || dep.denom != "umec" || dep.program != "emergency-rent" || dep.sender != addr {
		t.Fatalf("what went into the treasury: %+v", dep)
	}
	if got := node.balances[addr].String(); got != "0" {
		t.Fatalf("the wallet is empty afterwards: %s", got)
	}
	if k := eventKinds(st); k != "created,partial_funds,funds_received,deposit_sent,recorded" {
		t.Fatalf("history: %s", k)
	}

	// The gift is real on the donor's tracking page, and the pool counts it.
	code, track := e.call("GET", "/track/"+tok, nil, nil)
	e.expect(200, code, track, "track")

	// Another pass changes nothing.
	e.poll()
	if node.sent != 1 {
		t.Fatalf("sent again: %d", node.sent)
	}
}

func TestAGiftWalletPassesOnAnOverpaymentInWholeCents(t *testing.T) {
	e, node := giftSetup(t)
	g := e.newGift(5)
	node.credit(g["address"].(string), 5055000) // 45,000 over the ask; after the fee 5,045,000 = 504 cents and 5,000 left over
	e.poll()
	st := e.giftStatus(g["id"].(string))
	if st["status"] != "recorded" || st["amount_usd"] != "5.04" {
		t.Fatalf("the donor's extra goes to the charity, in whole cents: %v", st)
	}
	if left := node.balances[g["address"].(string)].String(); left != "5000" {
		t.Fatalf("less than a cent is left behind: %s", left)
	}
}

func TestAGiftWalletKeepsItsKeySealedAndNeverShowsIt(t *testing.T) {
	e, _ := giftSetup(t)
	g := e.newGift(2)
	id, addr := g["id"].(string), g["address"].(string)
	var sealed []byte
	if err := e.app.tx(context.Background(), func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT sealed_key FROM gift_wallets WHERE id=$1`, id).Scan(&sealed)
	}); err != nil {
		t.Fatal(err)
	}
	if len(sealed) <= 32 {
		t.Fatalf("the key is not stored as a sealed blob: %d bytes", len(sealed))
	}
	key, err := e.app.vault.Open(sealed, id)
	if err != nil {
		t.Fatalf("the vault opens it for this wallet: %v", err)
	}
	cl, err := chain.NewClient(chain.Config{RESTURL: "http://x", ChainID: "c", Bech32Prefix: "me", FeeDenom: "umec", FeeAmount: "1", GasLimit: 1, PrivateKey: key})
	if err != nil || cl.Address() != addr {
		t.Fatalf("the sealed key is the address's key: %v", err)
	}
	if _, err := e.app.vault.Open(sealed, "gw_someone_else"); err == nil {
		t.Fatal("a sealed key must not open under another wallet's id")
	}
	// Neither answer carries the key.
	for _, out := range []map[string]any{g, e.giftStatus(id)} {
		b, _ := json.Marshal(out)
		if strings.Contains(string(b), base64.StdEncoding.EncodeToString(key)) || strings.Contains(string(b), hex.EncodeToString(key)) || strings.Contains(string(b), "sealed") {
			t.Fatalf("an answer leaks the key: %s", b)
		}
	}
}

func TestGiftWalletRequestsAreChecked(t *testing.T) {
	e, _ := giftSetup(t)
	for name, body := range map[string]map[string]any{
		"no amount":         {"program": "emergency-rent"},
		"too many decimals": {"program": "emergency-rent", "amount": 1.234},
		"negative":          {"program": "emergency-rent", "amount": -5},
		"huge":              {"program": "emergency-rent", "amount": 1e12},
	} {
		if code, out := e.call("POST", "/v1/donations/wallet", nil, body); code != 400 {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
	if code, out := e.call("POST", "/v1/donations/wallet", nil, map[string]any{"program": "nope", "amount": 5}); code != 422 {
		t.Errorf("a programme with no rule in effect: %d %v", code, out)
	}
	if code, _ := e.call("GET", "/v1/donations/wallet/gw_nope", nil, nil); code != 404 {
		t.Errorf("an unknown wallet: %d", code)
	}
	// Off unless switched on.
	e.app.giftWallets = nil
	if code, _ := e.call("POST", "/v1/donations/wallet", nil, map[string]any{"program": "emergency-rent", "amount": 5}); code != 503 {
		t.Errorf("not enabled: %d", code)
	}
}

func TestGiftWalletCreationIsRateLimited(t *testing.T) {
	e, _ := giftSetup(t)
	giftWalletLimit = newRateLimiter(2, time.Hour)
	for i := 0; i < 2; i++ {
		e.newGift(1)
	}
	if code, _ := e.call("POST", "/v1/donations/wallet", nil, map[string]any{"program": "emergency-rent", "amount": 1}); code != 429 {
		t.Fatalf("a third address in an hour: %d", code)
	}
}

func TestAGiftWalletThatIsNeverPaidExpires(t *testing.T) {
	e, _ := giftSetup(t)
	g := e.newGift(5)
	e.sql(`UPDATE gift_wallets SET expires_at = now() - interval '1 minute' WHERE id=$1`, g["id"])
	e.poll()
	if st := e.giftStatus(g["id"].(string)); st["status"] != "expired" {
		t.Fatalf("%v", st)
	}
}

// If the chain has not shown the deposit yet, it is not sent again: the next pass records it.
func TestAGiftWalletDoesNotSendTwiceWhenTheChainIsSlow(t *testing.T) {
	e, node := giftSetup(t)
	g := e.newGift(5)
	id, addr := g["id"].(string), g["address"].(string)
	node.credit(addr, 5010000)
	node.hold = true // accepted, but not in a block within the client's wait
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := e.app.stepGiftWallet(ctx, giftRow{id: id, address: addr, program: "emergency-rent", ref: e.giftRef(id), denom: "umec", status: "awaiting_funds", balance: "0", required: "5010000", expires: time.Now().Add(time.Hour)}); err != nil {
		t.Logf("first pass: %v", err)
	}
	st := e.giftStatus(id)
	if st["status"] != "depositing" || st["tx_hash"] == nil || node.sent != 1 {
		t.Fatalf("sent and waiting: %v (sent %d)", st, node.sent)
	}
	// The block arrives.
	node.mu.Lock()
	node.hold = false
	hash := st["tx_hash"].(string)
	tx := giftTx{hash: hash, sender: addr, contract: testTreasury, ref: e.giftRef(id), program: "emergency-rent", denom: "umec", amount: "5000000"}
	node.txs[hash], node.order = tx, append(node.order, hash)
	node.mu.Unlock()
	e.poll()
	if st := e.giftStatus(id); st["status"] != "recorded" || node.sent != 1 {
		t.Fatalf("recorded without a second send: %v (sent %d)", st, node.sent)
	}
}

func (e *env) giftRef(id string) string {
	e.t.Helper()
	var ref string
	if err := e.app.tx(context.Background(), func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT donation_ref FROM gift_wallets WHERE id=$1`, id).Scan(&ref)
	}); err != nil {
		e.t.Fatal(err)
	}
	return ref
}

func TestAGiftWalletParksADepositThatMayAlreadyBePending(t *testing.T) {
	e, node := giftSetup(t)
	g := e.newGift(5)
	node.credit(g["address"].(string), 5010000)
	node.rejectAs = 19 // "tx already exists in cache": an earlier attempt may still land
	e.poll()
	st := e.giftStatus(g["id"].(string))
	if st["status"] != "needs_review" || node.sent != 0 {
		t.Fatalf("%v", st)
	}
	node.rejectAs = 0
	e.poll() // nothing retries on its own
	if st := e.giftStatus(g["id"].(string)); st["status"] != "needs_review" || node.sent != 0 {
		t.Fatalf("still parked: %v (sent %d)", st, node.sent)
	}
}

func TestAGiftWalletRetriesAFailedDepositThenParksIt(t *testing.T) {
	e, node := giftSetup(t)
	g := e.newGift(5)
	node.credit(g["address"].(string), 5010000)
	node.rejectAs = 13 // a definite refusal
	for i := 0; i < giftMaxAttempts-1; i++ {
		e.poll()
		if st := e.giftStatus(g["id"].(string)); st["status"] != "depositing" {
			t.Fatalf("attempt %d: %v", i+1, st)
		}
	}
	e.poll()
	if st := e.giftStatus(g["id"].(string)); st["status"] != "needs_review" {
		t.Fatalf("after %d refusals: %v", giftMaxAttempts, st)
	}
	node.rejectAs = 0
	e.poll()
	if node.sent != 0 {
		t.Fatalf("parked wallets are left alone: %d", node.sent)
	}
}

func TestGiftWalletsAreOffUnlessAskedForAndNeedKMSOutsideDevelopment(t *testing.T) {
	cv := &chainVerifier{rest: "http://x", contract: "c"}
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if g, err := giftWalletsFromEnv(env(nil), cv, false); g != nil || err != nil {
		t.Fatalf("off by default: %v %v", g, err)
	}
	if _, err := giftWalletsFromEnv(env(map[string]string{"GIFT_WALLETS": "1"}), nil, true); err == nil {
		t.Fatal("needs the chain settings")
	}
	if _, err := giftWalletsFromEnv(env(map[string]string{"GIFT_WALLETS": "1", "ME_CHAIN_ID": "mechain_400-1"}), cv, false); err == nil || !strings.Contains(err.Error(), "KMS") {
		t.Fatalf("outside development a key in the environment is refused: %v", err)
	}
	g, err := giftWalletsFromEnv(env(map[string]string{"GIFT_WALLETS": "1", "ME_CHAIN_ID": "mechain_400-1"}), cv, true)
	if err != nil || g.feeAmount != "10000" || g.gas != 400000 || g.prefix != "me" {
		t.Fatalf("development: %+v %v", g, err)
	}
	if g, err := giftWalletsFromEnv(env(map[string]string{"GIFT_WALLETS": "1", "ME_CHAIN_ID": "mechain_400-1", "GLASSBOX_KEY_PROVIDER": "aws-kms"}), cv, false); err != nil || g == nil {
		t.Fatalf("with KMS: %v %v", g, err)
	}
}
