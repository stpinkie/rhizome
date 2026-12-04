// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package web3

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"strings"

	"golang.org/x/crypto/sha3"
)

// Inclusion-proof groundwork for the A4 tx lifecycle (ALIGNMENT §A4.2):
// eth_getProof returns an account/storage Merkle proof against a block's
// state root. This file decodes those proofs and verifies the *state-trie*
// path — balance/nonce/codeHash at a block — which is the substrate a
// light client (nimbus-verified-proxy / helios tenants) needs before it
// can attest chain state without trusting the RPC.
//
// Transaction-level inclusion (receipt status/logs against the receipt
// trie, or beacon-block bodies against the execution payload) is the
// second half and remains PARTIAL — see docs/design/web3-tx-lifecycle.md.

// ProofResult is the decoded eth_getProof payload.
type ProofResult struct {
	Address      string       `json:"address"`
	AccountProof []string     `json:"accountProof"` // RLP nodes, 0x hex
	Balance      string       `json:"balance"`      // hex quantity
	CodeHash     string       `json:"codeHash"`
	Nonce        string       `json:"nonce"` // hex quantity
	StorageHash  string       `json:"storageHash"`
	StorageProof []StorageKey `json:"storageProof"`
}

// StorageKey is one eth_getProof storage entry.
type StorageKey struct {
	Key   string   `json:"key"`
	Value string   `json:"value"`
	Proof []string `json:"proof"`
}

// DecodeProof parses an eth_getProof JSON-RPC result.
func DecodeProof(raw json.RawMessage) (*ProofResult, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var p ProofResult
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("decode eth_getProof: %w", err)
	}
	return &p, nil
}

// AccountPathNibbles converts a 20-byte hex address to the 64 state-trie
// path nibbles (addresses are left-padded to 32 bytes).
func AccountPathNibbles(addr string) ([]byte, error) {
	b, err := hex.DecodeString(strings.TrimPrefix(strings.ToLower(addr), "0x"))
	if err != nil {
		return nil, fmt.Errorf("decode address %q: %w", addr, err)
	}
	if len(b) != 20 {
		return nil, fmt.Errorf("address %q is %d bytes, want 20", addr, len(b))
	}
	padded := make([]byte, 32)
	copy(padded[12:], b)
	out := make([]byte, 64)
	for i, v := range padded {
		out[i*2] = v >> 4
		out[i*2+1] = v & 0x0f
	}
	return out, nil
}

// DecodeHexProof converts 0x-hex proof strings to raw node bytes.
func DecodeHexProof(items []string) ([][]byte, error) {
	out := make([][]byte, len(items))
	for i, s := range items {
		s = strings.TrimPrefix(s, "0x")
		b, err := hex.DecodeString(s)
		if err != nil {
			return nil, fmt.Errorf("proof item %d: %w", i, err)
		}
		out[i] = b
	}
	return out, nil
}

// QuantityToBig parses a hex quantity string ("0x…") to big.Int.
func QuantityToBig(s string) (*big.Int, error) {
	if s == "" || s == "0x" {
		return new(big.Int), nil
	}
	v, ok := new(big.Int).SetString(strings.TrimPrefix(s, "0x"), 16)
	if !ok {
		return nil, fmt.Errorf("bad quantity %q", s)
	}
	return v, nil
}

// --- Minimal RLP + hexary-MPT proof verification -------------------------
//
// No trie dependency: the state trie is a hexary Merkle Patricia tree
// whose nodes are RLP lists. A proof is the ordered set of sibling nodes
// along one path; verification walks the path from the root node (the
// proof item whose node reference hashes to stateRoot) down to the leaf,
// resolving child references against the proof set.

// rlpItem is one decoded RLP element (string or list).
type rlpItem struct {
	str  []byte
	list []rlpItem
	isL  bool
}

func trieDecode(b []byte) (rlpItem, error) {
	it, rest, err := trieDecodeOne(b)
	if err != nil {
		return rlpItem{}, err
	}
	if len(rest) != 0 {
		return rlpItem{}, fmt.Errorf("trailing RLP bytes")
	}
	return it, nil
}

func trieDecodeOne(b []byte) (rlpItem, []byte, error) {
	if len(b) == 0 {
		return rlpItem{}, nil, fmt.Errorf("empty RLP")
	}
	p := b[0]
	switch {
	case p < 0x80: // single byte
		return rlpItem{str: []byte{p}}, b[1:], nil
	case p < 0xb8: // short string
		l := int(p - 0x80)
		if len(b) < 1+l {
			return rlpItem{}, nil, fmt.Errorf("short string overrun")
		}
		return rlpItem{str: b[1 : 1+l]}, b[1+l:], nil
	case p < 0xc0: // long string
		ll := int(p - 0xb7)
		if len(b) < 1+ll {
			return rlpItem{}, nil, fmt.Errorf("long string len overrun")
		}
		lb := b[1 : 1+ll]
		l := 0
		for _, c := range lb {
			l = l<<8 | int(c)
		}
		if len(b) < 1+ll+l {
			return rlpItem{}, nil, fmt.Errorf("long string overrun")
		}
		return rlpItem{str: b[1+ll : 1+ll+l]}, b[1+ll+l:], nil
	default: // list
		if p < 0xf8 {
			l := int(p - 0xc0)
			return trieDecodeList(b[1:1+l], b[1+l:])
		}
		ll := int(p - 0xf7)
		if len(b) < 1+ll {
			return rlpItem{}, nil, fmt.Errorf("list len overrun")
		}
		lb := b[1 : 1+ll]
		l := 0
		for _, c := range lb {
			l = l<<8 | int(c)
		}
		return trieDecodeList(b[1+ll:1+ll+l], b[1+ll+l:])
	}
}

func trieDecodeList(payload, rest []byte) (rlpItem, []byte, error) {
	it := rlpItem{isL: true}
	for len(payload) > 0 {
		var child rlpItem
		var err error
		child, payload, err = trieDecodeOne(payload)
		if err != nil {
			return rlpItem{}, nil, err
		}
		it.list = append(it.list, child)
	}
	return it, rest, nil
}

func keccak(b []byte) []byte {
	h := sha3.NewLegacyKeccak256()
	h.Write(b)
	return h.Sum(nil)
}

// nodeRef is the trie reference for a raw node: the RLP bytes when
// shorter than 32 (embedded), else Keccak-256 of the RLP.
func nodeRef(rlp []byte) []byte {
	if len(rlp) < 32 {
		return rlp
	}
	return keccak(rlp)
}

// compactToNibbles decodes hex-prefix compact path: first nibble flags
// (odd/even + leaf terminator).
func compactToNibbles(compact []byte) (nibbles []byte, isLeaf bool, err error) {
	if len(compact) == 0 {
		return nil, false, nil
	}
	// nibbles are the hex digits of the flags byte + rest.
	all := make([]byte, 0, len(compact)*2)
	for _, c := range compact {
		all = append(all, c>>4, c&0x0f)
	}
	flags := all[0]
	isLeaf = flags&2 != 0
	odd := flags&1 != 0
	// all[1:] holds the path nibbles; even-length paths carry a leading
	// padding nibble, odd-length paths start on a real nibble.
	body := all[1:]
	if odd {
		return body, isLeaf, nil
	}
	if len(body) < 2 || body[0] != 0 {
		return nil, false, fmt.Errorf("bad compact path parity")
	}
	return body[1:], isLeaf, nil
}

// VerifyStateProof verifies an eth_getProof-style proof: proof is the
// list of 0x-hex RLP nodes along keyPath (nibbles). Returns the leaf's
// raw value bytes on success. Order-independent: the root is identified
// as the proof node whose reference equals rootHash.
func VerifyStateProof(rootHash []byte, keyPath []byte, proofHex []string) ([]byte, error) {
	proof, err := DecodeHexProof(proofHex)
	if err != nil {
		return nil, err
	}
	if len(proof) == 0 {
		return nil, fmt.Errorf("empty proof")
	}
	// Index decoded nodes by their trie reference.
	nodes := make(map[string][]byte, len(proof))
	var rootNode []byte
	for _, p := range proof {
		ref := nodeRef(p)
		if bytes.Equal(ref, rootHash) {
			rootNode = p
		}
		nodes[string(ref)] = p
	}
	if rootNode == nil {
		return nil, fmt.Errorf("no proof node hashes to the state root")
	}

	// Walk root → leaf. cur is the raw RLP of the current node.
	cur := rootNode
	remaining := keyPath
	for {
		it, err := trieDecode(cur)
		if err != nil {
			return nil, fmt.Errorf("decode trie node: %w", err)
		}
		if len(it.list) == 17 {
			// Branch node: consume one nibble.
			if len(remaining) == 0 {
				// Value slot — the leaf value is the last item.
				v := it.list[16]
				if len(v.str) == 0 {
					return nil, fmt.Errorf("empty branch value")
				}
				return v.str, nil
			}
			child := it.list[remaining[0]]
			if len(child.str) == 0 {
				return nil, fmt.Errorf("path missing at branch nibble %d", remaining[0])
			}
			remaining = remaining[1:]
			next, ok := resolveChild(child.str, nodes)
			if !ok {
				return nil, fmt.Errorf("proof missing child node")
			}
			cur = next
			continue
		}
		if len(it.list) == 2 {
			// Extension or leaf: compact path prefix.
			compact := it.list[0].str
			prefix, isLeaf, err := compactToNibbles(compact)
			if err != nil {
				return nil, err
			}
			if len(remaining) < len(prefix) || !bytes.Equal(remaining[:len(prefix)], prefix) {
				return nil, fmt.Errorf("compact prefix mismatch")
			}
			remaining = remaining[len(prefix):]
			if isLeaf {
				if len(remaining) != 0 {
					return nil, fmt.Errorf("leaf reached with %d nibbles left", len(remaining))
				}
				return it.list[1].str, nil
			}
			child := it.list[1]
			next, ok := resolveChild(child.str, nodes)
			if !ok {
				return nil, fmt.Errorf("proof missing extension child")
			}
			cur = next
			continue
		}
		return nil, fmt.Errorf("malformed trie node (%d items)", len(it.list))
	}
}

// resolveChild resolves a child reference: embedded nodes (<32 bytes) are
// the reference itself; hash references must exist in the proof set.
func resolveChild(ref []byte, nodes map[string][]byte) ([]byte, bool) {
	if len(ref) < 32 {
		return ref, true // embedded node — ref IS the RLP
	}
	if n, ok := nodes[string(ref)]; ok {
		return n, true
	}
	return nil, false
}

// VerifyAccountProof verifies an eth_getProof account proof against a
// state root and returns the RLP-encoded account (nonce, balance,
// storageRoot, codeHash) as raw value bytes. The caller decodes the
// account fields itself — kept at the trie layer so storage proofs reuse
// the same walker.
func VerifyAccountProof(stateRoot []byte, addrHex string, proofHex []string) ([]byte, error) {
	path, err := AccountPathNibbles(addrHex)
	if err != nil {
		return nil, err
	}
	return VerifyStateProof(stateRoot, path, proofHex)
}

// RPCProofCall is the minimal JSON-RPC call shape the verifier needs —
// satisfied by *Provider.Call and test fakes.
type RPCProofCall func(ctx context.Context, method string, params []any) (json.RawMessage, error)

// ProofVerification is the outcome of VerifyAccountProofAt.
type ProofVerification struct {
	Proof *ProofResult
	// StateRoot is the block header root the proof verified against.
	StateRoot string `json:"state_root"`
	// BlockTag echoes the tag/number the proof was fetched at.
	BlockTag string `json:"block_tag"`
	// AccountRLP is the verified account's raw RLP value bytes (hex).
	AccountRLP string `json:"account_rlp"`
}

// VerifyAccountProofAt performs the full eth_getProof check against a
// live endpoint: fetch the proof at blockTag, fetch that block's header
// for its stateRoot, and verify the account path hashes to it. This is
// the honest light-client-grade check available without a beacon light
// client — it proves the RPC's claimed state is self-consistent at the
// requested block, not that the block is canonical.
func VerifyAccountProofAt(
	ctx context.Context,
	call RPCProofCall,
	addrHex, blockTag string,
) (*ProofVerification, error) {
	addrHex = strings.ToLower(strings.TrimSpace(addrHex))
	if !strings.HasPrefix(addrHex, "0x") {
		addrHex = "0x" + addrHex
	}
	if blockTag == "" {
		blockTag = "latest"
	}

	proofRaw, err := call(ctx, "eth_getProof", []any{addrHex, []string{}, blockTag})
	if err != nil {
		return nil, fmt.Errorf("eth_getProof: %w", err)
	}
	proof, err := DecodeProof(proofRaw)
	if err != nil {
		return nil, err
	}

	headerRaw, err := call(ctx, "eth_getBlockByNumber", []any{blockTag, false})
	if err != nil {
		return nil, fmt.Errorf("eth_getBlockByNumber: %w", err)
	}
	var header struct {
		StateRoot string `json:"stateRoot"`
	}
	if err := json.Unmarshal(headerRaw, &header); err != nil || header.StateRoot == "" {
		return nil, fmt.Errorf("eth_getBlockByNumber: missing stateRoot")
	}
	stateRoot, err := hex.DecodeString(strings.TrimPrefix(header.StateRoot, "0x"))
	if err != nil || len(stateRoot) != 32 {
		return nil, fmt.Errorf("eth_getBlockByNumber: bad stateRoot %q", header.StateRoot)
	}

	accountRLP, err := VerifyAccountProof(stateRoot, addrHex, proof.AccountProof)
	if err != nil {
		return nil, fmt.Errorf("account proof verification failed: %w", err)
	}
	return &ProofVerification{
		Proof:      proof,
		StateRoot:  header.StateRoot,
		BlockTag:   blockTag,
		AccountRLP: "0x" + hex.EncodeToString(accountRLP),
	}, nil
}
