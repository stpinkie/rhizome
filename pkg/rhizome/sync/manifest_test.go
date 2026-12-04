// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package sync

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func testCommit(t *testing.T) *object.Commit {
	t.Helper()
	return &object.Commit{
		Hash:         plumbing.NewHash("1111111111111111111111111111111111111111"),
		TreeHash:     plumbing.NewHash("2222222222222222222222222222222222222222"),
		ParentHashes: []plumbing.Hash{plumbing.NewHash("3333333333333333333333333333333333333333")},
		Message:      "feat: workspace change",
		Author:       object.Signature{Name: "n", Email: "n@x", When: time.Now()},
		Committer:    object.Signature{Name: "n", Email: "n@x", When: time.Now()},
	}
}

func TestCommitManifest_SignVerify(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m, err := SignCommitManifest(priv, "12D3KooWPeer", testCommit(t))
	if err != nil {
		t.Fatal(err)
	}
	if m.Version != CommitManifestVersion || m.Node != "12D3KooWPeer" {
		t.Fatalf("manifest fields: %+v", m)
	}
	if len(m.Parents) != 1 || m.Tree == "" {
		t.Fatalf("manifest incomplete: %+v", m)
	}
	if err := m.Verify(pub); err != nil {
		t.Fatalf("verify: %v", err)
	}
}

func TestCommitManifest_RejectsTamperAndWrongKey(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m, err := SignCommitManifest(priv, "n1", testCommit(t))
	if err != nil {
		t.Fatal(err)
	}
	m.Commit = "deadbeef" // tamper
	if err := m.Verify(pub); err == nil {
		t.Fatal("tampered manifest verified")
	}

	_, priv2, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m2, err := SignCommitManifest(priv2, "n1", testCommit(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := m2.Verify(pub); err == nil {
		t.Fatal("manifest signed by wrong key verified")
	}
}

func TestManifestForHead_RoundTrip(t *testing.T) {
	// OpenOrInit gives a real repo with the deterministic initial commit.
	repo, _, err := OpenOrInit(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m, err := ManifestForHead(repo, "peer-x", priv)
	if err != nil {
		t.Fatal(err)
	}
	head, err := repo.Head()
	if err != nil {
		t.Fatal(err)
	}
	if m.Commit != head.Hash().String() {
		t.Fatalf("manifest commit %s != head %s", m.Commit, head.Hash())
	}
	if err := m.Verify(pub); err != nil {
		t.Fatalf("verify: %v", err)
	}
	// And the tree hash must match the commit's tree.
	c, err := repo.CommitObject(head.Hash())
	if err != nil {
		t.Fatal(err)
	}
	if m.Tree != c.TreeHash.String() {
		t.Fatalf("tree %s != commit tree %s", m.Tree, c.TreeHash)
	}
}
