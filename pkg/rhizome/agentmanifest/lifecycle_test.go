package agentmanifest

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestManifestClaimsSignedRoundTrip(t *testing.T) {
	id := testIdentity(t, 10)
	m := Manifest{
		AgentID: "main",
		Claims: map[string]string{
			"sandbox":   "sandbox-exec",
			"evolution": "observe",
			"custom":    "pass-through",
		},
	}
	require.NoError(t, m.Sign(id.PeerID, id.PrivateKey))
	require.NoError(t, m.Verify(id.PublicKey))

	// Claims are covered by the signature: tampering must break it.
	m.Claims["sandbox"] = "none"
	assert.Error(t, m.Verify(id.PublicKey))
}

func TestManifestLifecycleFieldsSigned(t *testing.T) {
	id := testIdentity(t, 10)
	exp := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	m := Manifest{
		AgentID:    "main",
		Revision:   3,
		ExpiresAt:  &exp,
		Supersedes: "sha256:deadbeef",
	}
	require.NoError(t, m.Sign(id.PeerID, id.PrivateKey))
	require.NoError(t, m.Verify(id.PublicKey))

	m.Revision = 4
	assert.Error(t, m.Verify(id.PublicKey))
	m.Revision = 3
	past := time.Now().Add(-time.Hour)
	m.ExpiresAt = &past
	assert.Error(t, m.Verify(id.PublicKey), "expires_at is signed")
}

func TestContentFingerprint(t *testing.T) {
	id := testIdentity(t, 10)
	base := Manifest{AgentID: "main", Name: "Main", Claims: map[string]string{"a": "1"}}
	require.NoError(t, base.Sign(id.PeerID, id.PrivateKey))
	fp := base.ContentFingerprint()
	assert.Contains(t, fp, "sha256:")

	// Envelope fields do not affect the content fingerprint; PeerID is
	// issuer identity and is covered.
	same := Manifest{
		AgentID: "main", Name: "Main", Claims: map[string]string{"a": "1"},
		PeerID: base.PeerID, Revision: 9, Supersedes: "sha256:x",
	}
	assert.Equal(t, fp, same.ContentFingerprint())

	// Content changes do.
	changed := Manifest{AgentID: "main", Name: "Other", Claims: map[string]string{"a": "1"}}
	assert.NotEqual(t, fp, changed.ContentFingerprint())
}

func TestRevisionStoreLifecycle(t *testing.T) {
	dir := t.TempDir()
	store := NewRevisionStore(filepath.Join(dir, "revisions.json"))

	// First issue: revision 1, no supersedes.
	d1 := store.Decide("main", "sha256:aaa")
	assert.Equal(t, uint64(1), d1.Revision)
	assert.Empty(t, d1.Supersedes)
	store.Commit("main", d1, "sha256:m1")
	assert.Equal(t, uint64(1), store.Current("main"))

	// Unchanged content reuses the revision.
	d2 := store.Decide("main", "sha256:aaa")
	assert.Equal(t, uint64(1), d2.Revision)
	assert.Empty(t, d2.Supersedes)
	store.Commit("main", d2, "sha256:m2")

	// Changed content advances and supersedes the last manifest.
	d3 := store.Decide("main", "sha256:bbb")
	assert.Equal(t, uint64(2), d3.Revision)
	assert.Equal(t, "sha256:m2", d3.Supersedes)
	store.Commit("main", d3, "sha256:m3")

	// State survives a reload.
	reloaded := NewRevisionStore(filepath.Join(dir, "revisions.json"))
	assert.Equal(t, uint64(2), reloaded.Current("main"))
	d4 := reloaded.Decide("main", "sha256:bbb")
	assert.Equal(t, uint64(2), d4.Revision)
	d5 := reloaded.Decide("main", "sha256:ccc")
	assert.Equal(t, uint64(3), d5.Revision)
	assert.Equal(t, "sha256:m3", d5.Supersedes)
}

func TestRevocationSignVerifySaveLoad(t *testing.T) {
	id := testIdentity(t, 10)
	dir := t.TempDir()

	r := Revocation{AgentID: "main", Revision: 3}
	require.NoError(t, r.Sign(id.PeerID, id.PrivateKey))
	assert.Equal(t, id.PeerID, r.PeerID)
	assert.False(t, r.RevokedAt.IsZero())
	require.NoError(t, r.Verify(id.PublicKey))

	require.NoError(t, r.SaveTo(dir))
	loaded := LoadRevocations(dir)
	require.Len(t, loaded, 1)
	assert.Equal(t, "main", loaded[0].AgentID)
	assert.Equal(t, uint64(3), loaded[0].Revision)
	require.NoError(t, loaded[0].Verify(id.PublicKey))

	// Tampering breaks verification.
	loaded[0].Revision = 4
	assert.Error(t, loaded[0].Verify(id.PublicKey))
}

func TestLoadAllSkipsDeadManifests(t *testing.T) {
	id := testIdentity(t, 10)
	dir := t.TempDir()

	live := Manifest{AgentID: "live", Revision: 1}
	require.NoError(t, live.Sign(id.PeerID, id.PrivateKey))
	require.NoError(t, live.SaveTo(dir))

	expired := Manifest{AgentID: "expired"}
	past := time.Now().Add(-time.Hour)
	expired.ExpiresAt = &past
	require.NoError(t, expired.Sign(id.PeerID, id.PrivateKey))
	require.NoError(t, expired.SaveTo(dir))

	// A manifest at or below its tombstone's revision is dead.
	dead := Manifest{AgentID: "dead", Revision: 2}
	require.NoError(t, dead.Sign(id.PeerID, id.PrivateKey))
	require.NoError(t, dead.SaveTo(dir))
	deadTomb := Revocation{AgentID: "dead", Revision: 3}
	require.NoError(t, deadTomb.Sign(id.PeerID, id.PrivateKey))
	require.NoError(t, deadTomb.SaveTo(dir))

	// A higher-revision manifest survives its tombstone.
	superseded := Manifest{AgentID: "revoked", Revision: 5}
	require.NoError(t, superseded.Sign(id.PeerID, id.PrivateKey))
	require.NoError(t, superseded.SaveTo(dir))

	loaded := LoadAll(dir)
	ids := make([]string, 0, len(loaded))
	for _, m := range loaded {
		ids = append(ids, m.AgentID)
	}
	// Tombstones must not surface as manifests; dead ones must drop.
	assert.ElementsMatch(t, []string{"live", "revoked"}, ids)
	for _, m := range loaded {
		if m.AgentID == "revoked" {
			assert.Equal(t, uint64(5), m.Revision, "higher revision supersedes tombstone")
		}
	}
}

func TestLoadAllEmptyAndMissingDir(t *testing.T) {
	assert.Empty(t, LoadAll(t.TempDir()))
	assert.Empty(t, LoadAll(filepath.Join(t.TempDir(), "nonexistent")))
	assert.Empty(t, LoadRevocations(filepath.Join(t.TempDir(), "nonexistent")))
}
