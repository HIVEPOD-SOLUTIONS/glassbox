package chain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
)

// ContractInfo is what the chain records about a stored contract: the code it runs and its CosmWasm
// admin (the account that may migrate it; empty when it has none).
type ContractInfo struct {
	CodeID  uint64
	Admin   string
	Label   string
	Creator string
}

// ContractInfo reads /cosmwasm/wasm/v1/contract/<address>.
func (c *Client) ContractInfo(ctx context.Context, contract string) (*ContractInfo, error) {
	if contract == "" {
		return nil, errors.New("contract info needs a contract address")
	}
	code, body, err := c.get(ctx, "/cosmwasm/wasm/v1/contract/"+url.PathEscape(contract))
	if err != nil {
		return nil, fmt.Errorf("contract info: %w", err)
	}
	if code != 200 {
		return nil, &QueryError{Status: code, Message: trunc(body)}
	}
	var r struct {
		Info struct {
			CodeID  string `json:"code_id"`
			Creator string `json:"creator"`
			Admin   string `json:"admin"`
			Label   string `json:"label"`
		} `json:"contract_info"`
	}
	if err := json.Unmarshal(body, &r); err != nil || r.Info.CodeID == "" {
		return nil, fmt.Errorf("contract info: unreadable response: %s", trunc(body))
	}
	id, err := strconv.ParseUint(r.Info.CodeID, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("contract info: bad code id %q", r.Info.CodeID)
	}
	return &ContractInfo{CodeID: id, Admin: r.Info.Admin, Label: r.Info.Label, Creator: r.Info.Creator}, nil
}
