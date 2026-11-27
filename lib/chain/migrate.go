package chain

import (
	"context"
	"encoding/json"
	"errors"
)

const typeURLMigrate = "/cosmwasm.wasm.v1.MsgMigrateContract"

// cosmwasm.wasm.v1.MsgMigrateContract { sender=1, contract=2, code_id=3, msg=4 }
func encodeMsgMigrate(sender, contract string, codeID uint64, msg []byte) []byte {
	var b []byte
	b = appendString(b, 1, sender)
	b = appendString(b, 2, contract)
	b = appendUint(b, 3, codeID)
	return appendBytes(b, 4, msg)
}

func (c *Client) migrateMsg(contract string, codeID uint64, msg []byte) ([]byte, error) {
	if contract == "" || codeID == 0 {
		return nil, errors.New("migrate needs a contract address and a code id")
	}
	if !json.Valid(msg) {
		return nil, errors.New("migrate msg is not valid JSON")
	}
	return encodeAny(typeURLMigrate, encodeMsgMigrate(c.addr, contract, codeID, msg)), nil
}

// BuildMigrateTx builds and signs a MsgMigrateContract without sending it.
func (c *Client) BuildMigrateTx(ctx context.Context, contract string, codeID uint64, msg []byte, accountNumber, sequence uint64) ([]byte, error) {
	m, err := c.migrateMsg(contract, codeID, msg)
	if err != nil {
		return nil, err
	}
	return c.signTx(ctx, m, accountNumber, sequence)
}

// Migrate moves contract to a stored code id and runs the new code's migrate entry point with msg.
// The transaction's sender must be the contract's CosmWasm admin (the `admin` given when it was
// instantiated), which is NOT the contract's own application-level admin. It returns the
// transaction result (events, gas); like ExecuteTx the result is non-nil whenever a hash is known.
func (c *Client) Migrate(ctx context.Context, contract string, codeID uint64, msg []byte) (*TxResult, error) {
	m, err := c.migrateMsg(contract, codeID, msg)
	if err != nil {
		return nil, err
	}
	return c.send(ctx, m)
}

// SimulateMigrate returns the gas the node says a migration uses (nothing is broadcast).
func (c *Client) SimulateMigrate(ctx context.Context, contract string, codeID uint64, msg []byte) (uint64, error) {
	m, err := c.migrateMsg(contract, codeID, msg)
	if err != nil {
		return 0, err
	}
	return c.simulate(ctx, m)
}
