package identity

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

const testMnemonic = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about"

func TestSeedFromMnemonic(t *testing.T) {
	seed, err := SeedFromMnemonic(testMnemonic)
	require.NoError(t, err)
	require.Len(t, seed, seedSize)

	// Same mnemonic → same seed; different index is irrelevant at seed level.
	again, err := SeedFromMnemonic("  " + testMnemonic + "  ")
	require.NoError(t, err)
	require.Equal(t, seed, again)

	_, err = SeedFromMnemonic("not a mnemonic")
	require.Error(t, err)
}

func TestSaveAndLoadSeedPlaintext(t *testing.T) {
	seed, err := SeedFromMnemonic(testMnemonic)
	require.NoError(t, err)

	dir := t.TempDir()
	require.NoError(t, SaveSeed(dir, seed, "12D3peer", "none", nil))

	loaded, err := LoadSeed(dir, nil)
	require.NoError(t, err)
	require.Equal(t, seed, loaded)
}

func TestSaveAndLoadSeedScrypt(t *testing.T) {
	seed, err := SeedFromMnemonic(testMnemonic)
	require.NoError(t, err)

	dir := t.TempDir()
	passphrase := "vault-passphrase"
	provider := &ScryptProvider{Passphrase: passphrase}

	require.NoError(t, SaveSeed(dir, seed, "12D3peer", "scrypt", provider))

	// No provider → encrypted error.
	_, err = LoadSeed(dir, nil)
	require.ErrorIs(t, err, ErrSeedEncrypted)

	// Wrong passphrase → decrypt failure.
	_, err = LoadSeed(dir, &ScryptProvider{Passphrase: "wrong"})
	require.Error(t, err)

	loaded, err := LoadSeed(dir, provider)
	require.NoError(t, err)
	require.Equal(t, seed, loaded)
}

func TestSeedVaultIndependentOfNodeIdentity(t *testing.T) {
	// The vault carries its own peer id + salt: it must load without
	// node.json being present or decrypted.
	seed, err := SeedFromMnemonic(testMnemonic)
	require.NoError(t, err)

	dir := t.TempDir()
	provider := &ScryptProvider{Passphrase: "pw"}
	require.NoError(t, SaveSeed(dir, seed, "peer-x", "scrypt", provider))

	loaded, err := LoadSeed(dir, provider)
	require.NoError(t, err)
	require.Equal(t, seed, loaded)

	// Record sanity: self-contained fields present.
	data, err := os.ReadFile(filepath.Join(dir, SeedFileName))
	require.NoError(t, err)
	require.Contains(t, string(data), `"peer_id": "peer-x"`)
	require.Contains(t, string(data), `"key_source": "scrypt"`)
	require.Contains(t, string(data), `"encrypted": true`)
}

func TestLoadSeedMissing(t *testing.T) {
	_, err := LoadSeed(t.TempDir(), nil)
	require.ErrorIs(t, err, ErrNoSeedVault)
}

func TestSaveSeedRejectsBadSize(t *testing.T) {
	require.Error(t, SaveSeed(t.TempDir(), []byte("short"), "p", "none", nil))
}

func TestSeedRecordImplementsKeyContext(t *testing.T) {
	rec := &SeedRecord{PeerID: "p1", Salt: "c2FsdA=="}
	require.Equal(t, "p1", rec.KeyPeerID())
	require.Equal(t, "c2FsdA==", rec.KeySalt())
}
