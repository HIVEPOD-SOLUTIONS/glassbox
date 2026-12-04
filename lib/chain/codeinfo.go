package chain

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// ErrNoSuchCode is returned (wrapped) by CodeChecksum when the chain stores no code with that id.
var ErrNoSuchCode = errors.New("no such code")

const (
	codeListPageSize = 100
	codeListMaxPages = 200
)

// CodeChecksum is the checksum the chain recorded for a stored code id: the lowercase hex sha256 of
// the wasm that was uploaded (the code info's data_hash). It reads the code LIST, newest first, which
// carries each code's hash without its bytes; /code/<id> would return the whole wasm (hundreds of KB).
func (c *Client) CodeChecksum(ctx context.Context, codeID uint64) (string, error) {
	if codeID == 0 {
		return "", errors.New("code checksum needs a code id above zero")
	}
	key := ""
	for page := 0; page < codeListMaxPages; page++ {
		path := fmt.Sprintf("/cosmwasm/wasm/v1/code?pagination.limit=%d&pagination.reverse=true", codeListPageSize)
		if key != "" {
			path += "&pagination.key=" + url.QueryEscape(key)
		}
		var r struct {
			CodeInfos []struct {
				CodeID   string `json:"code_id"`
				DataHash string `json:"data_hash"`
			} `json:"code_infos"`
			Pagination struct {
				NextKey string `json:"next_key"`
			} `json:"pagination"`
		}
		if err := c.getJSON(ctx, path, &r); err != nil {
			return "", fmt.Errorf("code checksum: %w", err)
		}
		lowest := uint64(0)
		for _, ci := range r.CodeInfos {
			id, err := strconv.ParseUint(ci.CodeID, 10, 64)
			if err != nil {
				return "", fmt.Errorf("code checksum: bad code id %q in the code list", ci.CodeID)
			}
			if id == codeID {
				if len(ci.DataHash) != 64 {
					return "", fmt.Errorf("code checksum: code %d has an unreadable hash %q", codeID, ci.DataHash)
				}
				return strings.ToLower(ci.DataHash), nil
			}
			if lowest == 0 || id < lowest {
				lowest = id
			}
		}
		// the list is newest first: once a page reaches below the id, it is not stored
		if r.Pagination.NextKey == "" || len(r.CodeInfos) == 0 || lowest < codeID {
			return "", fmt.Errorf("code checksum: %w: code id %d", ErrNoSuchCode, codeID)
		}
		key = r.Pagination.NextKey
	}
	return "", fmt.Errorf("code checksum: code id %d not found within %d codes", codeID, codeListMaxPages*codeListPageSize)
}
