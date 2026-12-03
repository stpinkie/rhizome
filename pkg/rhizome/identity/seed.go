package identity

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/cosmos/go-bip39"
)

// SeedFileName is the on-disk name of the seed vault record inside the
// identity directory.
const SeedFileName = "seed.json"

// seedSize is the BIP39 seed length in bytes (PBKDF2-HMAC-SHA512, 64 bytes).
const seedSize = 64

// ErrSeedEncrypted is returned by LoadSeed when seed.json is encrypted and
// no KeyProvider was supplied.
var ErrSeedEncrypted = errors.New(
	"seed vault is encrypted; provide a key provider or set RHIZOME_IDENTITY_PASSPHRASE",
)

// ErrNoSeedVault is returned by LoadSeed when no seed.json exists — homes
// onboarded before the vault was introduced.
var ErrNoSeedVault = errors.New("no seed vault found; re-run rhizome network onboard")

// PassphraseEnv is the environment variable carrying the identity
// passphrase for scrypt-protected records (node.json and seed.json).
//
//nolint:gosec // G101: environment variable name, not a credential.
const PassphraseEnv = "RHIZOME_IDENTITY_PASSPHRASE"

// SeedRecord is the on-disk representation of the seed vault. It carries
// its own peer id and salt so it is self-contained for KeyProvider lookups
// — the vault does not depend on node.json being loaded first.
//
// The vault stores the raw 64-byte BIP39 seed (empty mnemonic passphrase,
// matching FromMnemonic), never the mnemonic itself. From it every derived
// secret is reproducible: node keys (SLIP-0010), network key (HKDF), and
// wallet keys (BIP32 secp256k1 — see pkg/web3).
type SeedRecord struct {
	Version int `json:"version"` // currently 1

	// PeerID scopes the keyring account for this vault's wrapping key.
	PeerID string `json:"peer_id"`

	KeySource string `json:"key_source"` // "keyring", "scrypt", or "none"
	Encrypted bool   `json:"encrypted"`

	// Plaintext path (Encrypted=false): Seed holds base64 seed bytes.
	Seed string `json:"seed,omitempty"`

	// Encrypted path: Salt/Nonce/Ciphertext/Cipher mirror NodeIdentity.
	Salt       string `json:"salt,omitempty"`       // base64, scrypt records
	Nonce      string `json:"nonce,omitempty"`      // base64
	Ciphertext string `json:"ciphertext,omitempty"` // base64 nonce||ct
	Cipher     string `json:"cipher,omitempty"`     // "" legacy AES-256-GCM
}

// KeyPeerID and KeySalt implement KeyContext.
func (s *SeedRecord) KeyPeerID() string { return s.PeerID }
func (s *SeedRecord) KeySalt() string   { return s.Salt }

// SeedFromMnemonic returns the 64-byte BIP39 seed for a mnemonic using the
// empty passphrase — the same derivation FromMnemonic applies.
func SeedFromMnemonic(mnemonic string) ([]byte, error) {
	mnemonic = strings.TrimSpace(mnemonic)
	if !bip39.IsMnemonicValid(mnemonic) {
		return nil, fmt.Errorf("invalid BIP39 mnemonic")
	}
	seed, err := bip39.NewSeedWithErrorChecking(mnemonic, "")
	if err != nil {
		return nil, fmt.Errorf("mnemonic to seed: %w", err)
	}
	if len(seed) != seedSize {
		return nil, fmt.Errorf("unexpected seed size %d", len(seed))
	}
	return seed, nil
}

// SaveSeed writes the seed vault to identityDir/seed.json. keySource is
// "none" (plaintext, consistent with an unencrypted node.json), "keyring",
// or "scrypt"; provider supplies the wrapping key for the encrypted paths
// and may be nil for "none".
//
// For "keyring" the provider must be able to return the node's existing
// keyring key — save the node identity first so the key exists.
func SaveSeed(identityDir string, seed []byte, peerID, keySource string, provider KeyProvider) error {
	if len(seed) != seedSize {
		return fmt.Errorf("seed must be %d bytes, got %d", seedSize, len(seed))
	}
	if err := os.MkdirAll(identityDir, 0o700); err != nil {
		return fmt.Errorf("create identity directory: %w", err)
	}

	rec := SeedRecord{
		Version:   1,
		PeerID:    peerID,
		KeySource: keySource,
	}

	switch keySource {
	case "", "none":
		rec.KeySource = "none"
		rec.Seed = base64.StdEncoding.EncodeToString(seed)
	case "keyring", "scrypt":
		rec.Encrypted = true
		rec.Cipher = cipherXChaCha20Poly1305
		if keySource == "scrypt" {
			salt := make([]byte, 32)
			if _, err := io.ReadFull(rand.Reader, salt); err != nil {
				return fmt.Errorf("read salt: %w", err)
			}
			rec.Salt = base64.StdEncoding.EncodeToString(salt)
		}
		if provider == nil {
			return fmt.Errorf("key provider required for %s seed vault", keySource)
		}
		key, err := provider.Key(&rec)
		if err != nil {
			return fmt.Errorf("obtain seed vault key: %w", err)
		}
		if len(key) != keyLen {
			return fmt.Errorf("seed vault key must be %d bytes, got %d", keyLen, len(key))
		}
		nonce, ciphertext, err := encrypt(seed, key)
		if err != nil {
			return fmt.Errorf("encrypt seed: %w", err)
		}
		rec.Nonce = base64.StdEncoding.EncodeToString(nonce)
		rec.Ciphertext = base64.StdEncoding.EncodeToString(ciphertext)
	default:
		return fmt.Errorf("unknown seed vault key source %q", keySource)
	}

	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal seed vault: %w", err)
	}
	path := filepath.Join(identityDir, SeedFileName)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("write seed vault: %w", err)
	}
	return nil
}

// readSeedRecord loads the raw seed.json record without decrypting.
func readSeedRecord(identityDir string) (*SeedRecord, error) {
	path := filepath.Join(identityDir, SeedFileName)
	//nolint:gosec // G304: identityDir is the configured RHIZOME_HOME.
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNoSeedVault
		}
		return nil, fmt.Errorf("read seed vault: %w", err)
	}
	var rec SeedRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, fmt.Errorf("unmarshal seed vault: %w", err)
	}
	if rec.Version != 1 {
		return nil, fmt.Errorf("unsupported seed vault version %d", rec.Version)
	}
	return &rec, nil
}

// LoadSeedAuto resolves the seed vault with the standard provider order —
// plaintext records load directly; encrypted records try the OS keyring
// first, then RHIZOME_IDENTITY_PASSPHRASE scrypt. This mirrors the daemon's
// node-identity load order so library callers need no provider plumbing.
func LoadSeedAuto(identityDir string) ([]byte, error) {
	rec, err := readSeedRecord(identityDir)
	if err != nil {
		return nil, err
	}
	if !rec.Encrypted {
		return LoadSeed(identityDir, nil)
	}
	if seed, err := LoadSeed(identityDir, &KeyringProvider{}); err == nil {
		return seed, nil
	}
	passphrase := os.Getenv(PassphraseEnv)
	if passphrase == "" {
		return nil, ErrSeedEncrypted
	}
	return LoadSeed(identityDir, &ScryptProvider{Passphrase: passphrase})
}

// LoadSeed reads and decrypts the seed vault. provider is required when the
// record is encrypted; pass nil for plaintext ("none") records.
func LoadSeed(identityDir string, provider KeyProvider) ([]byte, error) {
	rec, err := readSeedRecord(identityDir)
	if err != nil {
		return nil, err
	}

	if !rec.Encrypted {
		seed, err := base64.StdEncoding.DecodeString(rec.Seed)
		if err != nil {
			return nil, fmt.Errorf("decode seed: %w", err)
		}
		if len(seed) != seedSize {
			return nil, fmt.Errorf("seed vault has %d bytes, want %d", len(seed), seedSize)
		}
		return seed, nil
	}

	if provider == nil {
		return nil, ErrSeedEncrypted
	}
	key, err := provider.Key(rec)
	if err != nil {
		return nil, fmt.Errorf("obtain seed vault key: %w", err)
	}
	ciphertext, err := base64.StdEncoding.DecodeString(rec.Ciphertext)
	if err != nil {
		return nil, fmt.Errorf("decode seed ciphertext: %w", err)
	}
	seed, err := decrypt(ciphertext, key, rec.Cipher)
	if err != nil {
		return nil, fmt.Errorf("decrypt seed: %w", err)
	}
	if len(seed) != seedSize {
		return nil, fmt.Errorf("decrypted seed has %d bytes, want %d", len(seed), seedSize)
	}
	return seed, nil
}
