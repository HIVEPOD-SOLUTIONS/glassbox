package chain

import (
	"context"
	"errors"
	"strings"
)

// typeURLUpdateAdmin is cosmwasm.wasm.v1.MsgUpdateAdmin: the CosmWasm admin of a contract (the account
// that may migrate it) hands that authority to another account. It is not the contract's own admin.
const typeURLUpdateAdmin = "/cosmwasm.wasm.v1.MsgUpdateAdmin"

// cosmwasm.wasm.v1.MsgUpdateAdmin { sender=1, new_admin=2, contract=3 }
func encodeMsgUpdateAdmin(sender, newAdmin, contract string) []byte {
	var b []byte
	b = appendString(b, 1, sender)
	b = appendString(b, 2, newAdmin)
	return appendString(b, 3, contract)
}

func (c *Client) updateAdminMsg(contract, newAdmin string) ([]byte, error) {
	contract, newAdmin = strings.TrimSpace(contract), strings.TrimSpace(newAdmin)
	if contract == "" {
		return nil, errors.New("update-admin needs a contract address")
	}
	// An empty new admin would CLEAR the admin: the contract could then never be migrated again. That
	// is a different decision from a handover and is not offered here.
	if newAdmin == "" {
		return nil, errors.New("update-admin needs a new admin address (clearing the admin, which makes the contract immutable, is not offered)")
	}
	if err := c.checkAddr(newAdmin); err != nil {
		return nil, errors.New("new admin: " + err.Error())
	}
	if newAdmin == c.addr {
		return nil, errors.New("the new admin is the current admin: nothing to hand over")
	}
	return encodeAny(typeURLUpdateAdmin, encodeMsgUpdateAdmin(c.addr, newAdmin, contract)), nil
}

// BuildUpdateAdminTx builds and signs a MsgUpdateAdmin without sending it (to check the wire format).
func (c *Client) BuildUpdateAdminTx(ctx context.Context, contract, newAdmin string, accountNumber, sequence uint64) ([]byte, error) {
	m, err := c.updateAdminMsg(contract, newAdmin)
	if err != nil {
		return nil, err
	}
	return c.signTx(ctx, m, accountNumber, sequence)
}

// UpdateContractAdmin hands the CosmWasm admin of contract to newAdmin. The signer must be the current
// CosmWasm admin. This moves the authority to migrate the contract to any code, bypassing every delay,
// so newAdmin should be a multisig.
func (c *Client) UpdateContractAdmin(ctx context.Context, contract, newAdmin string) (*TxResult, error) {
	m, err := c.updateAdminMsg(contract, newAdmin)
	if err != nil {
		return nil, err
	}
	return c.send(ctx, m)
}
