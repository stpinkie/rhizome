package lease

import (
	"crypto/ed25519"
	"crypto/sha256"
	"fmt"
	"io"

	"golang.org/x/crypto/hkdf"
)

// DeriveKey derives the node's lease signing keypair (design §9).
//
// HKDF-SHA256 over the node's SLIP-0010 private key with info
// "rhizome-lease-key" produces a 32-byte ed25519 seed. Using the per-node
// private key (rather than the BIP39 seed) as HKDF input gives each node
// index its own lease key — nodes sharing a mnemonic cannot sign as each
// other — while remaining deterministic across restarts and domain-separated
// from the identity and network keys.
func DeriveKey(nodePriv ed25519.PrivateKey) (ed25519.PrivateKey, ed25519.PublicKey, error) {
	if len(nodePriv) != ed25519.PrivateKeySize {
		return nil, nil, fmt.Errorf("lease: node private key must be %d bytes", ed25519.PrivateKeySize)
	}
	r := hkdf.New(sha256.New, nodePriv.Seed(), nil, []byte(LeaseKeyInfo))
	seed := make([]byte, ed25519.SeedSize)
	if _, err := io.ReadFull(r, seed); err != nil {
		return nil, nil, fmt.Errorf("lease: derive key: %w", err)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		return nil, nil, fmt.Errorf("lease: unexpected public key type %T", priv.Public())
	}
	return priv, pub, nil
}

// NOTE: lease pubkeys cannot be derived from identity pubkeys (HKDF is
// one-way). Peers learn each other's lease pubkey via lease gossip — the
// wire layer carries it alongside LeaseRecord/LeaseState; this package only
// needs (pubkey, record) pairs for verification.
