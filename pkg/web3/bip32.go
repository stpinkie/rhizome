package web3

import (
	"crypto/hmac"
	"crypto/sha512"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
)

// BIP32 secp256k1 child-key derivation over the BIP39 seed — the primitive
// behind seed-derived wallet keys (docs/design/lease-resume.md §9). Only
// private derivation is implemented: public CKD would need the chain code
// exposed, and nothing here watches-only.
//
// Wallet path convention: m/44'/60'/0'/0/<index> — BIP44 Ethereum account 0,
// external chain, address index. The same mnemonic on any device therefore
// yields the same wallet, which is what lets the signing lease-holder
// execute forwarded requests with keys it never received over the wire.

// bip32Order is the secp256k1 group order n.
var bip32Order, _ = new(big.Int).SetString(
	"FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFEBAAEDCE6AF48A03BBFD25E8CD0364141", 16)

// bip32Hardened is the BIP32 hardened-child offset (index | 0x80000000).
const bip32Hardened = 0x80000000

// bip32Node is one step of a BIP32 derivation: private key + chain code.
type bip32Node struct {
	priv  *secp256k1.PrivateKey
	chain []byte // 32-byte chain code
}

// bip32Master derives the master node from the 64-byte BIP39 seed:
// I = HMAC-SHA512(key="Bitcoin seed", data=seed); k=IL, c=IR.
func bip32Master(seed []byte) (*bip32Node, error) {
	i := hmacSHA512([]byte("Bitcoin seed"), seed)
	priv := secp256k1.PrivKeyFromBytes(i[:32])
	return &bip32Node{priv: priv, chain: i[32:]}, nil
}

// ckd derives one child. Hardened indices (>= bip32Hardened) serialize as
// 0x00||priv||index; normal indices as serP(pubkey)||index — per BIP32.
func (n *bip32Node) ckd(index uint32) (*bip32Node, error) {
	var data []byte
	if index&bip32Hardened != 0 {
		data = make([]byte, 0, 37)
		data = append(data, 0x00)
		data = append(data, n.priv.Serialize()...)
		data = binary.BigEndian.AppendUint32(data, index)
	} else {
		data = make([]byte, 0, 37)
		data = append(data, n.priv.PubKey().SerializeCompressed()...)
		data = binary.BigEndian.AppendUint32(data, index)
	}
	i := hmacSHA512(n.chain, data)

	il := new(big.Int).SetBytes(i[:32])
	kn := new(big.Int).SetBytes(n.priv.Serialize())
	child := new(big.Int).Add(il, kn)
	child.Mod(child, bip32Order)
	if child.Sign() == 0 {
		return nil, errors.New("bip32: derived invalid child key")
	}
	raw := child.Bytes()
	padded := make([]byte, 32)
	copy(padded[32-len(raw):], raw)
	return &bip32Node{
		priv:  secp256k1.PrivKeyFromBytes(padded),
		chain: i[32:],
	}, nil
}

// deriveWalletKey returns the secp256k1 private key at
// m/44'/60'/0'/0/index for the BIP39 seed. Callers Zero() the result.
func deriveWalletKey(seed []byte, index uint32) (*secp256k1.PrivateKey, error) {
	if len(seed) != 64 {
		return nil, fmt.Errorf("bip32: seed must be 64 bytes, got %d", len(seed))
	}
	node, err := bip32Master(seed)
	if err != nil {
		return nil, err
	}
	// m/44'/60'/0'/0/<index> — first three levels hardened, last two normal.
	for _, step := range []uint32{
		44 | bip32Hardened,
		60 | bip32Hardened,
		0 | bip32Hardened,
		0,
		index,
	} {
		node, err = node.ckd(step)
		if err != nil {
			return nil, fmt.Errorf("bip32: derive step %d: %w", step, err)
		}
	}
	return node.priv, nil
}

func hmacSHA512(key, data []byte) []byte {
	h := hmac.New(sha512.New, key)
	h.Write(data)
	return h.Sum(nil)
}
