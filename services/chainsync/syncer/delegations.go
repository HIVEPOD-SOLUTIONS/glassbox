package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"glassbox/lib"
	"glassbox/lib/chain"
)

// payTool is the gateway tool whose delegations move money; only those are put on chain.
const payTool = "treasury.pay"

var tokenHashRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// grant is a charity-signed delegation.grant, parsed.
type grant struct {
	ID        string
	Index     uint64
	TokenHash string
	Agent     string // the agent's DID from the record; the on-chain agent is the gateway's account
	Tools     []string
	PerTxUSD  float64
	PerPerUSD float64
	PeriodSec float64
	Expiry    time.Time
	Money     bool
	Malformed string // why the record cannot be used, if it cannot
}

type grantBody struct {
	DelegationID string `json:"delegation_id"`
	TokenHash    string `json:"token_hash"`
	Agent        string `json:"agent"`
	Caps         struct {
		Tools      []string `json:"tools"`
		PerTxUSD   float64  `json:"per_tx_usd"`
		PerPeriod  float64  `json:"per_period_usd"`
		PeriodSecs float64  `json:"period_secs"`
	} `json:"caps"`
	Expiry string `json:"expiry"`
}

func parseGrant(e lib.Entry) *grant {
	raw, err := json.Marshal(e.Record.Body)
	g := &grant{Index: e.Index}
	var b grantBody
	if err == nil {
		err = json.Unmarshal(raw, &b)
	}
	if err != nil {
		g.Malformed = "body is not a delegation grant"
		g.ID = e.Record.Subject
		return g
	}
	g.ID, g.TokenHash, g.Agent = b.DelegationID, b.TokenHash, b.Agent
	g.Tools, g.PerTxUSD, g.PerPerUSD, g.PeriodSec = b.Caps.Tools, b.Caps.PerTxUSD, b.Caps.PerPeriod, b.Caps.PeriodSecs
	if g.ID == "" {
		g.ID = e.Record.Subject
		g.Malformed = "no delegation_id"
		return g
	}
	for _, t := range g.Tools {
		if t == payTool {
			g.Money = g.PerTxUSD > 0
		}
	}
	if t, err := time.Parse(time.RFC3339, b.Expiry); err == nil {
		g.Expiry = t.UTC()
	} else if g.Money {
		g.Malformed = "expiry is not an RFC 3339 time"
	}
	return g
}

// scanLog reads new delegation records from the log, verifies each one and files it.
func (s *Syncer) scanLog(ctx context.Context) error {
	for _, typ := range []string{"delegation.grant", "delegation.revoke"} {
		for {
			entries, err := s.log.Entries(ctx, s.from[typ], 500, "", typ)
			if err != nil {
				return fmt.Errorf("read %s records from the log: %w", typ, err)
			}
			for _, e := range entries {
				s.from[typ] = e.Index + 1
				s.file(e, typ)
			}
			if len(entries) < 500 {
				break
			}
		}
	}
	return nil
}

// file checks one record and, if it is acceptable, adds it to the grants or revokes. A record
// that does not verify, or is signed by anyone but the charity, is ignored and counted: chainsync
// only follows the charity's own key.
func (s *Syncer) file(e lib.Entry, typ string) {
	r := e.Record
	if r.Type != typ || r.Validate() != nil || r.VerifySignature() != nil {
		s.rememberIgnored("invalid", e.Index)
		return
	}
	if r.Signer != s.cfg.CharityDID {
		s.rememberIgnored("foreign", e.Index)
		return
	}
	if typ == "delegation.revoke" {
		id, _ := r.Body["delegation_id"].(string)
		if id == "" {
			id = r.Subject
		}
		if !s.revokes[id] {
			s.revokes[id] = true
			s.revIDs = append(s.revIDs, id)
		}
		return
	}
	g := parseGrant(e)
	if _, ok := s.grants[g.ID]; ok {
		// the first grant with an id wins; a later one is never put on chain under it
		s.rememberIgnored("duplicate", e.Index)
		return
	}
	s.grants[g.ID] = g
	s.grantIDs = append(s.grantIDs, g.ID)
}

// ignoredTotals survive across runs (the records are only read once).
func (s *Syncer) rememberIgnored(kind string, index uint64) {
	s.Logf("ignoring %s delegation record at log index %d", kind, index)
	if kind == "foreign" {
		s.foreign++
	} else {
		s.invalid++
	}
}

// onChain is the delegations contract's Delegation, as its Get query answers.
type onChain struct {
	Agent     string `json:"agent"`
	TokenHash string `json:"token_hash"`
	Caps      struct {
		PerTx     uint64 `json:"per_tx_cents"`
		PerPeriod uint64 `json:"per_period_cents"`
		PeriodSec uint64 `json:"period_secs"`
	} `json:"caps"`
	Expires string `json:"expires"`
	Revoked bool   `json:"revoked"`
}

// getDelegation asks the contract. A nil result means it holds no such delegation.
func (s *Syncer) getDelegation(ctx context.Context, id string) (*onChain, error) {
	q, _ := json.Marshal(map[string]any{"get": map[string]string{"id": id}})
	raw, err := s.admin.SmartQuery(ctx, s.cfg.Contracts.Delegations, q)
	if err != nil {
		var qe *chain.QueryError
		if errors.As(err, &qe) && strings.Contains(strings.ToLower(qe.Message), "not found") && strings.Contains(qe.Message, id) {
			return nil, nil
		}
		return nil, fmt.Errorf("query delegation %s: %w", id, err)
	}
	var d onChain
	if err := json.Unmarshal(raw, &d); err != nil || d.Agent == "" {
		return nil, fmt.Errorf("query delegation %s: unreadable answer", id)
	}
	return &d, nil
}

// wanted is what the log says the chain should hold for a grant.
type wanted struct {
	caps    chain.Caps
	expires time.Time
	hash    string
	agent   string
}

// want converts a money grant, or says why it is refused.
func (s *Syncer) want(g *grant) (wanted, error) {
	var w wanted
	if g.Malformed != "" {
		return w, errors.New(g.Malformed)
	}
	if !tokenHashRE.MatchString(g.TokenHash) {
		return w, errors.New("token_hash is not sha256:<64 lowercase hex>")
	}
	perTx, err := USDToCents(g.PerTxUSD)
	if err != nil {
		return w, fmt.Errorf("per_tx_usd: %w", err)
	}
	perPer, err := USDToCents(g.PerPerUSD)
	if err != nil {
		return w, fmt.Errorf("per_period_usd: %w", err)
	}
	if g.PeriodSec < 1 || g.PeriodSec != float64(uint64(g.PeriodSec)) {
		return w, errors.New("period_secs must be a whole number above zero")
	}
	switch {
	case perTx == 0 || perPer == 0:
		return w, errors.New("caps are zero cents")
	case perTx > perPer:
		return w, errors.New("per_tx_usd exceeds per_period_usd")
	case perTx > s.cfg.MaxPerTxCents:
		return w, fmt.Errorf("per_tx_usd is %d cents, above the ceiling CHAINSYNC_MAX_PER_TX_USD (%d cents)", perTx, s.cfg.MaxPerTxCents)
	case perPer > s.cfg.MaxPerPeriodCents:
		return w, fmt.Errorf("per_period_usd is %d cents, above the ceiling CHAINSYNC_MAX_PER_PERIOD_USD (%d cents)", perPer, s.cfg.MaxPerPeriodCents)
	}
	return wanted{caps: chain.Caps{PerTxCents: perTx, PerPeriodCents: perPer, PeriodSecs: uint64(g.PeriodSec)},
		expires: g.Expiry, hash: g.TokenHash, agent: s.cfg.GatewayAddress}, nil
}

// differences lists the fields in which the chain's record differs from the log's.
func (w wanted) differences(c *onChain) []string {
	var d []string
	if c.Agent != w.agent {
		d = append(d, "agent")
	}
	if c.TokenHash != w.hash {
		d = append(d, "token_hash")
	}
	if c.Caps.PerTx != w.caps.PerTxCents || c.Caps.PerPeriod != w.caps.PerPeriodCents || c.Caps.PeriodSec != w.caps.PeriodSecs {
		d = append(d, "caps")
	}
	if c.Expires != strconv.FormatInt(w.expires.UnixNano(), 10) {
		d = append(d, "expires")
	}
	return d
}

func (s *Syncer) reconcileDelegations(ctx context.Context) error {
	if err := s.scanLog(ctx); err != nil {
		return err
	}
	s.run.c.IgnoredForeign, s.run.c.IgnoredInvalid = s.foreign, s.invalid
	s.run.c.GrantsSeen, s.run.c.RevokesSeen = len(s.grants), len(s.revokes)
	send, paused := s.canSend()
	now := s.Now()
	var errs []error

	// Revocations first: revoking is always the safe direction.
	for _, id := range s.revIDs {
		if s.done["revoke:"+id] {
			continue
		}
		d, err := s.getDelegation(ctx, id)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if d == nil || d.Revoked {
			s.done["revoke:"+id] = true // never registered, or already revoked
			continue
		}
		if !send {
			s.run.c.WouldRevoke++
			s.run.pending = append(s.run.pending, fmt.Sprintf("revoke %s%s", id, s.why(paused)))
			s.Logf("%s: would revoke delegation %s on chain", s.mode(paused), id)
			continue
		}
		if err := s.revoke(ctx, id); err != nil {
			errs = append(errs, err)
		}
	}

	for _, id := range s.grantIDs {
		g := s.grants[id]
		if !g.Money {
			s.run.c.NonMoney++
			continue
		}
		if s.revokes[id] {
			continue // revoked in the log: never registered now; any registered copy was handled above
		}
		if !g.Expiry.After(now) {
			s.run.c.ExpiredSkipped++
			continue
		}
		w, err := s.want(g)
		if err != nil {
			s.run.c.Refused++
			s.raise("refused", id, fmt.Sprintf("delegation %s is not put on chain: %v", id, err))
			continue
		}
		d, err := s.getDelegation(ctx, id)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if d != nil {
			s.compare(id, w, d)
			continue
		}
		if !send {
			s.run.c.WouldRegister++
			s.run.pending = append(s.run.pending, fmt.Sprintf("register %s%s", id, s.why(paused)))
			s.Logf("%s: would register delegation %s (per tx %d cents, per period %d cents, %ds, agent %s)", s.mode(paused), id,
				w.caps.PerTxCents, w.caps.PerPeriodCents, w.caps.PeriodSecs, w.agent)
			continue
		}
		if err := s.register(ctx, id, w); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Syncer) mode(paused bool) string {
	if paused && !s.cfg.DryRun {
		return "PAUSED"
	}
	return "DRY RUN"
}

func (s *Syncer) why(paused bool) string {
	if s.cfg.DryRun {
		return " (dry run)"
	}
	if paused {
		return " (paused)"
	}
	return ""
}

// compare notes a delegation that is already on chain: fine if it matches the log, an alert if
// not. A differing record is NEVER overwritten (the contract would not allow it, and a human has
// to decide which side is right).
func (s *Syncer) compare(id string, w wanted, d *onChain) {
	if diff := w.differences(d); len(diff) > 0 {
		s.run.c.Diverged++
		s.raise("diverged", id, fmt.Sprintf("delegation %s on chain differs from the log record in: %s. Nothing was changed.", id, strings.Join(diff, ", ")))
		return
	}
	if d.Revoked && !s.revokes[id] {
		s.run.c.Diverged++
		s.raise("diverged", id, fmt.Sprintf("delegation %s is revoked on chain but the log has no revoke record for it. Nothing was changed.", id))
		return
	}
	s.run.c.AlreadyRegistered++
}

func (s *Syncer) account(res *chain.TxResult) {
	s.run.c.TxsSent++
	if res != nil {
		s.run.c.GasUsed += res.GasUsed
	}
}

func (s *Syncer) register(ctx context.Context, id string, w wanted) error {
	msg, err := chain.RegisterMsg(id, w.agent, w.hash, w.caps, w.expires)
	if err != nil {
		return fmt.Errorf("register %s: %w", id, err)
	}
	res, execErr := s.admin.ExecuteTx(ctx, s.cfg.Contracts.Delegations, msg, nil)
	if res != nil {
		s.account(res)
	}
	if execErr == nil {
		s.run.c.Registered++
		s.Logf("registered delegation %s on chain, tx %s", id, res.Hash)
		return nil
	}
	// Whatever went wrong (not included in time, a duplicate id, node trouble), ask the chain.
	d, qerr := s.getDelegation(ctx, id)
	switch {
	case qerr != nil:
		return fmt.Errorf("register %s: %w (and the chain could not be asked what it holds: %v)", id, execErr, qerr)
	case d == nil:
		return fmt.Errorf("register %s: %w", id, execErr)
	}
	s.compare(id, w, d) // matches: success despite the lost confirmation; differs: an alert
	s.Logf("register %s reported %v, but the chain holds the delegation", id, execErr)
	return nil
}

func (s *Syncer) revoke(ctx context.Context, id string) error {
	msg, err := chain.RevokeMsg(id)
	if err != nil {
		return err
	}
	res, execErr := s.admin.ExecuteTx(ctx, s.cfg.Contracts.Delegations, msg, nil)
	if res != nil {
		s.account(res)
	}
	if execErr == nil {
		s.run.c.RevokedOnChain++
		s.done["revoke:"+id] = true
		s.Logf("revoked delegation %s on chain, tx %s", id, res.Hash)
		return nil
	}
	d, qerr := s.getDelegation(ctx, id)
	switch {
	case qerr != nil:
		return fmt.Errorf("revoke %s: %w (and the chain could not be asked what it holds: %v)", id, execErr, qerr)
	case d != nil && !d.Revoked:
		return fmt.Errorf("revoke %s: %w", id, execErr)
	}
	s.done["revoke:"+id] = true
	s.Logf("revoke %s reported %v, but the chain shows it revoked", id, execErr)
	return nil
}
