package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"glassbox/lib"
	"glassbox/lib/cache"
	"glassbox/lib/delegation"
	"glassbox/lib/events"
	"glassbox/lib/secrets"
)

// Gateway is the single choke point between agents and anything with side effects.
type Gateway struct {
	manifests map[string]Manifest
	runner    Runner
	signer    *lib.Signer // signs agent.action and gateway.block
	payer     *lib.Signer // signs payout.sent (set where payouts settle outside the request, see MobileRail)
	// pausedFile is the payout kill switch (PAYOUT_PAUSED_FILE): while the file exists no payout starts.
	pausedFile string
	// dailyCapCents is PAYOUT_DAILY_CAP_USD in cents across all rails; 0 means no cap.
	dailyCapCents int64
	ledger        *lib.LogClient
	apiURL        string
	internal      string
	// payoutToken (PAYOUT_TOKEN), when set, is what the gateway presents to change payout state
	// (POST /internal/payouts/...), instead of the internal token many services share.
	payoutToken string
	// internalSrc, when set, supplies the internal token and lets it rotate; internal is then only
	// the value at start.
	internalSrc *secrets.Source
	httpc       *http.Client
	now         func() time.Time

	mu        sync.Mutex
	rootPub   ed25519.PublicKey
	rulesDID  string
	charity   string
	revoked   map[string]time.Time // token_hash -> cache expiry; only positive results are cached
	revokeTTL time.Duration
	// Optional Valkey (VALKEY_ENABLED=1), nil or disabled otherwise. It shares "this token is revoked"
	// between replicas and with the API. It can only add a refusal: the API still decides every call.
	cache *cache.Client
	// How long a gateway remembers, in Valkey, that the API called a token's delegation active
	// (VALKEY_DELEGATION_TTL_SECONDS). Zero turns this off. Only for tools other than treasury.pay.
	delegationTTL time.Duration
	// Optional NATS notifications (NATS_ENABLED=1); nil or disabled otherwise. Never an input to a decision.
	events *events.Client
}

func (g *Gateway) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("POST /mcp/{server}", g.handleMCP)
	return mux
}

// callBody accepts the Python client's {"tool","args"} and MCP JSON-RPC tools/call.
type callBody struct {
	Tool   string          `json:"tool"`
	Args   json.RawMessage `json:"args"`
	Method string          `json:"method"`
	ID     json.RawMessage `json:"id"`
	Params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"params"`
}

func (g *Gateway) handleMCP(w http.ResponseWriter, r *http.Request) {
	// Step 1: no token, no call.
	tokStr, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Biscuit ")
	if !ok || strings.TrimSpace(tokStr) == "" {
		http.Error(w, "missing Biscuit token", http.StatusUnauthorized)
		return
	}
	token, err := decodeToken(strings.TrimSpace(tokStr))
	if err != nil {
		http.Error(w, "malformed Biscuit token", http.StatusUnauthorized)
		return
	}
	var body callBody
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		lib.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	rpc := body.Method == "tools/call"
	tool, args := body.Tool, body.Args
	if rpc {
		tool, args = body.Params.Name, body.Params.Arguments
	}
	if server := r.PathValue("server"); tool != "" && !strings.Contains(tool, ".") {
		tool = server + "." + tool
	} else if !strings.HasPrefix(tool, server+".") {
		lib.WriteError(w, http.StatusBadRequest, "tool does not belong to this MCP server")
		return
	}
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	res, status := g.process(r.Context(), token, tool, args)
	if rpc {
		resp := map[string]any{"jsonrpc": "2.0", "id": body.ID}
		if status == http.StatusOK {
			resp["result"] = map[string]any{"content": []any{map[string]any{"type": "text", "text": string(res["result"].(json.RawMessage))}}, "isError": false}
		} else {
			resp["error"] = map[string]any{"code": -32000 - status, "message": res["error"], "data": res}
		}
		lib.WriteJSON(w, http.StatusOK, resp)
		return
	}
	if status == http.StatusOK {
		lib.WriteJSON(w, status, res["result"])
		return
	}
	lib.WriteJSON(w, status, res)
}

// process runs the per-call algorithm (spec section 8) and returns the body and HTTP status.
func (g *Gateway) process(ctx context.Context, token []byte, tool string, args json.RawMessage) (map[string]any, int) {
	argsHash := lib.SHA256Hex(mustJCS(args))
	tokenHash := lib.SHA256Hex(token)
	var argMap map[string]json.RawMessage
	_ = json.Unmarshal(args, &argMap)
	caseID := strField(argMap, "case_id")

	deny := func(delegationID, check, detail string, status int) (map[string]any, int) {
		subject := boundedField(firstNonEmpty(caseID, delegationID, "token_"+tokenHash[7:19]))
		idx, err := g.appendRecord(ctx, "gateway.block", subject, gatewayBlockBody(delegationID, tool, argsHash, check))
		out := map[string]any{"error": "denied: " + detail, "failed_check": check}
		if err != nil {
			log.Printf("could not log gateway.block: %v", err)
		} else {
			out["log_index"] = idx
		}
		g.audit(ctx, delegationID, tool, argsHash, "", "deny", check, idx)
		g.events.Publish("alert.gateway_block", events.GatewayBlock{DelegationID: delegationID, Tool: tool, FailedCheck: check, LogIndex: idx})
		return out, status
	}

	// Step 2: verify the token signature chain back to the charity root key.
	pub, rulesDID, err := g.keys(ctx)
	if err != nil {
		return map[string]any{"error": "gateway cannot reach the case API"}, http.StatusServiceUnavailable
	}
	if err := delegation.VerifySignature(pub, token); err != nil {
		return deny("", "token_signature", "token is not signed by this charity", http.StatusForbidden)
	}
	manifest, registered := g.manifests[tool]
	if !registered {
		return deny("", "tool_not_registered", "no sandbox profile for "+tool, http.StatusForbidden)
	}

	// Steps 3-4: revocation and facts from trusted sources only.
	if g.knownRevoked(tokenHash) {
		return deny("", "token_revoked", "delegation was revoked", http.StatusForbidden)
	}
	req := delegation.Request{Tool: tool, Now: g.now()}
	delegationID := ""
	var verifiedApproval *lib.Approval
	var periodCap, periodSecs int64
	if tool == "treasury.pay" {
		var pc payoutContext
		if err := g.post(ctx, "/internal/payout-context", map[string]string{"case_id": caseID, "token_hash": tokenHash}, &pc); err != nil {
			return map[string]any{"error": "gateway cannot reach the case API"}, http.StatusServiceUnavailable
		}
		delegationID = pc.DelegationID
		if !pc.Known {
			return deny("", "token_unknown", "this token was never issued", http.StatusForbidden)
		}
		if pc.Revoked {
			g.markRevoked(tokenHash)
			return deny(delegationID, "token_revoked", "delegation was revoked or expired", http.StatusForbidden)
		}
		// Step 5: arguments must match the signed approval exactly.
		if pc.Approval == nil {
			return deny(delegationID, "approval_valid", pc.ApprovalProblem, http.StatusForbidden)
		}
		ap := *pc.Approval
		if err := ap.Verify(rulesDID, caseID, g.now()); err != nil || !pc.ApprovalValid {
			why := pc.ApprovalProblem
			if err != nil {
				why = err.Error()
			}
			return deny(delegationID, "approval_valid", why, http.StatusForbidden)
		}
		if !argsMatchApproval(argMap, ap) {
			return deny(delegationID, "args_match_approval", "tool arguments do not match the signed approval", http.StatusForbidden)
		}
		verifiedApproval = &ap
		periodCap, periodSecs = pc.Caps.PerPeriodCents, pc.Caps.PeriodSecs
		amount := lib.Cents(ap.AmountUSD) // from the approval, never from the agent's arguments
		period := pc.PeriodTotalCents + amount
		req.AmountCents, req.PeriodTotalCents = &amount, &period
		req.ApprovalValid, req.RecipientVerified = true, pc.RecipientVerified
	} else {
		// A very recent "active" answer may come from Valkey instead of the API. Revocation was checked
		// above, and revoking removes this entry, so it can be stale only if the API could not reach
		// Valkey, and then for at most delegationTTL. The token's own expiry is checked in step 6.
		if id, ok := g.cachedActive(tokenHash); ok {
			delegationID = id
		} else {
			var st struct {
				Known        bool   `json:"known"`
				Revoked      bool   `json:"revoked"`
				DelegationID string `json:"delegation_id"`
			}
			if err := g.post(ctx, "/internal/delegation-status", map[string]string{"token_hash": tokenHash}, &st); err != nil {
				return map[string]any{"error": "gateway cannot reach the case API"}, http.StatusServiceUnavailable
			}
			delegationID = st.DelegationID
			if !st.Known {
				return deny("", "token_unknown", "this token was never issued", http.StatusForbidden)
			}
			if st.Revoked {
				g.markRevoked(tokenHash)
				return deny(delegationID, "token_revoked", "delegation was revoked or expired", http.StatusForbidden)
			}
			g.rememberActive(tokenHash, delegationID)
		}
	}

	// Step 6: the Biscuit authorizer. (Cedar organisation policy is a later addition.)
	if v := delegation.Authorize(pub, token, req); v.Err != nil {
		log.Printf("gateway: denied %s for %s: %v", tool, delegationID, v.Err)
		return deny(delegationID, v.FailedCheck, "delegation check failed: "+v.FailedCheck, http.StatusForbidden)
	}

	// Step 8: run the tool.
	out, err := g.runner.Run(ctx, Call{Tool: tool, Args: args, Manifest: manifest, Secrets: secretsFor(manifest),
		Verified: Verified{Approval: verifiedApproval, DelegationID: delegationID, PeriodCapCents: periodCap, PeriodSecs: periodSecs}})
	if err != nil {
		var te toolError
		status := http.StatusBadGateway
		if errors.As(err, &te) {
			status = te.status
		}
		return map[string]any{"error": err.Error()}, status
	}
	// Step 9: log the allowed action with args and result hashes. (A read-only polling tool opts out in its manifest; see Manifest.LogAllowed.)
	if !manifest.logsAllowedCalls() {
		return map[string]any{"result": json.RawMessage(out)}, http.StatusOK
	}
	resultHash := lib.SHA256Hex(mustJCS(out))
	idx, err := g.appendRecord(ctx, "agent.action", boundedField(firstNonEmpty(caseID, delegationID)), agentActionBody(delegationID, tool, argsHash, resultHash))
	if err != nil {
		log.Printf("could not log agent.action: %v", err)
	}
	g.audit(ctx, delegationID, tool, argsHash, resultHash, "allow", "", idx)
	return map[string]any{"result": json.RawMessage(out)}, http.StatusOK
}

type toolError struct {
	msg    string
	status int
}

func (e toolError) Error() string { return e.msg }

func argsMatchApproval(args map[string]json.RawMessage, ap lib.Approval) bool {
	var amount float64
	if raw, ok := args["amount_usd"]; !ok || json.Unmarshal(raw, &amount) != nil {
		return false
	}
	if strField(args, "case_id") != ap.CaseID || strField(args, "recipient_commitment") != ap.RecipientCommitment || lib.Cents(amount) != lib.Cents(ap.AmountUSD) {
		return false
	}
	if raw, ok := args["approval"]; ok { // if the agent passed the approval along, it must be the real one
		var passed lib.Approval
		if json.Unmarshal(raw, &passed) != nil || passed != ap {
			return false
		}
	}
	return true
}

type payoutContext struct {
	DelegationID      string        `json:"delegation_id"`
	Known             bool          `json:"delegation_known"`
	Revoked           bool          `json:"revoked"`
	Approval          *lib.Approval `json:"approval"`
	ApprovalValid     bool          `json:"approval_valid"`
	ApprovalProblem   string        `json:"approval_problem"`
	RecipientVerified bool          `json:"recipient_verified"`
	PeriodTotalCents  int64         `json:"period_total_cents"`
	Caps              struct {
		PerPeriodCents int64 `json:"per_period_cents"`
		PeriodSecs     int64 `json:"period_secs"`
	} `json:"caps"`
}

// ---- revocation cache: positives only, at most revokeTTL ----

func (g *Gateway) knownRevoked(tokenHash string) bool {
	g.mu.Lock()
	exp, ok := g.revoked[tokenHash]
	if ok && g.now().After(exp) {
		delete(g.revoked, tokenHash)
		ok = false
	}
	g.mu.Unlock()
	if ok {
		return true
	}
	// Another replica, or the API's revoke endpoint, may have published it. A miss or an error means
	// only "not known here": the caller goes on to the API, which is the authority.
	if g.cache.Active() {
		if hit, err := g.cache.Exists(context.Background(), cache.RevokedKey(g.cache, tokenHash)); err == nil && hit {
			g.rememberRevoked(tokenHash)
			return true
		}
	}
	return false
}

func (g *Gateway) markRevoked(tokenHash string) {
	g.rememberRevoked(tokenHash)
	if g.cache.Active() {
		// Best effort: the local entry above already denies on this replica.
		if err := g.cache.SetEx(context.Background(), cache.RevokedKey(g.cache, tokenHash), "1", cache.RevokedTTL); err != nil {
			log.Printf("valkey: could not publish a revoked token: %v", err)
		}
	}
}

// cachedActive returns the delegation id from a recent "active" answer, if Valkey holds one.
func (g *Gateway) cachedActive(tokenHash string) (string, bool) {
	if g.delegationTTL <= 0 || !g.cache.Active() {
		return "", false
	}
	id, ok, err := g.cache.Get(context.Background(), cache.DelegationKey(g.cache, tokenHash))
	if err != nil || !ok || id == "" {
		return "", false
	}
	return id, true
}

// rememberActive keeps an "active" answer for delegationTTL. Only active answers are kept: an unknown
// token may be issued a moment later, and a revoked one is remembered by markRevoked.
func (g *Gateway) rememberActive(tokenHash, delegationID string) {
	if g.delegationTTL <= 0 || delegationID == "" || !g.cache.Active() {
		return
	}
	_ = g.cache.SetEx(context.Background(), cache.DelegationKey(g.cache, tokenHash), delegationID, g.delegationTTL)
}

func (g *Gateway) rememberRevoked(tokenHash string) {
	g.mu.Lock()
	g.revoked[tokenHash] = g.now().Add(g.revokeTTL)
	g.mu.Unlock()
}

// ---- plumbing ----

func (g *Gateway) keys(ctx context.Context) (ed25519.PublicKey, string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.rootPub != nil {
		return g.rootPub, g.rulesDID, nil
	}
	var c struct {
		RootDID  string `json:"root_did"`
		RulesDID string `json:"rules_did"`
	}
	if err := g.get(ctx, "/v1/charity", &c); err != nil {
		return nil, "", err
	}
	pub, err := lib.PubFromDID(c.RootDID)
	if err != nil {
		return nil, "", err
	}
	g.rootPub, g.rulesDID, g.charity = pub, c.RulesDID, c.RootDID
	return g.rootPub, g.rulesDID, nil
}

func (g *Gateway) appendRecord(ctx context.Context, typ, subject string, body map[string]any) (uint64, error) {
	g.mu.Lock()
	charity := g.charity
	g.mu.Unlock()
	rec := lib.NewRecord(typ, charity, subject, body)
	if err := rec.Sign(g.signer); err != nil {
		return 0, err
	}
	res, err := g.ledger.Append(ctx, rec)
	return res.Index, err
}

func (g *Gateway) audit(ctx context.Context, delegationID, tool, argsHash, resultHash, decision, failed string, idx uint64) {
	if delegationID == "" {
		return // no delegation row to attach to; the signed record on the log still exists
	}
	i := int64(idx)
	_ = g.post(ctx, "/internal/agent-actions", map[string]any{"delegation_id": delegationID, "tool": tool, "args_hash": argsHash,
		"result_hash": resultHash, "decision": decision, "failed_check": failed, "log_index": i}, nil)
}

func (g *Gateway) post(ctx context.Context, path string, in, out any) error {
	return g.api(ctx, http.MethodPost, path, in, out)
}
func (g *Gateway) get(ctx context.Context, path string, out any) error {
	return g.api(ctx, http.MethodGet, path, nil, out)
}

func (g *Gateway) api(ctx context.Context, method, path string, in, out any) error {
	var payload []byte
	if in != nil {
		payload, _ = json.Marshal(in)
	}
	send := func() (*http.Response, error) {
		var rdr io.Reader
		if payload != nil {
			rdr = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, g.apiURL+path, rdr)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		tok := g.internalToken()
		if g.payoutToken != "" && method == http.MethodPost && strings.HasPrefix(path, "/internal/payouts/") {
			tok = g.payoutToken
		}
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		return g.httpc.Do(req)
	}
	resp, err := send()
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusUnauthorized && g.internalSrc != nil && g.internalSrc.RefreshOnFailure(ctx) {
		// The internal token may have been rotated: retry once with the refreshed value.
		resp.Body.Close()
		if resp, err = send(); err != nil {
			return err
		}
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		var e struct{ Error string }
		_ = json.Unmarshal(data, &e)
		return toolError{fmt.Sprintf("api %s: %s", path, firstNonEmpty(e.Error, resp.Status)), resp.StatusCode}
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

// internalToken is the current internal token (rotating when it comes from Secrets Manager).
func (g *Gateway) internalToken() string {
	if g.internalSrc != nil {
		return g.internalSrc.Value()
	}
	return g.internal
}

func decodeToken(s string) ([]byte, error) {
	if b, err := base64.URLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawURLEncoding.DecodeString(s)
}

func mustJCS(raw []byte) []byte {
	c, err := lib.JCSRaw(raw)
	if err != nil {
		return raw
	}
	return c
}

func strField(m map[string]json.RawMessage, k string) string {
	var s string
	_ = json.Unmarshal(m[k], &s)
	return s
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
