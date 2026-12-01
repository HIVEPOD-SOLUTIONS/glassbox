// Package delegation issues and checks Biscuit tokens that say what an agent may do (spec 5.4).
// The authority block is signed by the charity root key; the gateway adds facts from TRUSTED
// sources only and runs the authorizer. Amounts are integer cents, because Datalog integers are.
package delegation

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/biscuit-auth/biscuit-go/v2"
	"github.com/biscuit-auth/biscuit-go/v2/datalog"
	"github.com/biscuit-auth/biscuit-go/v2/parser"
)

// Caps are the limits baked into a token.
type Caps struct {
	Tools          []string `json:"tools"`                      // e.g. "treasury.pay", "sms.send"
	PerTxCents     int64    `json:"per_tx_cents,omitempty"`     // per-payout cap; > 0 marks a money token
	PerPeriodCents int64    `json:"per_period_cents,omitempty"` // rolling cap over PeriodSecs
	PeriodSecs     int64    `json:"period_secs,omitempty"`
}

// Money reports whether the token moves money (and so requires an approval and a verified recipient).
func (c Caps) Money() bool { return c.PerTxCents > 0 }

// ToolRight splits "treasury.pay" into ("treasury", "pay").
func ToolRight(tool string) (server, op string, err error) {
	server, op, ok := strings.Cut(tool, ".")
	if !ok || server == "" || op == "" || strings.ContainsAny(tool, " \"") {
		return "", "", fmt.Errorf("tool %q must look like server.operation", tool)
	}
	return server, op, nil
}

// Issue mints a token for agentDID, signed by the charity root key.
func Issue(rootKey ed25519.PrivateKey, agentDID string, caps Caps, expiry time.Time) ([]byte, error) {
	if len(caps.Tools) == 0 {
		return nil, errors.New("a delegation needs at least one tool")
	}
	if caps.Money() && (caps.PerPeriodCents <= 0 || caps.PeriodSecs <= 0) {
		return nil, errors.New("a money delegation needs a period cap and period length")
	}
	for _, tool := range caps.Tools {
		if srv, _, ok := strings.Cut(tool, "."); ok && srv == "treasury" && !caps.Money() {
			// Without caps the token is not a money token, and a non-money token skips the amount cap,
			// the period cap, the approval check and the recipient check: it would be allowed to try any
			// payout. A treasury tool must always carry caps.
			return nil, fmt.Errorf("%s moves money: the delegation needs a per-payout cap above zero", tool)
		}
	}
	b := biscuit.NewBuilder(rootKey)
	p := parser.New()
	if err := b.AddAuthorityFact(p.Must().Fact(`agent({a})`, map[string]biscuit.Term{"a": biscuit.String(agentDID)})); err != nil {
		return nil, err
	}
	for _, tool := range caps.Tools {
		srv, op, err := ToolRight(tool)
		if err != nil {
			return nil, err
		}
		if err := b.AddAuthorityFact(p.Must().Fact(`right({s}, {o})`, map[string]biscuit.Term{"s": biscuit.String(srv), "o": biscuit.String(op)})); err != nil {
			return nil, err
		}
	}
	checks := []struct {
		src    string
		params map[string]biscuit.Term
	}{{`check if time($t), $t <= {exp}`, map[string]biscuit.Term{"exp": biscuit.Date(expiry.UTC())}}}
	if caps.Money() {
		checks = append(checks,
			struct {
				src    string
				params map[string]biscuit.Term
			}{`check if amount_cents($a), $a <= {cap}`, map[string]biscuit.Term{"cap": biscuit.Integer(caps.PerTxCents)}},
			struct {
				src    string
				params map[string]biscuit.Term
			}{`check if period_total_cents($p), $p <= {cap}`, map[string]biscuit.Term{"cap": biscuit.Integer(caps.PerPeriodCents)}},
			struct {
				src    string
				params map[string]biscuit.Term
			}{`check if approval_valid(true)`, nil},
			struct {
				src    string
				params map[string]biscuit.Term
			}{`check if recipient_verified(true)`, nil},
		)
	}
	for _, c := range checks {
		if err := b.AddAuthorityCheck(p.Must().Check(c.src, c.params)); err != nil {
			return nil, err
		}
	}
	tok, err := b.Build()
	if err != nil {
		return nil, err
	}
	return tok.Serialize()
}

// VerifySignature checks the token's signature chain against the charity root key, nothing else.
func VerifySignature(rootPub ed25519.PublicKey, token []byte) error {
	tok, err := biscuit.Unmarshal(token)
	if err != nil {
		return err
	}
	_, err = tok.Authorizer(rootPub)
	return err
}

// Request carries the facts the gateway established from trusted sources.
type Request struct {
	Tool              string
	Now               time.Time
	AmountCents       *int64 // from the signed approval, never from agent arguments
	PeriodTotalCents  *int64 // rolling total including this payout
	ApprovalValid     bool
	RecipientVerified bool
}

// Verdict is the result of authorizing one call.
type Verdict struct {
	Agent       string // the agent DID named in the token
	FailedCheck string // empty when allowed
	Err         error
}

// Authorize verifies the token signature chain against rootPub and runs the authorizer.
//
// biscuit-go aborts evaluation after a fixed 2 ms with no public way to raise it, which a busy
// machine can hit. That is a failure to evaluate, not a verdict, so it is retried a few times
// before being reported as "authorizer_timeout". It is never turned into an allow.
func Authorize(rootPub ed25519.PublicKey, token []byte, req Request) Verdict {
	var v Verdict
	for attempt := 0; attempt < 5; attempt++ {
		if v = authorizeOnce(rootPub, token, req); v.Err == nil || !isTimeout(v.Err) {
			return v
		}
	}
	v.FailedCheck = "authorizer_timeout"
	return v
}

// isTimeout matches by text because biscuit-go wraps its errors with %s, not %w.
func isTimeout(err error) bool {
	return err != nil && strings.Contains(err.Error(), datalog.ErrWorldRunLimitTimeout.Error())
}

func authorizeOnce(rootPub ed25519.PublicKey, token []byte, req Request) Verdict {
	tok, err := biscuit.Unmarshal(token)
	if err != nil {
		return Verdict{FailedCheck: "token_malformed", Err: err}
	}
	az, err := tok.Authorizer(rootPub)
	if err != nil {
		return Verdict{FailedCheck: "token_signature", Err: err}
	}
	srv, op, err := ToolRight(req.Tool)
	if err != nil {
		return Verdict{FailedCheck: "tool_name", Err: err}
	}
	p := parser.New()
	az.AddFact(p.Must().Fact(`time({t})`, map[string]biscuit.Term{"t": biscuit.Date(req.Now.UTC())}))
	az.AddFact(p.Must().Fact(`operation({s}, {o})`, map[string]biscuit.Term{"s": biscuit.String(srv), "o": biscuit.String(op)}))
	if req.AmountCents != nil {
		az.AddFact(p.Must().Fact(`amount_cents({a})`, map[string]biscuit.Term{"a": biscuit.Integer(*req.AmountCents)}))
	}
	if req.PeriodTotalCents != nil {
		az.AddFact(p.Must().Fact(`period_total_cents({a})`, map[string]biscuit.Term{"a": biscuit.Integer(*req.PeriodTotalCents)}))
	}
	if req.ApprovalValid {
		az.AddFact(p.Must().Fact(`approval_valid(true)`, nil))
	}
	if req.RecipientVerified {
		az.AddFact(p.Must().Fact(`recipient_verified(true)`, nil))
	}
	az.AddPolicy(p.Must().Policy(`allow if right($s, $o), operation($s, $o)`, nil))
	az.AddPolicy(p.Must().Policy(`deny if true`, nil))

	if err := az.Authorize(); err != nil {
		return Verdict{FailedCheck: classify(err.Error()), Err: err}
	}
	return Verdict{Agent: agentOf(az)}
}

// agentOf reads the agent DID from the authority block.
func agentOf(az biscuit.Authorizer) string {
	facts, err := az.Query(p().Must().Rule(`agent_of($a) <- agent($a)`, nil))
	if err != nil {
		return ""
	}
	for _, f := range facts {
		if len(f.IDs) == 1 {
			if s, ok := f.IDs[0].(biscuit.String); ok {
				return string(s)
			}
		}
	}
	return ""
}

func p() parser.Parser { return parser.New() }

func classify(msg string) string {
	switch {
	case strings.Contains(msg, "amount_cents"):
		return "amount_cap"
	case strings.Contains(msg, "period_total_cents"):
		return "period_cap"
	case strings.Contains(msg, "approval_valid"):
		return "approval_valid"
	case strings.Contains(msg, "recipient_verified"):
		return "recipient_verified"
	case strings.Contains(msg, "time("):
		return "expired"
	default:
		return "no_matching_right"
	}
}

// newKey makes a throwaway root key for tests.
func newKey() (ed25519.PublicKey, ed25519.PrivateKey) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	return pub, priv
}
