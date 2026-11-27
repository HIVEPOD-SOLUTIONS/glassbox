package syncer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"glassbox/lib"
	"glassbox/lib/chain"
	"glassbox/lib/kms"
)

// AdminEvent is the CosmWasm event type the three contracts emit for an administrative action
// (the runtime prefixes a custom event type with "wasm-").
const AdminEvent = "wasm-glassbox_admin"

// RecordType is the log record type chainsync appends.
const RecordType = "treasury.admin"

const (
	pageSize = 100
	// maxSigningBytes is what a record's signing form is kept under: AWS KMS signs at most
	// kms.MaxRawMessage bytes, with a margin for the envelope's own growth.
	maxSigningBytes = kms.MaxRawMessage - 200
)

// SubjectFor is the record subject for one event: it names the transaction and the event's
// position in it, so (tx hash, event index) is unique and a repeat is found by subject.
func SubjectFor(txHash string, eventIndex int) string {
	return fmt.Sprintf("chaintx_%s_%d", strings.ToLower(txHash), eventIndex)
}

type attr struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// truncUTF8 keeps at most n bytes of s (on a rune boundary) and says how much it cut.
func truncUTF8(s string, n int) (string, bool) {
	if len(s) <= n {
		return s, false
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return fmt.Sprintf("%s...[truncated %d bytes]", s[:cut], len(s)-cut), true
}

// BuildAdminRecord is the unsigned treasury.admin record for one event: the facts exactly as
// the chain has them (contract name and address, action, the event's attributes in order, tx
// hash, block height, event index), the time being the block's. Attributes are bounded so the
// record fits a KMS signature: values and keys are cut with an explicit "...[truncated N bytes]"
// marker, surplus attributes are dropped and counted (attributes_omitted), and the limits tighten
// until the signing form is under maxSigningBytes.
func BuildAdminRecord(charityDID, signerDID, contractName, contractAddr string, tx *chain.TxResult, eventIndex int, ev chain.Event) (lib.Record, error) {
	if tx.Timestamp == "" {
		return lib.Record{}, fmt.Errorf("tx %s has no block time", tx.Hash)
	}
	var all []attr
	action := ""
	for _, a := range ev.Attributes {
		if a.Key == "_contract_address" {
			continue
		}
		if a.Key == "action" && action == "" {
			action = a.Value
		}
		all = append(all, attr{a.Key, a.Value})
	}
	build := func(maxAttrs, keyCap, valCap int) lib.Record {
		truncated := false
		list := make([]map[string]string, 0, len(all))
		for i, a := range all {
			if i >= maxAttrs {
				break
			}
			k, t1 := truncUTF8(a.Key, keyCap)
			v, t2 := truncUTF8(a.Value, valCap)
			truncated = truncated || t1 || t2
			list = append(list, map[string]string{"key": k, "value": v})
		}
		act, t3 := truncUTF8(action, 64)
		body := map[string]any{
			"contract": contractName, "contract_address": contractAddr, "action": act, "attributes": list,
			"tx_hash": strings.ToUpper(tx.Hash), "height": tx.Height, "event_index": eventIndex,
		}
		if omitted := len(all) - len(list); omitted > 0 {
			body["attributes_omitted"] = omitted
			truncated = true
		}
		if truncated || t3 {
			body["truncated"] = true
		}
		rec := lib.NewRecord(RecordType, charityDID, SubjectFor(tx.Hash, eventIndex), body)
		rec.TS = tx.Timestamp
		rec.Signer = signerDID
		return rec
	}
	maxAttrs, keyCap, valCap := 32, 64, 256
	for {
		rec := build(maxAttrs, keyCap, valCap)
		size, err := rec.SigningSize()
		if err != nil {
			return lib.Record{}, err
		}
		if size <= maxSigningBytes {
			return rec, nil
		}
		switch {
		case valCap > 24:
			valCap /= 2
		case maxAttrs > 4:
			maxAttrs /= 2
		case keyCap > 16:
			keyCap /= 2
		case maxAttrs > 1:
			maxAttrs--
		case valCap > 4:
			valCap /= 2
		default:
			return lib.Record{}, fmt.Errorf("event %s/%d cannot be fitted into a signable record", tx.Hash, eventIndex)
		}
	}
}

func eventAttr(ev chain.Event, key string) string {
	for _, a := range ev.Attributes {
		if a.Key == key {
			return a.Value
		}
	}
	return ""
}

// mirrored reports whether the log already holds OUR record for this event. Only a record that
// verifies, was signed by this chainsync's own key and names the same transaction and event
// counts: another allowed signer cannot suppress a mirror by squatting on the subject.
func (s *Syncer) alreadyMirrored(ctx context.Context, subject, txHash string, eventIndex int) (bool, error) {
	entries, err := s.log.Entries(ctx, 0, 50, subject, RecordType)
	if err != nil {
		return false, fmt.Errorf("check the log for %s: %w", subject, err)
	}
	for _, e := range entries {
		r := e.Record
		if r.Type != RecordType || r.Signer != s.cfg.RecordSigner.DID || r.VerifySignature() != nil {
			continue
		}
		idx, _ := r.Body["event_index"].(float64)
		h, _ := r.Body["tx_hash"].(string)
		if strings.EqualFold(h, txHash) && int(idx) == eventIndex {
			return true, nil
		}
	}
	return false, nil
}

// mirrorAdminEvents copies new wasm-glassbox_admin events into the log.
//
// The REST tx search cannot match a hyphenated event type, so it searches the standard
// execute._contract_address=<contract> and matches the custom event locally (as chain's
// FindContractTxs does). The cursor is the number of full pages of 100 transactions already
// consumed, kept per contract in the data directory; the last partial page is read again each run,
// which the log lookup makes harmless. Losing the cursor costs a rescan, never a duplicate.
func (s *Syncer) mirrorAdminEvents(ctx context.Context) error {
	live := !s.cfg.DryRun
	cursors := s.cursors
	if !live {
		cursors = s.dryCur
	}
	var errs []error
	for _, c := range s.cfg.Contracts.named() {
		page := cursors[c.Addr] + 1
		for ; ; page++ {
			txs, raw, err := s.admin.FindTxsByEvent(ctx, "execute", "_contract_address", c.Addr, page, pageSize)
			if err != nil {
				errs = append(errs, fmt.Errorf("search %s executions: %w", c.Name, err))
				break
			}
			failed := false
			for _, tx := range txs {
				for i, ev := range tx.Events {
					if ev.Type != AdminEvent || eventAttr(ev, "_contract_address") != c.Addr {
						continue
					}
					if err := s.mirrorOne(ctx, c.Name, c.Addr, tx, i, ev); err != nil {
						errs = append(errs, err)
						failed = true
					}
				}
			}
			if failed {
				break // the page is read again next run
			}
			if raw < pageSize {
				break
			}
			cursors[c.Addr] = page
			if live {
				if err := s.saveState(); err != nil {
					errs = append(errs, fmt.Errorf("save cursor: %w", err))
				}
			}
		}
	}
	return errors.Join(errs...)
}

func (s *Syncer) mirrorOne(ctx context.Context, name, addr string, tx *chain.TxResult, idx int, ev chain.Event) error {
	subject := SubjectFor(tx.Hash, idx)
	if s.mirrored[subject] {
		return nil
	}
	have, err := s.alreadyMirrored(ctx, subject, tx.Hash, idx)
	if err != nil {
		return err
	}
	if have {
		s.mirrored[subject] = true
		return nil
	}
	rec, err := BuildAdminRecord(s.cfg.CharityDID, s.cfg.RecordSigner.DID, name, addr, tx, idx, ev)
	if err != nil {
		return err
	}
	if s.cfg.DryRun {
		s.run.c.WouldMirror++
		s.run.pending = append(s.run.pending, fmt.Sprintf("mirror %s (dry run)", subject))
		s.Logf("DRY RUN: would append %s record %s: %s %s by %s", RecordType, subject, name, rec.Body["action"], eventAttr(ev, "by"))
		return nil
	}
	if err := rec.Sign(s.cfg.RecordSigner); err != nil {
		return err
	}
	res, err := s.log.Append(ctx, rec)
	if err != nil {
		return fmt.Errorf("append %s: %w", subject, err)
	}
	s.mirrored[subject] = true
	s.run.c.Mirrored++
	s.Logf("mirrored %s %s event of tx %s into the log at index %d", name, rec.Body["action"], shortHash(tx.Hash), res.Index)
	return nil
}
