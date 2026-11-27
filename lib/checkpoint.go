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

// SignCheckpoint is for local keys (tests, development) and panics if signing fails, which only
// a KMS-backed signer can do. The log service uses SignCheckpointE.
func SignCheckpoint(s *Signer, logID string, size uint64, root []byte, ts string) Checkpoint {
	cp, err := SignCheckpointE(s, logID, size, root, ts)
	if err != nil {
		panic(err)
	}
	return cp
}

// SignCheckpointE signs a checkpoint note and returns any signing error.
func SignCheckpointE(s *Signer, logID string, size uint64, root []byte, ts string) (Checkpoint, error) {
	rootStr := HashString(root)
	note := checkpointNote(logID, size, rootStr, ts)
	sig, err := s.SignE([]byte(note))
	if err != nil {
		return Checkpoint{}, fmt.Errorf("sign checkpoint: %w", err)
	}
	return Checkpoint{LogID: logID, Size: size, Root: rootStr, TS: ts, Signer: s.DID, Sig: sig, Note: note}, nil
}

// Verify checks the signature, and that the note matches the fields.
func (c Checkpoint) Verify() error {
	if c.Note != checkpointNote(c.LogID, c.Size, c.Root, c.TS) {
		return fmt.Errorf("checkpoint note does not match its fields")
	}
	return VerifySig(c.Signer, c.Sig, []byte(c.Note))
}
