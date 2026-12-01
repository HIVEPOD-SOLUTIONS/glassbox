package chain

import (
	"context"
	"errors"
	"fmt"
	"github.com/btcsuite/btcd/btcutil/bech32"
	"math/big"
	"strings"
	"time"
)

// The Hub implements the standard cosmos.feegrant module: an account (the granter) lets another
// (the grantee) pay transaction fees from the granter's balance, up to a limit and until a date. It
// moves no funds when granted. The treasury contract cannot send these messages (a contract may
// not), so the grant comes from an ordinary account.
const (
	typeURLGrantAllowance  = "/cosmos.feegrant.v1beta1.MsgGrantAllowance"
	typeURLRevokeAllowance = "/cosmos.feegrant.v1beta1.MsgRevokeAllowance"
	typeURLBasicAllowance  = "/cosmos.feegrant.v1beta1.BasicAllowance"

	// MaxFeeGrantTerm is the longest a grant may run: a grant is a standing claim on the granter's
	// balance, so it is made to expire.
	MaxFeeGrantTerm = 366 * 24 * time.Hour
)

// cosmos.feegrant.v1beta1.BasicAllowance { spend_limit=1 (repeated Coin), expiration=2 (Timestamp) }
// google.protobuf.Timestamp { seconds=1, nanos=2 }
func encodeBasicAllowance(limit Coin, expires time.Time) []byte {
	var ts []byte
	ts = appendUint(ts, 1, uint64(expires.Unix()))
	ts = appendUint(ts, 2, uint64(expires.Nanosecond()))
	var b []byte
	b = appendLen(b, 1, encodeCoin(limit))
	return appendLen(b, 2, ts)
}

// cosmos.feegrant.v1beta1.MsgGrantAllowance { granter=1, grantee=2, allowance=3 (Any) }
func encodeMsgGrantAllowance(granter, grantee string, limit Coin, expires time.Time) []byte {
	var b []byte
	b = appendString(b, 1, granter)
	b = appendString(b, 2, grantee)
	return appendLen(b, 3, encodeAny(typeURLBasicAllowance, encodeBasicAllowance(limit, expires)))
}

// cosmos.feegrant.v1beta1.MsgRevokeAllowance { granter=1, grantee=2 }
func encodeMsgRevokeAllowance(granter, grantee string) []byte {
	var b []byte
	b = appendString(b, 1, granter)
	return appendString(b, 2, grantee)
}

func (c *Client) checkAddr(addr string) error {
	hrp, data, err := bech32.DecodeToBase256(strings.TrimSpace(addr))
	if err != nil || hrp != c.cfg.Bech32Prefix || len(data) == 0 {
		return fmt.Errorf("must be a valid %s1... address", c.cfg.Bech32Prefix)
	}
	return nil
}

func (c *Client) checkGrantee(grantee string) error {
	grantee = strings.TrimSpace(grantee)
	hrp, data, err := bech32.DecodeToBase256(grantee)
	if err != nil || hrp != c.cfg.Bech32Prefix || len(data) != 20 {
		return fmt.Errorf("grantee must be a valid %s1... address", c.cfg.Bech32Prefix)
	}
	if grantee == c.addr {
		return errors.New("grantee is the granter itself")
	}
	return nil
}

func (c *Client) grantAllowanceMsg(grantee string, limit Coin, expires, now time.Time) ([]byte, error) {
	if err := c.checkGrantee(grantee); err != nil {
		return nil, err
	}
	if limit.Denom == "" || !isDigits(limit.Amount) {
		return nil, errors.New("the spend limit needs a denom and an integer amount")
	}
	if n, ok := new(big.Int).SetString(limit.Amount, 10); !ok || n.Sign() == 0 || (len(limit.Amount) > 1 && limit.Amount[0] == '0') {
		// an allowance with no limit is unlimited on chain: it is never what is meant
		return nil, errors.New("the spend limit must be a positive integer with no leading zero (a missing limit would be unlimited)")
	}
	if !expires.After(now) {
		return nil, errors.New("the grant must expire in the future")
	}
	if expires.Sub(now) > MaxFeeGrantTerm {
		return nil, fmt.Errorf("a grant may run at most %s", MaxFeeGrantTerm)
	}
	return encodeAny(typeURLGrantAllowance, encodeMsgGrantAllowance(c.addr, strings.TrimSpace(grantee), limit, expires.UTC())), nil
}

// BuildGrantFeeTx builds and signs a grant without sending it (to check the wire format).
func (c *Client) BuildGrantFeeTx(ctx context.Context, grantee string, limit Coin, expires time.Time, accountNumber, sequence uint64) ([]byte, error) {
	m, err := c.grantAllowanceMsg(grantee, limit, expires, time.Now())
	if err != nil {
		return nil, err
	}
	return c.signTx(ctx, m, accountNumber, sequence)
}

// GrantFee lets grantee pay fees from this client's account, up to limit, until expires. Granting
// again replaces nothing on chain: the Hub refuses a second grant to the same grantee until the
// first is revoked or spent.
func (c *Client) GrantFee(ctx context.Context, grantee string, limit Coin, expires time.Time) (*TxResult, error) {
	m, err := c.grantAllowanceMsg(grantee, limit, expires, time.Now())
	if err != nil {
		return nil, err
	}
	return c.send(ctx, m)
}

// RevokeFee withdraws a grant made by this client's account.
func (c *Client) RevokeFee(ctx context.Context, grantee string) (*TxResult, error) {
	if err := c.checkGrantee(grantee); err != nil {
		return nil, err
	}
	return c.send(ctx, encodeAny(typeURLRevokeAllowance, encodeMsgRevokeAllowance(c.addr, strings.TrimSpace(grantee))))
}
