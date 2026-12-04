// Package attest implements signed attestation receipts for the AIEOS
// depth sprint (v0.19.0, Track 165). An Attestation is a bounded, signed
// receipt issued by a mesh peer about a subject fingerprint — typically an
// agent manifest revision ("sha256:…") — recording an endorsement or a
// review. Receipts ride capability announces, persist as a bounded JSONL
// trail under agents/attestations/, and are inspected via
// `rhizome mesh attest`.
//
// Attestations are receipts, not channels: they never widen authority.
// Consumers (peer-score seeding, evolved-skill provenance) treat them as
// capped, decayed evidence — see docs/design/v0.19.0-sprint.md.
package attest

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Kind classifies an attestation receipt.
type Kind string

const (
	// KindEndorsement records a peer vouching for a subject (score/tasks).
	KindEndorsement Kind = "endorsement"
	// KindReview records a human/agent review bound to a subject fingerprint.
	KindReview Kind = "review"
)

// Valid reports whether k is a known attestation kind.
func (k Kind) Valid() bool {
	return k == KindEndorsement || k == KindReview
}

// Attestation is a signed receipt. Subject is a "sha256:" content
// fingerprint (manifest revision, draft, …); Payload is kind-specific
// JSON (endorsement: {score,tasks,note}; review: {note,draft}).
type Attestation struct {
	// ID is the receipt's content fingerprint ("sha256:…", 16 bytes).
	ID string `json:"id"`
	// IssuerPeer is the issuing node's libp2p peer id.
	IssuerPeer string `json:"issuer_peer"`
	// Subject is the fingerprint the receipt is about.
	Subject string `json:"subject"`
	// Kind is endorsement or review.
	Kind Kind `json:"kind"`
	// Payload carries kind-specific fields as a JSON object.
	Payload json.RawMessage `json:"payload,omitempty"`
	// IssuedAt is when the receipt was minted.
	IssuedAt time.Time `json:"issued_at"`
	// ExpiresAt optionally bounds the receipt's validity; zero = no expiry.
	ExpiresAt time.Time `json:"expires_at,omitempty"`
	// Signature is the Ed25519 signature over the canonical encoding of
	// every field except ID and Signature.
	Signature []byte `json:"signature,omitempty"`
}

// canonical returns the signed JSON encoding (ID and Signature excluded).
func (a *Attestation) canonical() ([]byte, error) {
	id, sig := a.ID, a.Signature
	a.ID, a.Signature = "", nil
	defer func() { a.ID, a.Signature = id, sig }()
	return json.Marshal(a)
}

// Sign stamps IssuerPeer/IssuedAt (when unset), computes ID, and signs.
func (a *Attestation) Sign(issuerPeer string, priv ed25519.PrivateKey) error {
	if !a.Kind.Valid() {
		return fmt.Errorf("invalid attestation kind %q", a.Kind)
	}
	if !strings.HasPrefix(a.Subject, "sha256:") {
		return fmt.Errorf("subject must be a sha256: fingerprint, got %q", a.Subject)
	}
	if a.Payload == nil {
		a.Payload = json.RawMessage("{}")
	}
	if a.IssuerPeer == "" {
		a.IssuerPeer = issuerPeer
	}
	if a.IssuedAt.IsZero() {
		a.IssuedAt = time.Now().UTC()
	}
	a.Signature = nil
	payload, err := a.canonical()
	if err != nil {
		return fmt.Errorf("encode attestation: %w", err)
	}
	sum := sha256.Sum256(payload)
	a.ID = "sha256:" + hex.EncodeToString(sum[:16])
	a.Signature = ed25519.Sign(priv, payload)
	return nil
}

// Verify checks the signature against the issuer's public key and that the
// ID matches the signed content. The caller must additionally confirm
// IssuerPeer matches the transport peer for received receipts.
func (a *Attestation) Verify(pub ed25519.PublicKey) error {
	if len(a.Signature) == 0 {
		return fmt.Errorf("unsigned attestation")
	}
	payload, err := a.canonical()
	if err != nil {
		return fmt.Errorf("encode attestation: %w", err)
	}
	if !ed25519.Verify(pub, payload, a.Signature) {
		return fmt.Errorf("invalid attestation signature")
	}
	sum := sha256.Sum256(payload)
	want := "sha256:" + hex.EncodeToString(sum[:16])
	if a.ID != want {
		return fmt.Errorf("attestation id mismatch")
	}
	return nil
}

// Expired reports whether the receipt is past its ExpiresAt.
func (a *Attestation) Expired(now time.Time) bool {
	return !a.ExpiresAt.IsZero() && now.After(a.ExpiresAt)
}

// PayloadField decodes a single string field from Payload.
func (a *Attestation) PayloadField(key string) string {
	var m map[string]any
	if err := json.Unmarshal(a.Payload, &m); err != nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

// PayloadInt decodes a single numeric field from Payload.
func (a *Attestation) PayloadInt(key string) int {
	var m map[string]any
	if err := json.Unmarshal(a.Payload, &m); err != nil {
		return 0
	}
	f, _ := m[key].(float64)
	return int(f)
}

// MarshalPayload builds a kind payload object.
func MarshalPayload(fields map[string]any) json.RawMessage {
	b, err := json.Marshal(fields)
	if err != nil {
		return json.RawMessage("{}")
	}
	return b
}

// Store is the bounded JSONL receipt trail at <dir>/attestations.jsonl.
// Append evicts expired receipts first, then oldest, once the trail
// exceeds max entries.
type Store struct {
	mu   sync.Mutex
	path string
	max  int
}

// NewStore returns a store persisting to dir/attestations.jsonl bounded
// to max entries (<=0 means unbounded).
func NewStore(dir string, maxEntries int) *Store {
	return &Store{path: filepath.Join(dir, "attestations.jsonl"), max: maxEntries}
}

// Path returns the JSONL trail location.
func (s *Store) Path() string { return s.path }

// Append verifies nothing (callers verify first) and appends a, deduping
// on ID, then enforces the bound.
func (s *Store) Append(a *Attestation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.loadLocked()
	if err != nil {
		return err
	}
	for _, ex := range all {
		if ex.ID == a.ID {
			return nil // already recorded
		}
	}
	all = append(all, *a)
	all = s.evictLocked(all)
	return s.saveLocked(all)
}

// List returns stored receipts, optionally filtered by subject prefix and
// kind. Newest first.
func (s *Store) List(subject string, kind Kind) ([]Attestation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	var out []Attestation
	for i := len(all) - 1; i >= 0; i-- {
		a := all[i]
		if subject != "" && !strings.HasPrefix(a.Subject, subject) {
			continue
		}
		if kind != "" && a.Kind != kind {
			continue
		}
		out = append(out, a)
	}
	return out, nil
}

// Get returns the receipt with the given ID.
func (s *Store) Get(id string) (*Attestation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].ID == id {
			return &all[i], nil
		}
	}
	return nil, fmt.Errorf("no attestation %q", id)
}

// AppendAll ingests a batch (capability-announce receipts), deduping on
// ID and enforcing the bound once.
func (s *Store) AppendAll(batch []Attestation) error {
	if len(batch) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.loadLocked()
	if err != nil {
		return err
	}
	seen := make(map[string]bool, len(all))
	for _, a := range all {
		seen[a.ID] = true
	}
	for _, a := range batch {
		if !seen[a.ID] {
			seen[a.ID] = true
			all = append(all, a)
		}
	}
	all = s.evictLocked(all)
	return s.saveLocked(all)
}

// All returns every stored receipt (oldest first) — used to embed local
// receipts into capability announces.
func (s *Store) All() ([]Attestation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLocked()
}

func (s *Store) loadLocked() ([]Attestation, error) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []Attestation
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var a Attestation
		if err := json.Unmarshal([]byte(line), &a); err == nil {
			out = append(out, a)
		}
	}
	return out, nil
}

func (s *Store) saveLocked(all []Attestation) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	var b strings.Builder
	for _, a := range all {
		line, err := json.Marshal(a)
		if err != nil {
			return err
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// evictLocked enforces the entry bound: expired receipts go first, then
// oldest IssuedAt.
func (s *Store) evictLocked(all []Attestation) []Attestation {
	if s.max <= 0 || len(all) <= s.max {
		return all
	}
	now := time.Now().UTC()
	keep := all[:0]
	for _, a := range all {
		if !a.Expired(now) {
			keep = append(keep, a)
		}
	}
	for len(keep) > s.max {
		oldest := 0
		for i := range keep {
			if keep[i].IssuedAt.Before(keep[oldest].IssuedAt) {
				oldest = i
			}
		}
		keep = append(keep[:oldest], keep[oldest+1:]...)
	}
	return keep
}

// SortedByIssued returns receipts sorted oldest→newest (stable for display).
func SortedByIssued(in []Attestation) {
	sort.SliceStable(in, func(i, j int) bool {
		return in[i].IssuedAt.Before(in[j].IssuedAt)
	})
}
