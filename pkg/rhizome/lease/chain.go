package lease

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

// ChainEntry is one record in a scope's signed hash-chained log
// (design §6/§7). Seq is the total order within the scope; HLC is
// observational ("who spoke first") metadata, not the sort key.
type ChainEntry struct {
	Seq         uint64 `json:"seq"`
	HLC         HLC    `json:"hlc"`
	Scope       string `json:"scope"`
	Epoch       uint64 `json:"epoch"`  // lease epoch under which it was accepted
	Signer      string `json:"signer"` // peer ID of the signing holder — resolves which lease pubkey verifies
	Op          string `json:"op"`     // "write", "config_set", "sign_request", …
	PayloadHash string `json:"payload_hash"`
	PrevHash    string `json:"prev_hash"`
	PrevSegHead string `json:"prev_seg_head,omitempty"` // set on segment-first entries
	Signature   string `json:"signature"`
}

// canonicalSignedEntry returns the entry with Signature cleared.
func (e *ChainEntry) canonicalSignedEntry() ChainEntry {
	cp := *e
	cp.Signature = ""
	return cp
}

// SignEntry signs the entry with the scope-holder's lease key.
func (e *ChainEntry) SignEntry(priv ed25519.PrivateKey) {
	payload, err := json.Marshal(e.canonicalSignedEntry())
	if err != nil {
		panic(fmt.Sprintf("lease: marshal entry: %v", err))
	}
	e.Signature = hex.EncodeToString(ed25519.Sign(priv, payload))
}

// VerifyEntry checks signature and internal consistency.
func (e *ChainEntry) VerifyEntry(pub ed25519.PublicKey) bool {
	if e.Scope == "" || e.Signer == "" || e.Op == "" || e.PayloadHash == "" {
		return false
	}
	sig, err := hex.DecodeString(e.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false
	}
	payload, err := json.Marshal(e.canonicalSignedEntry())
	if err != nil {
		return false
	}
	return ed25519.Verify(pub, payload, sig)
}

// EntryHash returns the canonical hash of the full entry (signature
// included) — the value referenced by PrevHash / PrevSegHead / ChainHead.
func (e *ChainEntry) EntryHash() string {
	payload, err := json.Marshal(e)
	if err != nil {
		panic(fmt.Sprintf("lease: marshal entry: %v", err))
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// ErrFork is returned when a remote entry conflicts with an existing entry
// at the same Seq — divergent accepted writes, i.e. fencing was breached
// or a zombie wrote. Callers must surface this; it is evidence, not noise.
var ErrFork = errors.New("lease: conflicting chain entries at same seq")

// ErrStaleEpoch is returned for entries signed under an epoch below the
// highest the store has already accepted — the fencing rejection.
var ErrStaleEpoch = errors.New("lease: stale fencing epoch")

// SeqLess reports whether a should sort before b in chain order.
func SeqLess(a, b *ChainEntry) bool { return a.Seq < b.Seq }
