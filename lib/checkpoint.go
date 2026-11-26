package lib

import (
	"fmt"
)

// Checkpoint is a signed log head. The signature covers the note text, so a checkpoint can be
// anchored on a chain or mirrored as plain text.
type Checkpoint struct {
	LogID  string `json:"log_id"`
	Size   uint64 `json:"size"`
	Root   string `json:"root"` // sha256:<hex>
	TS     string `json:"ts"`
	Signer string `json:"signer"`
	Sig    string `json:"sig"`
	Note   string `json:"signed_note"`
}

func checkpointNote(logID string, size uint64, root, ts string) string {
	return fmt.Sprintf("glassbox-log/%s\n%d\n%s\n%s\n", logID, size, root, ts)
}

func SignCheckpoint(s *Signer, logID string, size uint64, root []byte, ts string) Checkpoint {
	rootStr := HashString(root)
	note := checkpointNote(logID, size, rootStr, ts)
	return Checkpoint{LogID: logID, Size: size, Root: rootStr, TS: ts, Signer: s.DID, Sig: s.Sign([]byte(note)), Note: note}
}

// Verify checks the signature, and that the note matches the fields.
func (c Checkpoint) Verify() error {
	if c.Note != checkpointNote(c.LogID, c.Size, c.Root, c.TS) {
		return fmt.Errorf("checkpoint note does not match its fields")
	}
	return VerifySig(c.Signer, c.Sig, []byte(c.Note))
}
