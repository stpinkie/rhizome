package agentmanifest

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Revocation is a signed tombstone for an agent manifest. It is persisted
// as agents/<id>.revoked.json alongside the manifests it retires, so it
// rides the same workspace sync channel. Receivers treat a tombstone as
// authoritative for manifests at or below its Revision; a later manifest
// with a higher revision supersedes the tombstone.
type Revocation struct {
	// AgentID is the revoked agent's id.
	AgentID string `json:"agent_id"`
	// PeerID is the issuing node's libp2p peer id.
	PeerID string `json:"peer_id"`
	// RevokedAt is when the tombstone was issued.
	RevokedAt time.Time `json:"revoked_at"`
	// Revision is the manifest revision the tombstone retires. Manifests
	// with Revision <= this value are dropped.
	Revision uint64 `json:"revision"`
	// Signature is the Ed25519 signature over the canonical JSON encoding
	// of the fields above.
	Signature []byte `json:"signature,omitempty"`
}

// canonical returns the signed JSON encoding (all fields except Signature).
func (r *Revocation) canonical() ([]byte, error) {
	sig := r.Signature
	r.Signature = nil
	defer func() { r.Signature = sig }()
	return json.Marshal(r)
}

// Sign stamps PeerID and RevokedAt (when unset) and signs the tombstone.
func (r *Revocation) Sign(peerID string, priv ed25519.PrivateKey) error {
	if r.PeerID == "" {
		r.PeerID = peerID
	}
	if r.RevokedAt.IsZero() {
		r.RevokedAt = time.Now().UTC()
	}
	r.Signature = nil
	payload, err := r.canonical()
	if err != nil {
		return fmt.Errorf("encode revocation: %w", err)
	}
	r.Signature = ed25519.Sign(priv, payload)
	return nil
}

// Verify checks the tombstone signature against the issuer's public key.
func (r *Revocation) Verify(pub ed25519.PublicKey) error {
	if len(r.Signature) == 0 {
		return fmt.Errorf("unsigned revocation")
	}
	payload, err := r.canonical()
	if err != nil {
		return fmt.Errorf("encode revocation: %w", err)
	}
	if !ed25519.Verify(pub, payload, r.Signature) {
		return fmt.Errorf("invalid revocation signature")
	}
	return nil
}

// SaveTo writes the tombstone atomically to <dir>/<agent-id>.revoked.json.
func (r *Revocation) SaveTo(dir string) error {
	if !ValidAgentID(r.AgentID) {
		return fmt.Errorf("invalid agent id %q", r.AgentID)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, r.AgentID+".revoked.json"), data, 0o600)
}

// writeFileAtomic writes data to path via a same-directory temp file +
// rename so readers never observe a partial document.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".atomic-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// LoadRevocations reads every *.revoked.json under dir, skipping invalid
// files.
func LoadRevocations(dir string) []Revocation {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []Revocation
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".revoked.json") {
			continue
		}
		//nolint:gosec // G304: entry names come from ReadDir over the agents dir, filtered to .revoked.json.
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var r Revocation
		if err := json.Unmarshal(data, &r); err != nil {
			continue
		}
		out = append(out, r)
	}
	return out
}

// Manifest lifecycle states reported to operators and receivers.
const (
	StateLive    = "live"
	StateExpired = "expired"
	StateRevoked = "revoked"
)

// ManifestState is a persisted manifest plus its lifecycle classification.
type ManifestState struct {
	Manifest
	State string `json:"state"`
}

// manifestState classifies m against tombstones and the wall clock.
func manifestState(m Manifest, revocations []Revocation, now time.Time) string {
	if m.ExpiresAt != nil && !m.ExpiresAt.After(now) {
		return StateExpired
	}
	for i := range revocations {
		r := &revocations[i]
		if r.AgentID == m.AgentID && r.PeerID == m.PeerID && r.Revision >= m.Revision {
			return StateRevoked
		}
	}
	return StateLive
}

// LoadAllStates reads every *.manifest.json under dir (skipping
// *.revoked.json tombstones and invalid files) and classifies each as
// live, expired, or revoked — unlike LoadAll it keeps dead entries so
// operators can inspect them.
func LoadAllStates(dir string) []ManifestState {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	revocations := LoadRevocations(dir)
	now := time.Now()
	var out []ManifestState
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" ||
			strings.HasSuffix(e.Name(), ".revoked.json") {
			continue
		}
		//nolint:gosec // G304: entry names come from ReadDir over the agents dir, filtered to .json.
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var m Manifest
		if err := json.Unmarshal(data, &m); err != nil {
			continue
		}
		out = append(out, ManifestState{
			Manifest: m,
			State:    manifestState(m, revocations, now),
		})
	}
	return out
}

// RevisionEntry is the persisted lifecycle state for one agent's manifests.
type RevisionEntry struct {
	// Revision is the last issued manifest revision.
	Revision uint64 `json:"revision"`
	// ContentFP fingerprints the manifest's content fields (everything
	// except the lifecycle/signature envelope). An unchanged content
	// fingerprint reuses the revision.
	ContentFP string `json:"content_fp"`
	// ManifestFP is the Fingerprint() of the last signed manifest, used as
	// the next issuance's supersedes pointer.
	ManifestFP string `json:"manifest_fp"`
}

// RevisionDecision is the lifecycle stamp for one manifest issuance.
type RevisionDecision struct {
	// Revision is the revision to stamp on the manifest.
	Revision uint64
	// Supersedes is the prior manifest fingerprint, empty on first issue
	// or when content is unchanged.
	Supersedes string
	contentFP  string
}

// RevisionStore persists per-agent manifest revision counters as a JSON
// file. It must live outside the synced agents/ directory — manifests and
// tombstones sync across a node's devices, but revision counters must not
// (a synced counter could fork revisions across devices).
type RevisionStore struct {
	path    string
	mu      sync.Mutex
	entries map[string]RevisionEntry
	loaded  bool
}

// NewRevisionStore returns a store backed by path (created on first
// Commit). A nil *RevisionStore is not usable; callers that want the
// no-lifecycle behavior simply do not install one on the mesh.
func NewRevisionStore(path string) *RevisionStore {
	return &RevisionStore{path: path, entries: make(map[string]RevisionEntry)}
}

func (s *RevisionStore) load() {
	if s.loaded {
		return
	}
	s.loaded = true
	data, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	_ = json.Unmarshal(data, &s.entries)
}

func (s *RevisionStore) saveLocked() {
	data, err := json.MarshalIndent(s.entries, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return
	}
	_ = writeFileAtomic(s.path, data, 0o600)
}

// Decide returns the revision/supersedes stamp for an issuance whose
// content fingerprint is contentFP. Unchanged content reuses the current
// revision (re-announces are not new revisions); changed content advances
// the revision and points supersedes at the last signed manifest.
func (s *RevisionStore) Decide(agentID, contentFP string) RevisionDecision {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	e := s.entries[agentID]
	if e.ContentFP == contentFP && e.ContentFP != "" {
		return RevisionDecision{Revision: e.Revision, contentFP: contentFP}
	}
	return RevisionDecision{
		Revision:   e.Revision + 1,
		Supersedes: e.ManifestFP,
		contentFP:  contentFP,
	}
}

// Commit records the outcome of a Decide after the manifest was signed.
// manifestFP is Manifest.Fingerprint() of the signed document.
func (s *RevisionStore) Commit(agentID string, d RevisionDecision, manifestFP string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	s.entries[agentID] = RevisionEntry{
		Revision:   d.Revision,
		ContentFP:  d.contentFP,
		ManifestFP: manifestFP,
	}
	s.saveLocked()
}

// Current returns the last committed revision for agentID (0 when the
// agent has never been issued).
func (s *RevisionStore) Current(agentID string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	return s.entries[agentID].Revision
}

// ContentFingerprint returns a stable digest of the manifest's content
// fields — everything a receiver would consider "the same manifest" —
// excluding the issuance envelope (PeerID is constant per issuer and is
// still covered; IssuedAt, Revision, Supersedes, ExpiresAt, and Signature
// are excluded because they change or derive per issuance).
func (m *Manifest) ContentFingerprint() string {
	content := struct {
		AgentID       string               `json:"agent_id"`
		Name          string               `json:"name,omitempty"`
		Persona       string               `json:"persona,omitempty"`
		Models        []string             `json:"models,omitempty"`
		Skills        []string             `json:"skills,omitempty"`
		EvolvedSkills *EvolvedSkillSummary `json:"evolved_skills,omitempty"`
		Claims        map[string]string    `json:"claims,omitempty"`
		PeerID        string               `json:"peer_id"`
	}{
		AgentID:       m.AgentID,
		Name:          m.Name,
		Persona:       m.Persona,
		Models:        m.Models,
		Skills:        m.Skills,
		EvolvedSkills: m.EvolvedSkills,
		Claims:        m.Claims,
		PeerID:        m.PeerID,
	}
	data, err := json.Marshal(content)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:16])
}
