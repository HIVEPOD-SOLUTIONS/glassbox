package chain

import (
	"context"
	"errors"
	"math/big"
)

// typeURLSend is cosmos.bank.v1beta1.MsgSend.
const typeURLSend = "/cosmos.bank.v1beta1.MsgSend"

// cosmos.bank.v1beta1.MsgSend { from_address=1, to_address=2, amount=3 (repeated Coin) }. The
// field numbers are checked against the official types by lib/chain/interop.
func encodeMsgSend(from, to string, amount []Coin) []byte {
	var b []byte
	b = appendString(b, 1, from)
	b = appendString(b, 2, to)
	for _, c := range amount {
		b = appendLen(b, 3, encodeCoin(c))
	}
	return b
}

func (c *Client) sendMsg(to string, amount []Coin) ([]byte, error) {
	if to == "" {
		return nil, errors.New("recipient address is required")
	}
	if len(amount) == 0 {
		return nil, errors.New("an amount is required")
	}
	for _, a := range amount {
		if a.Denom == "" || !isDigits(a.Amount) {
			return nil, errors.New("amount needs a denom and an integer amount")
		}
		if n, ok := new(big.Int).SetString(a.Amount, 10); !ok || n.Sign() == 0 {
			return nil, errors.New("amount must be above zero")
		}
	}
	return encodeAny(typeURLSend, encodeMsgSend(c.addr, to, amount)), nil
}

// BuildSendTx builds and signs a MsgSend transaction without sending it (to check the wire format).
func (c *Client) BuildSendTx(ctx context.Context, to string, amount []Coin, accountNumber, sequence uint64) ([]byte, error) {
	m, err := c.sendMsg(to, amount)
	if err != nil {
		return nil, err
	}
	return c.signTx(ctx, m, accountNumber, sequence)
}

// Send transfers amount from the client's account to `to` with a bank MsgSend and waits until it
// is included. The result is non-nil whenever a hash is known, including when the error says the
// transaction failed in a block or was not seen in time (a *NotIncludedError).
//
// Send does not check who `to` is: callers that move money must hold their own allowlist.
func (c *Client) Send(ctx context.Context, to string, amount []Coin) (*TxResult, error) {
	m, err := c.sendMsg(to, amount)
	if err != nil {
		return nil, err
	}
	return c.send(ctx, m)
}
