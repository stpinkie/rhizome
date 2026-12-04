package attest

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	return pub, priv
}

func sampleAttestation(t *testing.T, priv ed25519.PrivateKey) *Attestation {
	t.Helper()
	a := &Attestation{
		Kind:    KindEndorsement,
		Subject: "sha256:0123456789abcdef0123456789abcdef",
		Payload: MarshalPayload(map[string]any{"score": 5, "tasks": 3, "note": "solid"}),
	}
	require.NoError(t, a.Sign("12D3KooWpeer", priv))
	return a
}

func TestSignVerifyRoundTrip(t *testing.T) {
	pub, priv := testKey(t)
	a := sampleAttestation(t, priv)

	assert.True(t, a.ID != "")
	assert.True(t, a.IssuerPeer == "12D3KooWpeer")
	assert.False(t, a.IssuedAt.IsZero())
	assert.NoError(t, a.Verify(pub))

	// Payload survives the round trip.
	assert.Equal(t, 5, a.PayloadInt("score"))
	assert.Equal(t, "solid", a.PayloadField("note"))
}

func TestVerifyRejectsTampering(t *testing.T) {
	pub, priv := testKey(t)
	otherPub, _ := testKey(t)
	a := sampleAttestation(t, priv)

	// Wrong issuer key.
	assert.Error(t, a.Verify(otherPub))

	// Tampered subject invalidates both signature and id.
	b := *a
	b.Subject = "sha256:ffffffffffffffffffffffffffffffff"
	assert.Error(t, b.Verify(pub))

	// Tampered id.
	c := *a
	c.ID = "sha256:00000000000000000000000000000000"
	assert.Error(t, c.Verify(pub))
}

func TestSignValidation(t *testing.T) {
	_, priv := testKey(t)

	bad := &Attestation{Kind: "bogus", Subject: "sha256:abc"}
	assert.Error(t, bad.Sign("p", priv))

	badSubject := &Attestation{Kind: KindReview, Subject: "not-a-fingerprint"}
	assert.Error(t, badSubject.Sign("p", priv))
}

func TestStoreAppendListBound(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir, 3)
	_, priv := testKey(t)

	for i := 0; i < 5; i++ {
		a := sampleAttestation(t, priv)
		a.Payload = MarshalPayload(map[string]any{"i": i})
		require.NoError(t, a.Sign("12D3KooWpeer", priv))
		require.NoError(t, store.Append(a))
	}

	all, err := store.All()
	require.NoError(t, err)
	assert.Len(t, all, 3, "bound evicts oldest")

	// Dedup on id.
	first := all[0]
	require.NoError(t, store.Append(&first))
	all, err = store.All()
	require.NoError(t, err)
	assert.Len(t, all, 3)

	// List filters.
	list, err := store.List("", KindEndorsement)
	require.NoError(t, err)
	assert.Len(t, list, 3)
	list, err = store.List("sha256:nomatch", "")
	require.NoError(t, err)
	assert.Empty(t, list)

	// Get by id.
	got, err := store.Get(all[0].ID)
	require.NoError(t, err)
	assert.Equal(t, all[0].ID, got.ID)
}

func TestStoreEvictsExpiredFirst(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir, 2)
	_, priv := testKey(t)

	old := sampleAttestation(t, priv)
	old.ExpiresAt = time.Now().Add(-time.Hour)
	require.NoError(t, old.Sign("p", priv))
	require.NoError(t, store.Append(old))

	live1 := sampleAttestation(t, priv)
	require.NoError(t, live1.Sign("p", priv))
	require.NoError(t, store.Append(live1))
	live2 := sampleAttestation(t, priv)
	require.NoError(t, live2.Sign("p", priv))
	require.NoError(t, store.Append(live2))

	all, err := store.All()
	require.NoError(t, err)
	require.Len(t, all, 2)
	for _, a := range all {
		assert.NotEqual(t, old.ID, a.ID, "expired receipt evicted first")
	}
}

func TestStorePersistsAcrossOpen(t *testing.T) {
	dir := t.TempDir()
	_, priv := testKey(t)

	s1 := NewStore(dir, 0)
	a := sampleAttestation(t, priv)
	require.NoError(t, s1.Append(a))

	s2 := NewStore(dir, 0)
	all, err := s2.All()
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, a.ID, all[0].ID)

	// Payload round-trips as JSON.
	var m map[string]any
	require.NoError(t, json.Unmarshal(all[0].Payload, &m))
	assert.Equal(t, "solid", m["note"])
}
