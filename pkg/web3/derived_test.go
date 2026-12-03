package web3

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/stpinkie/rhizome/pkg/rhizome/identity"
)

// testSeedMnemonic is the canonical BIP39 test mnemonic; its
// m/44'/60'/0'/0/0 Ethereum address is a widely-published vector.
const testSeedMnemonic = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about"

const testSeedAddr0 = "0x9858EfFD232B4033E47d90003D41EC34EcaEda94"

// seedFixture builds a <home>/{identity,web3} layout with a plaintext
// seed vault, mirroring what `rhizome network onboard` produces.
func seedFixture(t *testing.T) (home, walletDir string, seed []byte) {
	t.Helper()
	home = t.TempDir()
	walletDir = filepath.Join(home, "web3")
	seed, err := identity.SeedFromMnemonic(testSeedMnemonic)
	require.NoError(t, err)
	require.NoError(t, identity.SaveSeed(
		filepath.Join(home, "identity"), seed, "12D3testpeer", "none", nil))
	return home, walletDir, seed
}

func TestBIP32_KnownVector(t *testing.T) {
	seed, err := identity.SeedFromMnemonic(testSeedMnemonic)
	require.NoError(t, err)

	priv, err := deriveWalletKey(seed, 0)
	require.NoError(t, err)
	defer priv.Zero()
	require.Equal(t, testSeedAddr0, DeriveAddress(priv))

	// Deterministic + index-sensitive.
	again, err := deriveWalletKey(seed, 0)
	require.NoError(t, err)
	defer again.Zero()
	require.Equal(t, priv.Serialize(), again.Serialize())

	priv1, err := deriveWalletKey(seed, 1)
	require.NoError(t, err)
	defer priv1.Zero()
	require.NotEqual(t, testSeedAddr0, DeriveAddress(priv1))
}

func TestWalletDerived_GenerateStoresIndexOnly(t *testing.T) {
	_, walletDir, _ := seedFixture(t)
	s := OpenWalletStore(walletDir)

	e, err := s.Generate("first")
	require.NoError(t, err)
	require.Equal(t, testSeedAddr0, e.Address)

	e2, err := s.Generate("second")
	require.NoError(t, err)
	require.NotEqual(t, e.Address, e2.Address)

	// keys.json holds the index, never key material.
	data, err := os.ReadFile(filepath.Join(walletDir, walletFileName))
	require.NoError(t, err)
	require.NotContains(t, string(data), "ciphertext")
	var f walletFile
	require.NoError(t, json.Unmarshal(data, &f))
	require.Len(t, f.Keys, 2)
	require.NotNil(t, f.Keys[0].Index)
	require.Equal(t, uint32(0), *f.Keys[0].Index)
	require.Equal(t, uint32(1), *f.Keys[1].Index)
}

func TestWalletDerived_PrivateKeyRoundTrip(t *testing.T) {
	_, walletDir, seed := seedFixture(t)
	s := OpenWalletStore(walletDir)

	e, err := s.Generate("first")
	require.NoError(t, err)

	priv, err := s.PrivateKey(e.Address)
	require.NoError(t, err)
	defer priv.Zero()
	require.Equal(t, testSeedAddr0, DeriveAddress(priv))

	// Reveal returns the same key the seed derives — the whole point:
	// any same-mnemonic device can reproduce it.
	want, err := deriveWalletKey(seed, 0)
	require.NoError(t, err)
	defer want.Zero()
	require.Equal(t, want.Serialize(), priv.Serialize())
}

func TestWalletDerived_GenerateRequiresVault(t *testing.T) {
	s := OpenWalletStore(t.TempDir()) // no <parent>/identity sibling
	_, err := s.Generate("x")
	require.Error(t, err)
	require.Contains(t, err.Error(), "seed vault")
}

func TestWalletDerived_MixedWithImport(t *testing.T) {
	useScryptWallet(t)
	_, walletDir, _ := seedFixture(t)
	s := OpenWalletStore(walletDir)

	d, err := s.Generate("derived")
	require.NoError(t, err)
	imp, err := s.Import(testKeyOne, "imported")
	require.NoError(t, err)

	// Both kinds resolve: derived via seed, imported via master key.
	pd, err := s.PrivateKey(d.Address)
	require.NoError(t, err)
	pd.Zero()
	pi, err := s.PrivateKey(imp.Address)
	require.NoError(t, err)
	defer pi.Zero()
	require.Equal(t, testKeyOneAddr, DeriveAddress(pi))

	// Import initialized the master key on the mixed file.
	f, err := s.readFile()
	require.NoError(t, err)
	require.Equal(t, "scrypt", f.KeySource)
}

func TestWalletDerived_RemovedIndexReused(t *testing.T) {
	_, walletDir, _ := seedFixture(t)
	s := OpenWalletStore(walletDir)

	e0, err := s.Generate("a")
	require.NoError(t, err)
	_, err = s.Generate("b")
	require.NoError(t, err)
	require.NoError(t, s.Remove(e0.Address))

	// next index = max(remaining)+1 = 1, not reuse of 0's address.
	e, err := s.Generate("c")
	require.NoError(t, err)
	require.NotEqual(t, e0.Address, e.Address)
}

func TestWalletDerived_UnregisteredAddressSigns(t *testing.T) {
	// The lease-holder case: address was never Generate()d locally, but
	// the seed derives it — PrivateKey must find it by index scan.
	_, walletDir, _ := seedFixture(t)
	s := OpenWalletStore(walletDir)

	// Never call Generate — the store is empty.
	priv, err := s.PrivateKey(testSeedAddr0)
	require.NoError(t, err)
	defer priv.Zero()
	require.Equal(t, testSeedAddr0, DeriveAddress(priv))

	// An address outside the derived space still fails cleanly.
	_, err = s.PrivateKey(testKeyOneAddr)
	require.Error(t, err)
}

func TestDeriveWalletKey_RejectsBadSeed(t *testing.T) {
	_, err := deriveWalletKey([]byte("short"), 0)
	require.Error(t, err)
}

func TestSeedSourceInjection(t *testing.T) {
	dir := t.TempDir()
	seed, err := identity.SeedFromMnemonic(testSeedMnemonic)
	require.NoError(t, err)

	s := OpenWalletStore(dir)
	s.SetSeedSource(func() ([]byte, error) { return seed, nil })

	e, err := s.Generate("injected")
	require.NoError(t, err)
	require.Equal(t, testSeedAddr0, e.Address)

	// PrivateKey resolves through the same injected source.
	priv, err := s.PrivateKey(e.Address)
	require.NoError(t, err)
	priv.Zero()
}
