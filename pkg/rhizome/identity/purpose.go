// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package identity

import (
	"crypto/ed25519"
	"fmt"

	"github.com/anyproto/go-slip10"
	"github.com/cosmos/go-bip39"
	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/peer"
)

// Domain-separated multi-path derivation (A1 identity, ALIGNMENT §A1):
// the node identity keeps its stable path m/44'/coin'/0'/index' — this
// file derives *purpose* keys under sibling account components so session
// keys, commit-manifest keys, and channel keys can never collide with the
// node key or each other.
//
//	Node identity:  m/44'/coin'/0'/index'
//	Purpose p:      m/44'/coin'/p'/index'        (p >= 1, hardened)
//
// All components are hardened (required for Ed25519/SLIP-0010). A purpose
// key is a full Ed25519 identity — it can sign and verify, but has no
// networkKey (that stays seed-level, shared).

// Purpose indexes for the derivation path's account component.
// 0 is reserved for the node identity itself.
const (
	PurposeSession uint32 = 1 // session-home event signing
	PurposeCommit  uint32 = 2 // workspace commit manifests
	PurposeChannel uint32 = 3 // channel-scoped identities
)

// PurposeKeyPathTemplate is the SLIP-0010 path for a purpose key:
// m/44'/coin'/purpose'/nodeIndex'. Parameters: coin type, purpose, index.
const PurposeKeyPathTemplate = "m/44'/%d'/%d'/%d'"

// ErrUnknownPurpose rejects purpose index 0 (the node account) — callers
// must use FromMnemonic for node identity.
var ErrUnknownPurpose = fmt.Errorf("purpose index 0 is the node account; use FromMnemonic")

// DerivePurpose derives an Ed25519 keypair for (nodeIndex, purpose)
// from a BIP39 mnemonic. Returns the raw keys and peer id — no
// networkKey (purpose keys sign; they don't encrypt network secrets).
func DerivePurpose(mnemonic string, nodeIndex, purpose uint32) (*Derived, error) {
	if purpose == 0 {
		return nil, ErrUnknownPurpose
	}
	if !bip39.IsMnemonicValid(mnemonic) {
		return nil, fmt.Errorf("invalid BIP39 mnemonic")
	}
	seed, err := bip39.NewSeedWithErrorChecking(mnemonic, "")
	if err != nil {
		return nil, fmt.Errorf("mnemonic to seed: %w", err)
	}
	path := fmt.Sprintf(PurposeKeyPathTemplate, DefaultCoinType, purpose, nodeIndex)
	node, err := slip10.DeriveForPath(path, seed)
	if err != nil {
		return nil, fmt.Errorf("derive SLIP-0010 path %s: %w", path, err)
	}
	pub, priv := node.Keypair()
	libp2pPriv, err := crypto.UnmarshalEd25519PrivateKey(priv)
	if err != nil {
		return nil, fmt.Errorf("unmarshal ed25519 private key: %w", err)
	}
	libp2pPub := libp2pPriv.GetPublic()
	pid, err := peer.IDFromPublicKey(libp2pPub)
	if err != nil {
		return nil, fmt.Errorf("derive peer id: %w", err)
	}
	return &Derived{
		NodeIndex:     nodeIndex,
		PrivateKey:    priv,
		PublicKey:     pub,
		Libp2pPrivKey: libp2pPriv,
		Libp2pPubKey:  libp2pPub,
		PeerID:        pid.String(),
	}, nil
}

// PurposePublicKey derives only the public half — for verifying purpose
// signatures without holding the seed (e.g., a peer checking a commit
// manifest signed under PurposeCommit).
func PurposePublicKey(mnemonic string, nodeIndex, purpose uint32) (ed25519.PublicKey, error) {
	d, err := DerivePurpose(mnemonic, nodeIndex, purpose)
	if err != nil {
		return nil, err
	}
	return d.PublicKey, nil
}
