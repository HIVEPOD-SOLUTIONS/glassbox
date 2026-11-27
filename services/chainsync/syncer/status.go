package syncer

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Alert is a condition a human has to look at. Alerts are recomputed on every run and disappear
// when the condition does.
type Alert struct {
	Kind    string    `json:"kind"`
	ID      string    `json:"id"`
	Message string    `json:"message"`
	Since   time.Time `json:"since"`
}

// Counts are the figures of the last run.
type Counts struct {
	GrantsSeen        int    `json:"grants_seen"`
	RevokesSeen       int    `json:"revokes_seen"`
	IgnoredForeign    int    `json:"ignored_foreign_signer"`
	IgnoredInvalid    int    `json:"ignored_invalid"`
	NonMoney          int    `json:"non_money_grants"`
	ExpiredSkipped    int    `json:"expired_skipped"`
	Refused           int    `json:"refused"`
	AlreadyRegistered int    `json:"already_registered"`
	Registered        int    `json:"registered"`
	RevokedOnChain    int    `json:"revoked"`
	Diverged          int    `json:"diverged"`
	Funded            int    `json:"funded"`
	FundingRefused    int    `json:"funding_refused"`
	Mirrored          int    `json:"events_mirrored"`
	TxsSent           int    `json:"txs_sent"`
	GasUsed           uint64 `json:"gas_used"`
	WouldRegister     int    `json:"would_register"`
	WouldRevoke       int    `json:"would_revoke"`
	WouldFund         int    `json:"would_fund"`
	WouldMirror       int    `json:"would_mirror"`
}

// FunderStatus is the funding budget as /status shows it.
type FunderStatus struct {
	Address     string   `json:"address,omitempty"`
	Denom       string   `json:"denom"`
	Used24h     string   `json:"used_24h"`
	DailyBudget string   `json:"daily_budget"`
	Reserve     string   `json:"reserve"`
	Balance     string   `json:"balance,omitempty"`
	Targets     []string `json:"targets"`
}

// Status is what GET /status returns.
type Status struct {
	DryRun              bool         `json:"dry_run"`
	Paused              bool         `json:"paused"`
	Runs                int          `json:"runs"`
	LastRunAt           time.Time    `json:"last_run_at,omitempty"`
	LastRunMillis       int64        `json:"last_run_ms"`
	LastOKAt            time.Time    `json:"last_ok_at,omitempty"`
	LastError           string       `json:"last_error,omitempty"`
	ConsecutiveFailures int          `json:"consecutive_failures"`
	NextRunAt           time.Time    `json:"next_run_at,omitempty"`
	Counts              Counts       `json:"last_run"`
	Totals              Counts       `json:"totals"`
	Pending             []string     `json:"pending"`
	Alerts              []Alert      `json:"alerts"`
	Funder              FunderStatus `json:"funder"`
	Admin               string       `json:"admin_address,omitempty"`
	Gateway             string       `json:"gateway_address,omitempty"`
}

func (c *Counts) add(o Counts) {
	c.TxsSent += o.TxsSent
	c.GasUsed += o.GasUsed
	c.Registered += o.Registered
	c.RevokedOnChain += o.RevokedOnChain
	c.Funded += o.Funded
	c.Mirrored += o.Mirrored
}

// finishStatus is called with s.runMu held at the end of a run.
func (s *Syncer) finishStatus(start time.Time, paused bool, err error) {
	fs := s.funderStatus() // reads the ledger: not under s.mu
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.Runs++
	s.st.Paused = paused
	s.st.DryRun = s.cfg.DryRun
	s.st.LastRunAt = start.UTC()
	s.st.LastRunMillis = s.Now().Sub(start).Milliseconds()
	s.st.Counts = s.run.c
	s.st.Totals.add(s.run.c)
	s.st.Pending = append([]string{}, s.run.pending...)
	s.st.Alerts = s.st.Alerts[:0]
	for _, k := range sortedKeys(s.alerts) {
		s.st.Alerts = append(s.st.Alerts, s.alerts[k])
	}
	if s.st.Alerts == nil {
		s.st.Alerts = []Alert{}
	}
	if err != nil {
		s.st.LastError = err.Error()
	} else {
		s.st.LastError = ""
		s.st.LastOKAt = s.Now().UTC()
	}
	s.st.ConsecutiveFailures = s.failures
	if err != nil {
		s.st.ConsecutiveFailures = s.failures + 1
	}
	s.st.Gateway = s.cfg.GatewayAddress
	if s.admin != nil {
		s.st.Admin = s.admin.Address()
	}
	s.st.Funder = fs
}

func (s *Syncer) funderStatus() FunderStatus {
	fs := FunderStatus{Denom: s.cfg.Funding.Denom, DailyBudget: s.cfg.Funding.DailyBudget.String(), Reserve: s.cfg.Funding.Reserve.String(),
		Used24h: "0", Targets: append([]string{}, s.cfg.Funding.Allowed...)}
	if s.funder != nil && s.funder.Ledger != nil {
		if used, err := s.funder.Ledger.Used(s.Now()); err == nil {
			fs.Used24h = used.String()
		}
		fs.Address = s.funder.Client.Address()
		fs.Balance = s.funderBal
	}
	return fs
}

// Snapshot returns a copy of the status.
func (s *Syncer) Snapshot() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.st
	st.Pending = append([]string{}, st.Pending...)
	st.Alerts = append([]Alert{}, st.Alerts...)
	if st.Pending == nil {
		st.Pending = []string{}
	}
	return st
}

// Handler serves /healthz, /status and /metrics.
func (s *Syncer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		enc := json.NewEncoder(w)
		enc.SetIndent("", " ")
		_ = enc.Encode(s.Snapshot())
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		fmt.Fprint(w, s.Metrics())
	})
	return mux
}

// Metrics renders the Prometheus text format.
func (s *Syncer) Metrics() string {
	st := s.Snapshot()
	var b strings.Builder
	g := func(name, help string, v any) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s gauge\n%s %v\n", name, help, name, name, v)
	}
	bi := func(v bool) int {
		if v {
			return 1
		}
		return 0
	}
	g("chainsync_dry_run", "1 while chainsync only reports what it would do.", bi(st.DryRun))
	g("chainsync_paused", "1 while the paused file exists and no transaction is sent.", bi(st.Paused))
	g("chainsync_runs_total", "Reconciliation passes since start.", st.Runs)
	g("chainsync_consecutive_failures", "Failed passes in a row.", st.ConsecutiveFailures)
	g("chainsync_last_ok_timestamp_seconds", "Unix time of the last pass without an error.", st.LastOKAt.Unix())
	g("chainsync_alerts", "Conditions that need a human (see /status).", len(st.Alerts))
	byKind := map[string]int{}
	for _, a := range st.Alerts {
		byKind[a.Kind]++
	}
	kinds := make([]string, 0, len(byKind))
	for k := range byKind {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	b.WriteString("# HELP chainsync_alerts_by_kind Current alerts by kind.\n# TYPE chainsync_alerts_by_kind gauge\n")
	for _, k := range kinds {
		fmt.Fprintf(&b, "chainsync_alerts_by_kind{kind=%q} %d\n", k, byKind[k])
	}
	g("chainsync_pending", "Actions waiting on dry-run or pause.", len(st.Pending))
	g("chainsync_registered_total", "Delegations registered since start.", st.Totals.Registered)
	g("chainsync_revoked_total", "Delegations revoked since start.", st.Totals.RevokedOnChain)
	g("chainsync_funded_total", "Top-ups sent since start.", st.Totals.Funded)
	g("chainsync_events_mirrored_total", "Admin events copied into the log since start.", st.Totals.Mirrored)
	g("chainsync_txs_sent_total", "Transactions sent since start.", st.Totals.TxsSent)
	g("chainsync_gas_used_total", "Gas used by those transactions.", st.Totals.GasUsed)
	g("chainsync_funder_used_24h", "Fee money sent in the last 24 hours, base units.", st.Funder.Used24h)
	g("chainsync_funder_daily_budget", "Rolling 24 hour funding budget, base units.", st.Funder.DailyBudget)
	return b.String()
}
