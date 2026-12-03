// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package identity

import (
	"bytes"
	"testing"
)

func TestDerivePurpose_DistinctAndStable(t *testing.T) {
	node, _, err := FromMnemonic(testMnemonic, 0)
	if err != nil {
		t.Fatal(err)
	}
	s1, err := DerivePurpose(testMnemonic, 0, PurposeSession)
	if err != nil {
		t.Fatal(err)
	}
	c1, err := DerivePurpose(testMnemonic, 0, PurposeCommit)
	if err != nil {
		t.Fatal(err)
	}
	// Purpose keys must differ from the node key and from each other.
	if bytes.Equal(s1.PublicKey, node.PublicKey) ||
		bytes.Equal(c1.PublicKey, node.PublicKey) ||
		bytes.Equal(s1.PublicKey, c1.PublicKey) {
		t.Fatal("purpose keys collide with node or each other")
	}
	if s1.PeerID == node.PeerID || c1.PeerID == node.PeerID {
		t.Fatal("purpose peer ids collide with node")
	}
	// Deterministic: same inputs → same key.
	s2, err := DerivePurpose(testMnemonic, 0, PurposeSession)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(s1.PublicKey, s2.PublicKey) {
		t.Fatal("purpose derivation not deterministic")
	}
	// Different node index → different key.
	s3, err := DerivePurpose(testMnemonic, 1, PurposeSession)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(s1.PublicKey, s3.PublicKey) {
		t.Fatal("node index ignored in purpose derivation")
	}
}

func TestDerivePurpose_RejectsZero(t *testing.T) {
	if _, err := DerivePurpose(testMnemonic, 0, 0); err == nil {
		t.Fatal("purpose 0 should be rejected")
	}
}

func TestPurposePublicKey_MatchesPrivate(t *testing.T) {
	pub, err := PurposePublicKey(testMnemonic, 0, PurposeCommit)
	if err != nil {
		t.Fatal(err)
	}
	d, err := DerivePurpose(testMnemonic, 0, PurposeCommit)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(pub, d.PublicKey) {
		t.Fatal("public-only derivation disagrees with full derivation")
	}
}
