// Package lease implements the pure (non-network) half of A2 boot
// authority: lease records, fencing epochs, HLC timestamps, the per-scope
// signed hash-chained log, and its on-disk storage. Wire transport lives in
// the /rhizome/lease/1.0.0 protocol handler built on top of this package.
//
// Design: docs/design/lease-resume.md.
package lease

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
)

// Lease scope identifiers — one independent lease per authoritative
// datatype (design §2). Activity/chat are deliberately absent: the
// activity feed is a derived projection of already-fenced events and
// chat sessions are per-device state (session-home model is future
// work). Swarm/blackboard state is likewise out of v1 scope.
const (
	ScopeWorkspace = "workspace"
	ScopeConfig    = "config"
	ScopeSigning   = "signing"
	ScopeTasks     = "tasks"
)

// Scopes returns the default set of lease scopes in stable order.
func Scopes() []string {
	return []string{
		ScopeWorkspace, ScopeConfig, ScopeSigning, ScopeTasks,
	}
}

// LeaseKeyInfo is the HKDF info string for the domain-separated lease
// signing key (design §9).
const LeaseKeyInfo = "rhizome-lease-key"

// LeaseRecord is the signed authority statement for one scope
// (design §3/§7). Epoch is monotonic per scope and never reused.
type LeaseRecord struct {
	Scope      string `json:"scope"`
	Holder     string `json:"holder"` // peer ID of the epoch holder
	Epoch      uint64 `json:"epoch"`
	IssuedAt   int64  `json:"issued_at"`          // unix seconds
	ExpiresAt  int64  `json:"expires_at"`         // unix seconds
	PrevRecord string `json:"prev_record"`        // hash of prior record, "" for genesis
	Released   bool   `json:"released,omitempty"` // voluntary step-down; epoch still counts
	Signature  string `json:"signature"`          // hex ed25519 over canonicalSignedRecord
}

// canonicalSignedRecord returns the record with Signature cleared, for
// deterministic signing bytes. Struct fields only — no maps — so
// json.Marshal output is canonical (design §7).
func (r *LeaseRecord) canonicalSignedRecord() LeaseRecord {
	cp := *r
	cp.Signature = ""
	return cp
}

// SignRecord signs the record with the holder's lease key.
func (r *LeaseRecord) SignRecord(priv ed25519.PrivateKey) {
	payload, err := json.Marshal(r.canonicalSignedRecord())
	if err != nil {
		// LeaseRecord is all scalar fields; marshal cannot fail.
		panic(fmt.Sprintf("lease: marshal record: %v", err))
	}
	r.Signature = hex.EncodeToString(ed25519.Sign(priv, payload))
}

// VerifyRecord checks the record signature against pub. It also enforces
// internal consistency: the record must be well-formed for its scope.
func (r *LeaseRecord) VerifyRecord(pub ed25519.PublicKey) bool {
	if r.Scope == "" || r.Holder == "" || r.Epoch == 0 {
		return false
	}
	if r.ExpiresAt <= r.IssuedAt {
		return false
	}
	sig, err := hex.DecodeString(r.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false
	}
	payload, err := json.Marshal(r.canonicalSignedRecord())
	if err != nil {
		return false
	}
	return ed25519.Verify(pub, payload, sig)
}

// Hash returns the canonical hash of the record (signature included) —
// used for PrevRecord linkage and LeaseState comparison.
func (r *LeaseRecord) Hash() string {
	payload, err := json.Marshal(r)
	if err != nil {
		panic(fmt.Sprintf("lease: marshal record: %v", err))
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// Newer reports whether a supersedes b for the same scope. Higher epoch
// wins; on equal epoch the lower peer ID wins (deterministic tie-break,
// design §3). Records for different scopes are not comparable.
func (a *LeaseRecord) Newer(b *LeaseRecord) bool {
	if a.Scope != b.Scope {
		return false
	}
	if a.Epoch != b.Epoch {
		return a.Epoch > b.Epoch
	}
	return a.Holder < b.Holder
}

// ValidAt reports whether the record's lease is unexpired at unix time now.
func (r *LeaseRecord) ValidAt(now int64) bool {
	return !r.Released && now < r.ExpiresAt
}
