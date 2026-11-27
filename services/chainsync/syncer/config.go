package syncer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"glassbox/lib"
	"glassbox/lib/chain"
	"glassbox/lib/kms"
)

// Config is everything chainsync needs. Every chain-specific value is required: there are
// deliberately no defaults for them, so a wrong or missing variable is a startup error that names it.
type Config struct {
	CharityDID string
	LogURL     string

	Interval   time.Duration
	DryRun     bool // default true: only an explicit CHAINSYNC_DRY_RUN=0 acts
	PausedFile string
	DataDir    string
	Addr       string

	MaxPerTxCents     uint64
	MaxPerPeriodCents uint64

	Contracts      Contracts
	GatewayAddress string // the on-chain agent of every money delegation
	AdminCfg       chain.Config
	FunderCfg      chain.Config
	Funding        chain.FundingPolicy
	// RecordSigner signs treasury.admin records (role "chainsync").
	RecordSigner *lib.Signer
}

// Contracts are the three contract addresses.
type Contracts struct{ Delegations, Treasury, Anchor string }

// named lists the contracts with the name that goes into a record.
func (c Contracts) named() []struct{ Name, Addr string } {
	return []struct{ Name, Addr string }{{"delegations", c.Delegations}, {"treasury", c.Treasury}, {"anchor", c.Anchor}}
}

// Environment variable names.
const (
	EnvDryRun     = "CHAINSYNC_DRY_RUN"
	EnvPausedFile = "CHAINSYNC_PAUSED_FILE"
)

// LoadConfig reads and validates the whole configuration from the environment. kc is the KMS
// client for every KMS key (nil: the process-wide AWS client). It makes at most kms:GetPublicKey
// calls (no signing) and does not touch the chain or the log.
func LoadConfig(ctx context.Context, getenv func(string) string, kc kms.Client) (Config, error) {
	var c Config
	var err error
	need := func(name string) (string, error) {
		v := strings.TrimSpace(getenv(name))
		if v == "" {
			return "", fmt.Errorf("%s is required (no default)", name)
		}
		return v, nil
	}
	devKeys := getenv("GLASSBOX_DEV_KEYS") == "1"

	if c.CharityDID = strings.TrimSpace(getenv("CHARITY_DID")); c.CharityDID == "" && devKeys {
		c.CharityDID = lib.DevSigner(lib.RoleCharity).DID
	}
	if c.CharityDID == "" {
		return c, errors.New("CHARITY_DID is required: it is the only signer whose delegation records chainsync acts on")
	}
	if _, err := lib.PubFromDID(c.CharityDID); err != nil {
		return c, fmt.Errorf("CHARITY_DID: %w", err)
	}
	c.LogURL = strings.TrimSpace(getenv("LOG_URL"))
	if c.LogURL == "" {
		c.LogURL = "http://localhost:8081"
	}

	secs := 60
	if v := strings.TrimSpace(getenv("CHAINSYNC_INTERVAL_SECONDS")); v != "" {
		if secs, err = strconv.Atoi(v); err != nil || secs < 1 {
			return c, errors.New("CHAINSYNC_INTERVAL_SECONDS must be a positive integer")
		}
	}
	c.Interval = time.Duration(secs) * time.Second
	c.DryRun = strings.TrimSpace(getenv(EnvDryRun)) != "0"
	if c.DataDir, err = need("CHAINSYNC_DATA_DIR"); err != nil {
		return c, err
	}
	c.PausedFile = strings.TrimSpace(getenv(EnvPausedFile))
	if c.PausedFile == "" {
		c.PausedFile = filepath.Join(c.DataDir, "PAUSED")
	}
	c.Addr = strings.TrimSpace(getenv("CHAINSYNC_ADDR"))
	if c.Addr == "" {
		c.Addr = ":8084"
	}

	for _, f := range []struct {
		name string
		dst  *uint64
	}{{"CHAINSYNC_MAX_PER_TX_USD", &c.MaxPerTxCents}, {"CHAINSYNC_MAX_PER_PERIOD_USD", &c.MaxPerPeriodCents}} {
		v, err := need(f.name)
		if err != nil {
			return c, err
		}
		if *f.dst, err = ParseUSDCents(v); err != nil || *f.dst == 0 {
			return c, fmt.Errorf("%s must be a USD amount above zero with at most 2 decimals, for example 500 or 1250.50", f.name)
		}
	}
	if c.MaxPerTxCents > c.MaxPerPeriodCents {
		return c, errors.New("CHAINSYNC_MAX_PER_TX_USD is larger than CHAINSYNC_MAX_PER_PERIOD_USD")
	}

	// The admin key signs delegations transactions only; the funder key signs bank sends only.
	if c.AdminCfg, err = chain.ConfigFromEnv(getenv, "ME_ADMIN_KMS_KEY", "ME_ADMIN_KEY_HEX"); err != nil {
		return c, err
	}
	if c.FunderCfg, err = chain.ConfigFromEnv(getenv, "ME_FUNDER_KMS_KEY", "ME_FUNDER_KEY_HEX"); err != nil {
		return c, err
	}
	c.AdminCfg.KMS, c.FunderCfg.KMS = kc, kc
	prefix := c.AdminCfg.Bech32Prefix
	for _, f := range []struct {
		name string
		dst  *string
	}{{"ME_DELEGATIONS_CONTRACT", &c.Contracts.Delegations}, {"ME_TREASURY_CONTRACT", &c.Contracts.Treasury}, {"ME_ANCHOR_CONTRACT", &c.Contracts.Anchor}} {
		v, err := need(f.name)
		if err != nil {
			return c, err
		}
		if err := chain.CheckBech32(v, prefix); err != nil {
			return c, fmt.Errorf("%s %w", f.name, err)
		}
		*f.dst = v
	}
	if c.GatewayAddress, err = chain.GatewayAddressFromEnv(ctx, getenv, prefix, kc); err != nil {
		return c, err
	}
	if c.Funding, err = chain.FundingPolicyFromEnv(getenv, c.AdminCfg.FeeDenom, prefix, c.GatewayAddress); err != nil {
		return c, err
	}
	if c.RecordSigner, err = lib.SignerFromConfig(ctx, lib.RoleChainSync, getenv, kc); err != nil {
		return c, err
	}
	return c, nil
}

// Paused reports whether the kill-switch file exists.
func (c Config) Paused() bool {
	_, err := os.Stat(c.PausedFile)
	return err == nil
}

// Clients builds the admin client (delegations transactions) and the funder client (bank sends).
// They must be different accounts: the key that tops up fees must not be able to decide delegations.
func (c Config) Clients() (admin, funder *chain.Client, err error) {
	if admin, err = chain.NewClient(c.AdminCfg); err != nil {
		return nil, nil, fmt.Errorf("admin key: %w", err)
	}
	if funder, err = chain.NewClient(c.FunderCfg); err != nil {
		return nil, nil, fmt.Errorf("funder key: %w", err)
	}
	if admin.Address() == funder.Address() {
		return nil, nil, errors.New("ME_ADMIN_KMS_KEY and ME_FUNDER_KMS_KEY are the same account: the funder must not be able to decide delegations")
	}
	return admin, funder, nil
}
