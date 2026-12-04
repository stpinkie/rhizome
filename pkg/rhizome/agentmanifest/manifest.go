// Package agentmanifest implements AIEOS-style agent identity manifests:
// signed documents describing an agent's identity, model, and skills, issued
// by the hosting node's Ed25519 identity. Manifests are embedded in mesh
// capability announcements and persisted to the synced workspace under
// agents/<id>.manifest.json so swarm members share a verifiable identity
// layer without a new wire protocol.
package agentmanifest

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Manifest is a signed AIEOS-style identity document for one agent.
type Manifest struct {
	// AgentID is the configured agent id (e.g. "main").
	AgentID string `json:"agent_id"`
	// Name is the agent's display name from config.
	Name string `json:"name,omitempty"`
	// Persona is a short identity descriptor; when the agent workspace has an
	// IDENTITY.md, this carries its sha256 fingerprint (prefixed "sha256:").
	Persona string `json:"persona,omitempty"`
	// Models lists the agent's configured model names (primary first).
	Models []string `json:"models,omitempty"`
	// Skills lists the agent's configured skill names.
	Skills []string `json:"skills,omitempty"`
	// EvolvedSkills summarizes machine-evolved skills in the agent's
	// workspace — a count + digest rather than names, so the manifest can
	// advertise that evolution produced skills without enumerating them.
	// Nil when the agent has none (emit-when-set).
	EvolvedSkills *EvolvedSkillSummary `json:"evolved_skills,omitempty"`
	// Claims is an emit-when-set map of posture assertions signed with the
	// manifest. v1 reserved keys: "tools" (comma-separated registered tool
	// names), "sandbox" (none|subprocess|sandbox-exec), "evolution"
	// (off|observe|draft|apply), "policy_digest" (sha256 of the node's
	// dispatch policy). Unknown keys pass through for forward
	// compatibility — receivers MUST NOT reject manifests carrying them.
	// Claims are issuer assertions: a receiver verifies authenticity,
	// not truth; claim trust derives from peer trust.
	Claims map[string]string `json:"claims,omitempty"`
	// Revision is the issuer's monotonic per-agent manifest revision (0 on
	// manifests issued without lifecycle tracking — wire-compatible with
	// pre-lifecycle builds).
	Revision uint64 `json:"revision,omitempty"`
	// ExpiresAt bounds how long receivers treat the manifest as live.
	// Absent means non-expiring (wire compatibility with old builds).
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	// Supersedes carries the Fingerprint() of the manifest revision this
	// issuance replaces, when the issuer re-issues after a content change.
	Supersedes string `json:"supersedes,omitempty"`
	// PeerID is the issuing node's libp2p peer id.
	PeerID string `json:"peer_id"`
	// IssuedAt is when the manifest was issued.
	IssuedAt time.Time `json:"issued_at"`
	// Signature is the Ed25519 signature over the canonical JSON encoding of
	// all fields above.
	Signature []byte `json:"signature,omitempty"`
}

// EvolvedSkillSummary advertises evolved-skill presence without naming the
// skills: Count plus a sha256 digest over the sorted name list, so peers can
// detect "this agent runs evolved skills" and notice set changes without
// learning which skills exist.
type EvolvedSkillSummary struct {
	Count  int    `json:"count"`
	Digest string `json:"digest"`
}

// EvolvedSkillSummaryFor builds the summary for a sorted (or unsorted) name
// list; nil when empty so manifests omit the field entirely.
func EvolvedSkillSummaryFor(names []string) *EvolvedSkillSummary {
	if len(names) == 0 {
		return nil
	}
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	sum := sha256.Sum256([]byte(strings.Join(sorted, "\n")))
	return &EvolvedSkillSummary{
		Count:  len(sorted),
		Digest: "sha256:" + hex.EncodeToString(sum[:16]),
	}
}

// Input carries the unsigned fields a node stamps into a manifest.
type Input struct {
	AgentID       string
	Name          string
	Persona       string
	Models        []string
	Skills        []string
	EvolvedSkills *EvolvedSkillSummary
	Claims        map[string]string
}

// agentIDPattern bounds manifest file names.
var agentIDPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)

// ValidAgentID reports whether id is usable in a manifest file name.
func ValidAgentID(id string) bool {
	return agentIDPattern.MatchString(id)
}

// canonical returns the signed JSON encoding (all fields except Signature).
func (m *Manifest) canonical() ([]byte, error) {
	sig := m.Signature
	m.Signature = nil
	defer func() { m.Signature = sig }()
	return json.Marshal(m)
}

// Sign stamps PeerID and IssuedAt (when unset) and signs the manifest.
func (m *Manifest) Sign(peerID string, priv ed25519.PrivateKey) error {
	if m.PeerID == "" {
		m.PeerID = peerID
	}
	if m.IssuedAt.IsZero() {
		m.IssuedAt = time.Now().UTC()
	}
	m.Signature = nil
	payload, err := m.canonical()
	if err != nil {
		return fmt.Errorf("encode manifest: %w", err)
	}
	m.Signature = ed25519.Sign(priv, payload)
	return nil
}

// Verify checks the manifest signature against the issuer's public key. The
// caller must additionally check that m.PeerID matches the transport peer.
func (m *Manifest) Verify(pub ed25519.PublicKey) error {
	if len(m.Signature) == 0 {
		return fmt.Errorf("unsigned manifest")
	}
	payload, err := m.canonical()
	if err != nil {
		return fmt.Errorf("encode manifest: %w", err)
	}
	if !ed25519.Verify(pub, payload, m.Signature) {
		return fmt.Errorf("invalid manifest signature")
	}
	return nil
}

// Fingerprint returns the sha256 of the manifest's canonical signed fields.
// It identifies a manifest revision for cheap comparison.
func (m *Manifest) Fingerprint() string {
	payload, err := m.canonical()
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(payload)
	return "sha256:" + hex.EncodeToString(sum[:16])
}

// SaveTo writes the manifest atomically to <dir>/<agent-id>.manifest.json.
func (m *Manifest) SaveTo(dir string) error {
	if !ValidAgentID(m.AgentID) {
		return fmt.Errorf("invalid agent id %q", m.AgentID)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, m.AgentID+".manifest.json")
	tmp, err := os.CreateTemp(dir, ".manifest-*.tmp")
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
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// LoadAll reads every *.manifest.json under dir, skipping invalid files,
// revocation tombstones (*.revoked.json), and dead manifests (expired or
// retired by a tombstone in the same directory).
func LoadAll(dir string) []Manifest {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	revocations := LoadRevocations(dir)
	now := time.Now()
	var out []Manifest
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
		if deadManifest(m, revocations, now) {
			continue
		}
		out = append(out, m)
	}
	return out
}
