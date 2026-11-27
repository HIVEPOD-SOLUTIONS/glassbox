package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"glassbox/lib"
)

// Log is an append-only Merkle log. Entries are persisted as one JSON line each and the tree is
// rebuilt (and every leaf hash re-checked) on start. A dataDir of "" keeps everything in memory.
type Log struct {
	mu      sync.RWMutex
	id      string
	signer  *lib.Signer
	tree    *lib.Tree
	entries []lib.Entry
	bySubj  map[string][]uint64
	byLeaf  map[string]uint64
	file    *os.File

	cpMu   sync.Mutex // guards cpLast; held while signing so concurrent callers share one signature
	cpLast *lib.Checkpoint
}

func OpenLog(id string, signer *lib.Signer, dataDir string) (*Log, error) {
	l := &Log{id: id, signer: signer, tree: lib.NewTree(), bySubj: map[string][]uint64{}, byLeaf: map[string]uint64{}}
	if dataDir == "" {
		return l, nil
	}
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, err
	}
	path := filepath.Join(dataDir, "entries.jsonl")
	if f, err := os.Open(path); err == nil {
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 8<<20)
		for sc.Scan() {
			var e lib.Entry
			if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
				f.Close()
				return nil, fmt.Errorf("corrupt log file at entry %d: %w", len(l.entries), err)
			}
			if e.Index != uint64(len(l.entries)) {
				f.Close()
				return nil, fmt.Errorf("log file out of order at entry %d", len(l.entries))
			}
			leaf, err := e.Record.LeafHash()
			if err != nil || lib.HashString(leaf) != e.LeafHash {
				f.Close()
				return nil, fmt.Errorf("leaf hash mismatch at entry %d: refusing to start on a tampered log", e.Index)
			}
			l.add(e, leaf)
		}
		f.Close()
		if err := sc.Err(); err != nil {
			return nil, err
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
	if err != nil {
		return nil, err
	}
	l.file = f
	return l, nil
}

func (l *Log) add(e lib.Entry, leaf []byte) {
	l.tree.Append(leaf)
	l.entries = append(l.entries, e)
	l.bySubj[e.Record.Subject] = append(l.bySubj[e.Record.Subject], e.Index)
	l.byLeaf[e.LeafHash] = e.Index
}

var ErrBadRecord = errors.New("bad record")

// Append adds a verified record. Appending the same signed record twice returns the original entry.
func (l *Log) Append(rec lib.Record) (lib.Entry, bool, error) {
	if err := rec.Validate(); err != nil {
		return lib.Entry{}, false, fmt.Errorf("%w: %v", ErrBadRecord, err)
	}
	if err := rec.VerifySignature(); err != nil {
		return lib.Entry{}, false, fmt.Errorf("%w: %v", ErrBadRecord, err)
	}
	leaf, err := rec.LeafHash()
	if err != nil {
		return lib.Entry{}, false, fmt.Errorf("%w: %v", ErrBadRecord, err)
	}
	lh := lib.HashString(leaf)

	l.mu.Lock()
	defer l.mu.Unlock()
	if i, ok := l.byLeaf[lh]; ok {
		return l.entries[i], true, nil
	}
	e := lib.Entry{Index: uint64(len(l.entries)), LeafHash: lh, Record: rec}
	if l.file != nil {
		line, err := json.Marshal(e)
		if err != nil {
			return lib.Entry{}, false, err
		}
		if _, err := l.file.Write(append(line, '\n')); err != nil {
			return lib.Entry{}, false, err
		}
		if err := l.file.Sync(); err != nil {
			return lib.Entry{}, false, err
		}
	}
	l.add(e, leaf)
	return e, false, nil
}

func (l *Log) Size() uint64 {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.tree.Size()
}

func (l *Log) Get(i uint64) (lib.Entry, bool) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if i >= uint64(len(l.entries)) {
		return lib.Entry{}, false
	}
	return l.entries[i], true
}

// List returns entries [from, from+limit) optionally filtered by subject and/or type.
func (l *Log) List(from uint64, limit int, subject, typ string) []lib.Entry {
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := []lib.Entry{}
	if subject != "" {
		for _, i := range l.bySubj[subject] {
			if i >= from && (typ == "" || l.entries[i].Record.Type == typ) {
				out = append(out, l.entries[i])
				if len(out) == limit {
					break
				}
			}
		}
		return out
	}
	for i := from; i < uint64(len(l.entries)) && len(out) < limit; i++ {
		if typ == "" || l.entries[i].Record.Type == typ {
			out = append(out, l.entries[i])
		}
	}
	return out
}

// Checkpoint is for tests and local keys: it panics if signing fails, which only a KMS-backed
// signer can do. The HTTP handler uses CheckpointE.
func (l *Log) Checkpoint() lib.Checkpoint {
	cp, err := l.CheckpointE()
	if err != nil {
		panic(err)
	}
	return cp
}

// CheckpointE returns the signed checkpoint for the current size. The checkpoint for a given size
// is deterministic (the timestamp is the last record's), and Ed25519 signatures are too, so the
// last one is reused until the log grows: a KMS-backed log signs once per size, not once per
// request. The tree is read under the lock, but signing (a network call with KMS) happens outside
// it so appends are never blocked on KMS.
func (l *Log) CheckpointE() (lib.Checkpoint, error) {
	l.mu.RLock()
	n := l.tree.Size()
	root := l.tree.Root(n)
	ts := "1970-01-01T00:00:00Z"
	if n > 0 {
		ts = l.entries[n-1].Record.TS // deterministic: a checkpoint for a given size always matches
	}
	l.mu.RUnlock()

	l.cpMu.Lock()
	defer l.cpMu.Unlock()
	if c := l.cpLast; c != nil && c.Size == n && c.Root == lib.HashString(root) && c.TS == ts {
		return *c, nil
	}
	cp, err := lib.SignCheckpointE(l.signer, l.id, n, root, ts)
	if err != nil {
		return lib.Checkpoint{}, err
	}
	l.cpLast = &cp
	return cp, nil
}

type InclusionProof struct {
	Index    uint64   `json:"index"`
	Size     uint64   `json:"size"`
	LeafHash string   `json:"leaf_hash"`
	Root     string   `json:"root"`
	Proof    []string `json:"proof"`
}

func (l *Log) Inclusion(index, size uint64) (InclusionProof, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	p, err := l.tree.InclusionProof(index, size)
	if err != nil {
		return InclusionProof{}, err
	}
	return InclusionProof{Index: index, Size: size, LeafHash: lib.HashString(l.tree.Leaf(index)), Root: lib.HashString(l.tree.Root(size)), Proof: hashes(p)}, nil
}

type ConsistencyProof struct {
	From     uint64   `json:"from"`
	To       uint64   `json:"to"`
	FromRoot string   `json:"from_root"`
	ToRoot   string   `json:"to_root"`
	Proof    []string `json:"proof"`
}

func (l *Log) Consistency(from, to uint64) (ConsistencyProof, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	p, err := l.tree.ConsistencyProof(from, to)
	if err != nil {
		return ConsistencyProof{}, err
	}
	return ConsistencyProof{From: from, To: to, FromRoot: lib.HashString(l.tree.Root(from)), ToRoot: lib.HashString(l.tree.Root(to)), Proof: hashes(p)}, nil
}

func hashes(in [][]byte) []string {
	out := make([]string, len(in))
	for i, h := range in {
		out[i] = lib.HashString(h)
	}
	return out
}

const tileWidth = 256

// Tile returns the concatenated 32-byte hashes of tile (level, index): the subtree hashes at
// height `level` for positions [index*256, index*256+256) that exist in the current tree.
// full reports whether the tile holds all 256 hashes (and is therefore immutable).
func (l *Log) Tile(level, index uint64) (data []byte, full bool, err error) {
	if level > 40 {
		return nil, false, errors.New("level out of range")
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	span := uint64(1) << level
	avail := l.tree.Size() / span // complete subtrees at this level
	start := index * tileWidth
	if start >= avail {
		return nil, false, errors.New("tile not found")
	}
	end := min(start+tileWidth, avail)
	var buf bytes.Buffer
	for i := start; i < end; i++ {
		buf.Write(l.tree.Subtree(i*span, span))
	}
	return buf.Bytes(), end-start == tileWidth, nil
}
