// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package sync

import (
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/stpinkie/rhizome/pkg/rhizome/identity"
)

// Signed workspace commit manifests (A1 identity, ALIGNMENT §A1): a
// manifest binds a node's identity to a workspace commit — commit hash,
// tree hash, parents, message — so peers can verify *who* produced a
// workspace state without trusting the sync channel. Signing uses the
// node's PurposeCommit-derived key (identity.DerivePurpose) so manifest
// signatures are domain-separated from node/network signatures.
//
// The manifest attests provenance, not content: the tree hash commits
// to the file set via git's own hashing, so a verifier can re-derive the
// tree from any checkout and compare.

// CommitManifestVersion is the wire version.
const CommitManifestVersion = 1

// CommitManifest is the signed statement "node N produced workspace
// commit C (tree T) at time X".
type CommitManifest struct {
	Version   int      `json:"v"`
	Node      string   `json:"node"`   // peer id of the committing node
	Commit    string   `json:"commit"` // hex commit hash
	Tree      string   `json:"tree"`   // hex tree hash
	Parents   []string `json:"parents,omitempty"`
	Message   string   `json:"message"`
	Timestamp int64    `json:"ts"` // unix seconds
	Signature []byte   `json:"sig,omitempty"`
}

// SignCommitManifest builds and signs a manifest for commit c. priv must
// be the node's PurposeCommit key (or any Ed25519 key the verifier will
// resolve — the manifest carries no key id, so callers must agree out of
// band which derivation verifies).
func SignCommitManifest(priv ed25519.PrivateKey, nodeID string, c *object.Commit) (*CommitManifest, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("bad private key size")
	}
	if nodeID == "" {
		return nil, fmt.Errorf("node id required")
	}
	if c == nil {
		return nil, fmt.Errorf("nil commit")
	}
	m := &CommitManifest{
		Version:   CommitManifestVersion,
		Node:      nodeID,
		Commit:    c.Hash.String(),
		Tree:      c.TreeHash.String(),
		Message:   c.Message,
		Timestamp: time.Now().UTC().Unix(),
	}
	for _, p := range c.ParentHashes {
		m.Parents = append(m.Parents, p.String())
	}
	payload, err := m.canonical()
	if err != nil {
		return nil, err
	}
	m.Signature = identity.Sign(priv, payload)
	return m, nil
}

// ManifestForCommit resolves hash to a commit object and signs a
// manifest for it.
func ManifestForCommit(repo *git.Repository, hash plumbing.Hash,
	nodeID string, priv ed25519.PrivateKey,
) (*CommitManifest, error) {
	c, err := repo.CommitObject(hash)
	if err != nil {
		return nil, fmt.Errorf("resolve commit %s: %w", hash, err)
	}
	return SignCommitManifest(priv, nodeID, c)
}

// ManifestForHead signs a manifest for the repo's current HEAD.
func ManifestForHead(repo *git.Repository, nodeID string,
	priv ed25519.PrivateKey,
) (*CommitManifest, error) {
	head, err := repo.Head()
	if err != nil {
		return nil, fmt.Errorf("head: %w", err)
	}
	return ManifestForCommit(repo, head.Hash(), nodeID, priv)
}

// canonical returns the signed payload — the manifest JSON with
// Signature cleared, so sign and verify hash identical bytes.
func (m *CommitManifest) canonical() ([]byte, error) {
	cp := *m
	cp.Signature = nil
	return json.Marshal(cp)
}

// Verify checks version, structure, and the signature over the canonical
// payload. pub is the expected verifier key (e.g. derived via
// identity.PurposePublicKey with PurposeCommit).
func (m *CommitManifest) Verify(pub ed25519.PublicKey) error {
	if m == nil {
		return fmt.Errorf("nil manifest")
	}
	if m.Version != CommitManifestVersion {
		return fmt.Errorf("unsupported manifest version %d", m.Version)
	}
	if m.Node == "" || m.Commit == "" || m.Tree == "" {
		return fmt.Errorf("manifest missing node/commit/tree")
	}
	if len(m.Signature) == 0 {
		return fmt.Errorf("missing signature")
	}
	payload, err := m.canonical()
	if err != nil {
		return err
	}
	if !identity.Verify(pub, payload, m.Signature) {
		return fmt.Errorf("invalid manifest signature")
	}
	return nil
}
