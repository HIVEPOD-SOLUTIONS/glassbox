package lib

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"glassbox/lib/secrets"
)

// LogClient talks to services/log.
type LogClient struct {
	BaseURL string
	Token   string // internal append token
	// TokenSource, when set, supplies the token instead of Token and lets it rotate: a 401 triggers
	// one rate-limited refresh and, if the token changed, one retry.
	TokenSource *secrets.Source
	// AttestedBy, when set, is sent as X-Attested-By: the credential the log requires for aws-nitro
	// receipts, held only by the service that verified their attestation.
	AttestedBy string
	HTTP       *http.Client
}

func NewLogClient(baseURL, token string) *LogClient {
	return &LogClient{BaseURL: baseURL, Token: token, HTTP: &http.Client{Timeout: 15 * time.Second}}
}

// AttestedByHeader carries the credential that vouches an aws-nitro receipt's attestation was checked.
const AttestedByHeader = "X-Attested-By"

type AppendResult struct {
	Index    uint64 `json:"index"`
	LeafHash string `json:"leaf_hash"`
}

// Append signs nothing: the record must already be signed.
func (c *LogClient) Append(ctx context.Context, rec Record) (AppendResult, error) {
	var out AppendResult
	err := c.do(ctx, http.MethodPost, "/v1/entries", rec, &out)
	return out, err
}

func (c *LogClient) Checkpoint(ctx context.Context) (Checkpoint, error) {
	var out Checkpoint
	err := c.do(ctx, http.MethodGet, "/checkpoint", nil, &out)
	return out, err
}

func (c *LogClient) token() string {
	if c.TokenSource != nil {
		return c.TokenSource.Value()
	}
	return c.Token
}

func (c *LogClient) do(ctx context.Context, method, path string, in, out any) error {
	var payload []byte
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		payload = b
	}
	send := func() (*http.Response, error) {
		var body io.Reader
		if payload != nil {
			body = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if tok := c.token(); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		if c.AttestedBy != "" {
			req.Header.Set(AttestedByHeader, c.AttestedBy)
		}
		return c.HTTP.Do(req)
	}
	resp, err := send()
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusUnauthorized && c.TokenSource != nil && c.TokenSource.RefreshOnFailure(ctx) {
		resp.Body.Close()
		if resp, err = send(); err != nil {
			return err
		}
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("log %s %s: %d %s", method, path, resp.StatusCode, bytes.TrimSpace(data))
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// RegisterSigner allows a DID (for example a staff member's) to sign records of the given types on the
// log, and only those. The types are required: the log refuses a registration that names none.
func (c *LogClient) RegisterSigner(ctx context.Context, did string, types []string) error {
	return c.do(ctx, http.MethodPost, "/v1/signers", map[string]any{"did": did, "types": types}, nil)
}

// Entries lists entries from index `from`, optionally filtered.
func (c *LogClient) Entries(ctx context.Context, from uint64, limit int, subject, typ string) ([]Entry, error) {
	q := fmt.Sprintf("/v1/entries?from=%d&limit=%d", from, limit)
	if subject != "" {
		q += "&subject=" + url.QueryEscape(subject)
	}
	if typ != "" {
		q += "&type=" + url.QueryEscape(typ)
	}
	var out struct {
		Entries []Entry `json:"entries"`
	}
	err := c.do(ctx, http.MethodGet, q, nil, &out)
	return out.Entries, err
}
