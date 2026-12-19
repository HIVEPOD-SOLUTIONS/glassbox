package chain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// MRC20 (CW20) token messages. The ME Hub's token standard is MRC20, a CosmWasm contract with the same
// messages as cw-plus CW20: Transfer, Send (which calls the receiver's Receive hook), Mint, Balance and
// TokenInfo. Amounts are base-10 strings (Uint128). These build and read those messages; sending one is an
// ordinary Execute on the token contract with no funds.

// Cw20TransferMsg is Transfer: moves amount from the sender to recipient, with no hook.
func Cw20TransferMsg(recipient, amount string) ([]byte, error) {
	if recipient == "" {
		return nil, errors.New("a token transfer needs a recipient")
	}
	if err := checkPositiveUint128("amount", amount); err != nil {
		return nil, err
	}
	return variant("transfer", struct {
		Recipient string `json:"recipient"`
		Amount    string `json:"amount"`
	}{recipient, amount})
}

// Cw20MintMsg is Mint: only the token's minter may send it, and never past its cap.
func Cw20MintMsg(recipient, amount string) ([]byte, error) {
	if recipient == "" {
		return nil, errors.New("a mint needs a recipient")
	}
	if err := checkPositiveUint128("amount", amount); err != nil {
		return nil, err
	}
	return variant("mint", struct {
		Recipient string `json:"recipient"`
		Amount    string `json:"amount"`
	}{recipient, amount})
}

// Cw20SendMsg is Send: moves amount to a contract and calls that contract's Receive hook with hook as
// its message. hook is the receiver's own JSON (for the treasury, TreasuryDepositMsg's bytes).
func Cw20SendMsg(contract, amount string, hook []byte) ([]byte, error) {
	if contract == "" {
		return nil, errors.New("a token send needs a contract")
	}
	if err := checkPositiveUint128("amount", amount); err != nil {
		return nil, err
	}
	if !json.Valid(hook) {
		return nil, errors.New("the hook message must be JSON")
	}
	return variant("send", struct {
		Contract string `json:"contract"`
		Amount   string `json:"amount"`
		Msg      []byte `json:"msg"` // base64 in JSON, as cosmwasm Binary is
	}{contract, amount, hook})
}

// TreasuryTokenDepositMsg is the token Send that deposits into a treasury holding that token. The
// treasury records donationRef and program in its glassbox_deposit event exactly as for a native deposit.
func TreasuryTokenDepositMsg(treasury, amount, donationRef, program string) ([]byte, error) {
	hook, err := TreasuryDepositMsg(donationRef, program)
	if err != nil {
		return nil, err
	}
	return Cw20SendMsg(treasury, amount, hook)
}

func checkPositiveUint128(what, s string) error {
	if err := checkUint128(what, s); err != nil {
		return err
	}
	if s == "0" {
		return fmt.Errorf("%s is zero", what)
	}
	return nil
}

// Cw20Balance is the token balance of addr, in base units, as a base-10 string.
func (c *Client) Cw20Balance(ctx context.Context, token, addr string) (string, error) {
	q, err := json.Marshal(map[string]any{"balance": map[string]string{"address": addr}})
	if err != nil {
		return "", err
	}
	raw, err := c.SmartQuery(ctx, token, q)
	if err != nil {
		return "", err
	}
	var r struct {
		Balance string `json:"balance"`
	}
	if err := json.Unmarshal(raw, &r); err != nil || checkUint128("balance", r.Balance) != nil {
		return "", fmt.Errorf("token balance: unreadable answer %s", trunc(raw))
	}
	return r.Balance, nil
}

// Cw20Info is a token's TokenInfo answer.
type Cw20Info struct {
	Name        string `json:"name"`
	Symbol      string `json:"symbol"`
	Decimals    int    `json:"decimals"`
	TotalSupply string `json:"total_supply"`
}

// Cw20TokenInfo asks a contract for its TokenInfo. A contract that is not a token answers an error.
func (c *Client) Cw20TokenInfo(ctx context.Context, token string) (Cw20Info, error) {
	raw, err := c.SmartQuery(ctx, token, []byte(`{"token_info":{}}`))
	if err != nil {
		return Cw20Info{}, err
	}
	var in Cw20Info
	if err := json.Unmarshal(raw, &in); err != nil || in.Symbol == "" {
		return Cw20Info{}, fmt.Errorf("token info: unreadable answer %s", trunc(raw))
	}
	return in, nil
}
