package lib

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"math/bits"
)

// Merkle tree per RFC 6962 / RFC 9162. Leaves are the already-computed leaf hashes
// (SHA-256(0x00 || JCS(record))); interior nodes are SHA-256(0x01 || left || right).

func hashChildren(l, r []byte) []byte {
	h := sha256.New()
	h.Write([]byte{0x01})
	h.Write(l)
	h.Write(r)
	return h.Sum(nil)
}

// EmptyRoot is the root of a tree with no leaves.
func EmptyRoot() []byte { h := sha256.Sum256(nil); return h[:] }

// Tree is an append-only Merkle tree that caches perfect subtrees.
type Tree struct {
	leaves [][]byte
	cache  map[[2]uint64][]byte
}

func NewTree() *Tree { return &Tree{cache: map[[2]uint64][]byte{}} }

func (t *Tree) Size() uint64 { return uint64(len(t.leaves)) }

func (t *Tree) Append(leaf []byte) { t.leaves = append(t.leaves, append([]byte(nil), leaf...)) }

func (t *Tree) Leaf(i uint64) []byte { return t.leaves[i] }

// Root of the first n leaves.
func (t *Tree) Root(n uint64) []byte {
	if n == 0 {
		return EmptyRoot()
	}
	return t.hash(0, n)
}

// Subtree returns MTH(D[start:start+n]); the range must lie inside the tree.
func (t *Tree) Subtree(start, n uint64) []byte { return t.hash(start, n) }

// hash returns MTH(D[start:start+n]).
func (t *Tree) hash(start, n uint64) []byte {
	if n == 1 {
		return t.leaves[start]
	}
	perfect := n&(n-1) == 0
	if perfect {
		if h, ok := t.cache[[2]uint64{start, n}]; ok {
			return h
		}
	}
	k := splitPoint(n)
	h := hashChildren(t.hash(start, k), t.hash(start+k, n-k))
	if perfect {
		t.cache[[2]uint64{start, n}] = h
	}
	return h
}

// splitPoint is the largest power of two strictly less than n (n >= 2).
func splitPoint(n uint64) uint64 { return 1 << (bits.Len64(n-1) - 1) }

// InclusionProof for leaf m in the tree of the first n leaves.
func (t *Tree) InclusionProof(m, n uint64) ([][]byte, error) {
	if n > t.Size() || m >= n {
		return nil, errors.New("index out of range for tree size")
	}
	return t.path(m, 0, n), nil
}

func (t *Tree) path(m, start, n uint64) [][]byte {
	if n == 1 {
		return nil
	}
	k := splitPoint(n)
	if m < k {
		return append(t.path(m, start, k), t.hash(start+k, n-k))
	}
	return append(t.path(m-k, start+k, n-k), t.hash(start, k))
}

// ConsistencyProof between the first m leaves and the first n leaves.
func (t *Tree) ConsistencyProof(m, n uint64) ([][]byte, error) {
	if n > t.Size() || m == 0 || m > n {
		return nil, errors.New("sizes out of range")
	}
	if m == n {
		return nil, nil
	}
	return t.subproof(m, 0, n, true), nil
}

func (t *Tree) subproof(m, start, n uint64, b bool) [][]byte {
	if m == n {
		if b {
			return nil
		}
		return [][]byte{t.hash(start, n)}
	}
	k := splitPoint(n)
	if m <= k {
		return append(t.subproof(m, start, k, b), t.hash(start+k, n-k))
	}
	return append(t.subproof(m-k, start+k, n-k, false), t.hash(start, k))
}

// VerifyInclusion checks an RFC 9162 inclusion proof.
func VerifyInclusion(leaf []byte, index, size uint64, proof [][]byte, root []byte) bool {
	if index >= size {
		return false
	}
	fn, sn := index, size-1
	r := leaf
	for _, p := range proof {
		if sn == 0 {
			return false
		}
		if fn&1 == 1 || fn == sn {
			r = hashChildren(p, r)
			if fn&1 == 0 {
				for fn&1 == 0 && fn != 0 {
					fn >>= 1
					sn >>= 1
				}
			}
		} else {
			r = hashChildren(r, p)
		}
		fn >>= 1
		sn >>= 1
	}
	return sn == 0 && bytes.Equal(r, root)
}

// VerifyConsistency checks an RFC 9162 consistency proof between two roots.
func VerifyConsistency(first, second uint64, root1, root2 []byte, proof [][]byte) bool {
	if first == 0 || first > second {
		return false
	}
	if first == second {
		return len(proof) == 0 && bytes.Equal(root1, root2)
	}
	if first&(first-1) == 0 {
		proof = append([][]byte{root1}, proof...)
	}
	if len(proof) == 0 {
		return false
	}
	fn, sn := first-1, second-1
	for fn&1 == 1 {
		fn >>= 1
		sn >>= 1
	}
	fr, sr := proof[0], proof[0]
	for _, c := range proof[1:] {
		if sn == 0 {
			return false
		}
		if fn&1 == 1 || fn == sn {
			fr = hashChildren(c, fr)
			sr = hashChildren(c, sr)
			if fn&1 == 0 {
				for fn&1 == 0 && fn != 0 {
					fn >>= 1
					sn >>= 1
				}
			}
		} else {
			sr = hashChildren(sr, c)
		}
		fn >>= 1
		sn >>= 1
	}
	return bytes.Equal(fr, root1) && bytes.Equal(sr, root2) && sn == 0
}
