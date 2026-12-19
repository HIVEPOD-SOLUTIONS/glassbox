package main

// Treasury controls from the staff dashboard. See docs/treasury-controls.md.
//
//	GET  /v1/treasury/chain                     the on-chain treasury's configuration, pending changes and balance (any staff)
//	GET  /v1/treasury/catalog                   the actions an administrator may request, described for a form (any staff)
//	GET  /v1/treasury/actions                   recent requests and what became of them (any staff)
//	POST /v1/treasury/actions                   request an action (admin)
//	POST /v1/treasury/actions/{id}/approve      a second administrator approves it: the API signs and sends it (admin)
//	POST /v1/treasury/actions/{id}/reject       decline it, or withdraw one's own request (admin)
//
// What a request can be is fixed by chain.TreasuryActions: nothing outside that catalog is ever sent, and each action's
// parameters are validated and turned into the contract message before anything is stored. The API sends it with the admin
// key it holds (ME_TREASURY_ADMIN_KMS_KEY in production, ME_TREASURY_ADMIN_KEY_HEX in development). That key has the contract's admin rights, so
// the controls that guard it are in this file and not in the web page: only the safety actions (pause, cancel a pending
// change, tighten the global cap) go out on one administrator's say-so, and every other action waits for a different
// administrator to approve it. The treasury's own waiting periods then apply on chain, so a change that loosens something
// still lands only after its delay and can be cancelled in that time.

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"glassbox/lib"
	"glassbox/lib/chain"
)

// treasuryChain is the part of chain.Client the controls use.
type treasuryChain interface {
	SmartQuery(ctx context.Context, contract string, query []byte) ([]byte, error)
	Execute(ctx context.Context, contract string, msg []byte, funds []chain.Coin) (string, error)
	Address() string
}

// treasuryActionTTL is how long a requested treasury change may wait for its approval.
const treasuryActionTTL = 7 * 24 * time.Hour

type treasuryAdmin struct {
	chain    treasuryChain
	contract string
	prefix   string
	canSign  bool   // false: no admin key is configured, so status can be read but nothing sent
	multisig string // ME_MULTISIG_CONTRACT: the multisig that holds the admin powers, when there is one (read-only here: it is never signed for)
	selfOK   bool   // TREASURY_ALLOW_SELF_APPROVAL=1: a lone administrator may approve their own request (development, single-admin charities)
}

// initTreasuryAdmin builds the controls from the environment, or returns nil when ME_TREASURY_CONTRACT is not set (the feature is
// then off). With the contract and chain settings but no admin key it is read-only.
func initTreasuryAdmin(getenv func(string) string) (*treasuryAdmin, error) {
	contract := strings.TrimSpace(getenv("ME_TREASURY_CONTRACT"))
	if contract == "" {
		return nil, nil
	}
	selfOK := getenv("TREASURY_ALLOW_SELF_APPROVAL") == "1"
	hasKey := strings.TrimSpace(getenv("ME_TREASURY_ADMIN_KMS_KEY")) != "" || strings.TrimSpace(getenv("ME_TREASURY_ADMIN_KEY_HEX")) != ""
	dev := getenv("GLASSBOX_DEV_KEYS") == "1"
	if selfOK && !dev {
		// The second approver is the whole of the two-person rule. Letting one administrator approve their
		// own request is a development convenience, not something to switch on beside a real treasury.
		return nil, errors.New("treasury controls: TREASURY_ALLOW_SELF_APPROVAL=1 is only accepted with GLASSBOX_DEV_KEYS=1 (development)")
	}
	if mode := strings.ToLower(strings.TrimSpace(getenv("STAFF_AUTH"))); hasKey && !dev && mode != "passkey" {
		// With the shared staff token anyone holding it names any staff id they like, so "a second
		// administrator" is whoever the first one says it is. The two-person rule needs per-person sign-in.
		return nil, errors.New("treasury controls: a treasury admin key is configured, so STAFF_AUTH must be passkey (every administrator signs in as themselves); the shared staff token cannot enforce a second approver")
	}
	var cfg chain.Config
	if hasKey {
		var err error
		if cfg, err = chain.ConfigFromEnv(getenv, "ME_TREASURY_ADMIN_KMS_KEY", "ME_TREASURY_ADMIN_KEY_HEX"); err != nil {
			return nil, fmt.Errorf("treasury controls: %w", err)
		}
	} else {
		// Read-only: the same chain settings, a throwaway key that is never used to sign.
		for _, n := range []string{"ME_REST_URL", "ME_CHAIN_ID", "ME_BECH32_PREFIX"} {
			if strings.TrimSpace(getenv(n)) == "" {
				return nil, fmt.Errorf("treasury controls: ME_TREASURY_CONTRACT is set but %s is not", n)
			}
		}
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		key[0] |= 1
		cfg = chain.Config{RESTURL: strings.TrimSpace(getenv("ME_REST_URL")), ChainID: strings.TrimSpace(getenv("ME_CHAIN_ID")),
			Bech32Prefix: strings.TrimSpace(getenv("ME_BECH32_PREFIX")), FeeDenom: "x", FeeAmount: "0", GasLimit: 1, PrivateKey: key}
	}
	c, err := chain.NewClient(cfg)
	if err != nil {
		return nil, fmt.Errorf("treasury controls: %w", err)
	}
	if err := chain.CheckBech32(contract, cfg.Bech32Prefix); err != nil {
		return nil, fmt.Errorf("treasury controls: ME_TREASURY_CONTRACT %w", err)
	}
	if hasKey {
		log.Printf("api: treasury controls on, signing as %s for %s", c.Address(), contract)
	} else {
		log.Printf("api: treasury controls read-only (no ME_TREASURY_ADMIN_KMS_KEY or ME_TREASURY_ADMIN_KEY_HEX) for %s", contract)
	}
	ms := strings.TrimSpace(getenv("ME_MULTISIG_CONTRACT"))
	if ms != "" {
		if err := chain.CheckBech32(ms, cfg.Bech32Prefix); err != nil {
			return nil, fmt.Errorf("treasury controls: ME_MULTISIG_CONTRACT %w", err)
		}
	}
	return &treasuryAdmin{chain: c, contract: contract, prefix: cfg.Bech32Prefix, canSign: hasKey, selfOK: selfOK, multisig: ms}, nil
}

func (a *App) treasuryRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/treasury/chain", a.staff(rolesAnyone, a.treasuryChainStatus))
	mux.HandleFunc("GET /v1/treasury/catalog", a.staff(rolesAnyone, a.treasuryCatalog))
	mux.HandleFunc("POST /v1/treasury/multisig-command", a.staff(rolesAdmin, a.multisigCommand))
	mux.HandleFunc("GET /v1/cases/{id}/chain-check", a.staff(rolesAnyone, a.caseChainCheck))
	mux.HandleFunc("GET /v1/cases/{id}/activity", a.staff(rolesAnyone, a.caseActivity))
	mux.HandleFunc("GET /v1/treasury/actions", a.staff(rolesAnyone, a.listTreasuryActions))
	mux.HandleFunc("POST /v1/treasury/actions", a.staff(rolesAdmin, a.createTreasuryAction))
	mux.HandleFunc("POST /v1/treasury/actions/{id}/approve", a.staff(rolesAdmin, a.approveTreasuryAction))
	mux.HandleFunc("POST /v1/treasury/actions/{id}/reject", a.staff(rolesAdmin, a.rejectTreasuryAction))
}

type onChainConfig struct {
	Admin   *string  `json:"admin"`
	Pausers []string `json:"pausers"`
}

func (t *treasuryAdmin) query(ctx context.Context, q string) (json.RawMessage, error) {
	raw, err := retryRead(ctx, func() ([]byte, error) { return t.chain.SmartQuery(ctx, t.contract, []byte(`{"`+q+`":{}}`)) })
	if err != nil {
		return nil, fmt.Errorf("the chain did not answer the %s query: %w", q, err)
	}
	return raw, nil
}

func (a *App) treasuryChainStatus(w http.ResponseWriter, r *http.Request, _ Staff) error {
	t := a.tadmin
	if t == nil {
		lib.WriteJSON(w, http.StatusOK, map[string]any{"configured": false})
		return nil
	}
	cfgRaw, err := t.query(r.Context(), "config")
	if err != nil {
		return fail(http.StatusBadGateway, "%v", err)
	}
	var cfg onChainConfig
	_ = json.Unmarshal(cfgRaw, &cfg)
	out := map[string]any{
		"configured":              true,
		"contract":                t.contract,
		"can_sign":                t.canSign,
		"controls_enabled":        cfg.Admin != nil,
		"require_second_approver": !t.selfOK,
		"config":                  cfgRaw,
	}
	if t.canSign {
		out["signer_address"] = t.chain.Address()
		out["signer_is_admin"] = cfg.Admin != nil && *cfg.Admin == t.chain.Address()
	}
	a.addAuthority(r.Context(), out, cfg)
	if bal, err := t.query(r.Context(), "balance"); err == nil {
		out["balance"] = bal
	}
	if gs, err := t.query(r.Context(), "global_spent"); err == nil {
		out["global_spent"] = gs
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (a *App) treasuryCatalog(w http.ResponseWriter, _ *http.Request, _ Staff) error {
	type item struct {
		Name        string              `json:"name"`
		Label       string              `json:"label"`
		Description string              `json:"description"`
		Timing      string              `json:"timing"`
		Immediate   bool                `json:"immediate"`
		Params      []chain.ActionParam `json:"params"`
	}
	var out []item
	for _, ac := range chain.TreasuryActions() {
		out = append(out, item{ac.Name, ac.Label, ac.Description, ac.Timing, ac.Immediate, append([]chain.ActionParam{}, ac.Params...)})
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

// checkSigner refuses before anything is stored or sent when the server's chain key could not do the action: the treasury has
// no admin, or the key is not the admin (a pauser may pause).
func (a *App) checkSigner(ctx context.Context, action string) error {
	t := a.tadmin
	if t == nil {
		return fail(http.StatusServiceUnavailable, "treasury controls are not configured on this server (ME_TREASURY_CONTRACT)")
	}
	if !t.canSign {
		return fail(http.StatusServiceUnavailable, "this server has no treasury admin key (ME_TREASURY_ADMIN_KMS_KEY), so it can show the treasury but not change it")
	}
	raw, err := t.query(ctx, "config")
	if err != nil {
		return fail(http.StatusBadGateway, "%v", err)
	}
	var cfg onChainConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return fail(http.StatusBadGateway, "the treasury's configuration was unreadable")
	}
	if cfg.Admin == nil {
		return fail(http.StatusConflict, "this treasury was deployed without admin controls, so none of these can be changed: redeploy it with an admin set (docs/me-testnet.md)")
	}
	me := t.chain.Address()
	if *cfg.Admin == me {
		return nil
	}
	if action == "pause" {
		for _, p := range cfg.Pausers {
			if p == me {
				return nil
			}
		}
	}
	return fail(http.StatusConflict, "this server's chain key (%s) is not the treasury's admin (%s)", me, *cfg.Admin)
}

type treasuryActionRow struct {
	ID          string          `json:"id"`
	Action      string          `json:"action"`
	Label       string          `json:"label"`
	Params      json.RawMessage `json:"params"`
	Msg         json.RawMessage `json:"msg"`
	Status      string          `json:"status"`
	RequestedBy staffRef        `json:"requested_by"`
	RequestedAt time.Time       `json:"requested_at"`
	Note        string          `json:"note,omitempty"`
	DecidedBy   *staffRef       `json:"decided_by,omitempty"`
	DecidedAt   *time.Time      `json:"decided_at,omitempty"`
	TxHash      string          `json:"tx_hash,omitempty"`
	Error       string          `json:"error,omitempty"`
	Immediate   bool            `json:"immediate"`
}

type staffRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

const treasuryActionCols = `ta.id, ta.action, ta.params, ta.msg, ta.status, ta.requested_by, rq.display_name, ta.requested_at, COALESCE(ta.note,''),
	ta.decided_by, COALESCE(dc.display_name,''), ta.decided_at, COALESCE(ta.tx_hash,''), COALESCE(ta.error,'')`
const treasuryActionFrom = ` FROM treasury_actions ta JOIN staff rq ON rq.id = ta.requested_by LEFT JOIN staff dc ON dc.id = ta.decided_by`

func scanTreasuryAction(row pgx.Row) (treasuryActionRow, error) {
	var t treasuryActionRow
	var decidedBy *string
	var decidedName string
	if err := row.Scan(&t.ID, &t.Action, &t.Params, &t.Msg, &t.Status, &t.RequestedBy.ID, &t.RequestedBy.Name, &t.RequestedAt, &t.Note,
		&decidedBy, &decidedName, &t.DecidedAt, &t.TxHash, &t.Error); err != nil {
		return t, err
	}
	if decidedBy != nil {
		t.DecidedBy = &staffRef{ID: *decidedBy, Name: decidedName}
	}
	if ac, ok := chain.FindTreasuryAction(t.Action); ok {
		t.Label, t.Immediate = ac.Label, ac.Immediate
	}
	return t, nil
}

func (a *App) loadTreasuryAction(ctx context.Context, id string) (treasuryActionRow, error) {
	var t treasuryActionRow
	err := a.tx(ctx, func(tx pgx.Tx) error {
		var err error
		t, err = scanTreasuryAction(tx.QueryRow(ctx, `SELECT `+treasuryActionCols+treasuryActionFrom+` WHERE ta.id=$1`, id))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return t, fail(http.StatusNotFound, "no such treasury request")
	}
	return t, err
}

func (a *App) listTreasuryActions(w http.ResponseWriter, r *http.Request, _ Staff) error {
	out := []treasuryActionRow{}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		rows, err := tx.Query(r.Context(), `SELECT `+treasuryActionCols+treasuryActionFrom+` ORDER BY ta.requested_at DESC LIMIT 100`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			t, err := scanTreasuryAction(rows)
			if err != nil {
				return err
			}
			out = append(out, t)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (a *App) createTreasuryAction(w http.ResponseWriter, r *http.Request, s Staff) error {
	var in struct {
		Action string         `json:"action"`
		Params map[string]any `json:"params"`
		Note   string         `json:"note"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	ac, ok := chain.FindTreasuryAction(in.Action)
	if !ok {
		return fail(http.StatusBadRequest, "%q is not a treasury action", in.Action)
	}
	if len(in.Note) > 500 {
		return fail(http.StatusBadRequest, "the note may be at most 500 characters")
	}
	if in.Params == nil {
		in.Params = map[string]any{}
	}
	if a.tadmin == nil {
		return fail(http.StatusServiceUnavailable, "treasury controls are not configured on this server (ME_TREASURY_CONTRACT)")
	}
	msg, err := ac.Build(in.Params, a.tadmin.prefix)
	if err != nil {
		return fail(http.StatusBadRequest, "%v", err)
	}
	if err := a.checkSigner(r.Context(), ac.Name); err != nil {
		return err
	}
	params, _ := json.Marshal(in.Params)
	id := lib.NewID("tra")
	err = a.tx(r.Context(), func(tx pgx.Tx) error {
		_, err := tx.Exec(r.Context(), `INSERT INTO treasury_actions (id, charity_id, action, params, msg, status, requested_by, note)
			VALUES ($1,$2,$3,$4,$5,'pending',$6,NULLIF($7,''))`, id, a.charityID, ac.Name, params, string(msg), s.ID, in.Note)
		if err != nil || ac.Immediate {
			return err
		}
		return a.notifyStaff(r.Context(), tx, rolesAdmin, "treasury_action", nil, id)
	})
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" {
		return fail(http.StatusConflict, "an identical request is already waiting for approval")
	}
	if err != nil {
		return err
	}
	if ac.Immediate {
		row, err := a.sendTreasuryAction(r.Context(), id, s)
		if err != nil {
			return err
		}
		lib.WriteJSON(w, http.StatusCreated, row)
		return nil
	}
	row, err := a.loadTreasuryAction(r.Context(), id)
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusCreated, row)
	return nil
}

func (a *App) approveTreasuryAction(w http.ResponseWriter, r *http.Request, s Staff) error {
	id := r.PathValue("id")
	row, err := a.loadTreasuryAction(r.Context(), id)
	if err != nil {
		return err
	}
	if row.Status != "pending" {
		return fail(http.StatusConflict, "this request is %s, not waiting for approval", row.Status)
	}
	if row.RequestedBy.ID == s.ID && (a.tadmin == nil || !a.tadmin.selfOK) {
		return fail(http.StatusForbidden, "a different administrator must approve a request you made")
	}
	out, err := a.sendTreasuryAction(r.Context(), id, s)
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (a *App) rejectTreasuryAction(w http.ResponseWriter, r *http.Request, s Staff) error {
	id := r.PathValue("id")
	var n int64
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		tag, err := tx.Exec(r.Context(), `UPDATE treasury_actions SET status='rejected', decided_by=$2, decided_at=now() WHERE id=$1 AND status='pending'`, id, s.ID)
		n = tag.RowsAffected()
		return err
	})
	if err != nil {
		return err
	}
	if n == 0 {
		if _, err := a.loadTreasuryAction(r.Context(), id); err != nil {
			return err
		}
		return fail(http.StatusConflict, "this request is no longer waiting")
	}
	row, err := a.loadTreasuryAction(r.Context(), id)
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, row)
	return nil
}

// sendTreasuryAction claims a pending request (so two approvers cannot send it twice), signs and sends it, and records what the
// chain said. The chain call is outside any database transaction: it takes seconds.
func (a *App) sendTreasuryAction(ctx context.Context, id string, by Staff) (treasuryActionRow, error) {
	var msg []byte
	var action string
	err := a.tx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `UPDATE treasury_actions SET status='executing', decided_by=$2, decided_at=now()
			WHERE id=$1 AND status='pending' AND requested_at > now() - make_interval(secs => $3) RETURNING msg, action`, id, by.ID, treasuryActionTTL.Seconds()).Scan(&msg, &action)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		// A request that waited past its time is refused, not executed: what it asks was decided in
		// a context that may no longer hold (a reserve address, a key, a sweep), and nothing about it
		// can be edited, so the answer is a fresh request.
		var status string
		if qerr := a.tx(ctx, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT status FROM treasury_actions WHERE id=$1`, id).Scan(&status)
		}); qerr == nil && status == "pending" {
			return treasuryActionRow{}, fail(http.StatusConflict, "this request has expired (it waited more than %d days): make a new request", int(treasuryActionTTL.Hours()/24))
		}
		return treasuryActionRow{}, fail(http.StatusConflict, "this request was already handled")
	}
	if err != nil {
		return treasuryActionRow{}, err
	}
	finish := func(status, txHash, errMsg string) error {
		// Recording what the chain said must survive the caller hanging up.
		c := context.WithoutCancel(ctx)
		return a.tx(c, func(tx pgx.Tx) error {
			_, err := tx.Exec(c, `UPDATE treasury_actions SET status=$2, tx_hash=NULLIF($3,''), error=NULLIF($4,'') WHERE id=$1`, id, status, txHash, errMsg)
			return err
		})
	}
	// Nothing has been sent yet, so a key that no longer matches the treasury's admin is a plain refusal.
	if err := a.checkSigner(ctx, action); err != nil {
		var he httpErr
		msgText := err.Error()
		if errors.As(err, &he) {
			msgText = he.msg
		}
		if ferr := finish("failed", "", msgText); ferr != nil {
			return treasuryActionRow{}, ferr
		}
		return a.loadTreasuryAction(ctx, id)
	}
	hash, err := a.tadmin.chain.Execute(ctx, a.tadmin.contract, msg, nil)
	switch {
	case err == nil:
		err = finish("executed", hash, "")
	default:
		var ni *chain.NotIncludedError
		if errors.As(err, &ni) && hash != "" {
			err = finish("unconfirmed", hash, err.Error())
		} else {
			log.Printf("api: treasury action %s (%s) failed: %v", id, action, err)
			err = finish("failed", hash, err.Error())
		}
	}
	if err != nil {
		return treasuryActionRow{}, err
	}
	return a.loadTreasuryAction(ctx, id)
}
