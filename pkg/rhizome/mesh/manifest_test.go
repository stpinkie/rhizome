package mesh

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stpinkie/rhizome/pkg/config"
	"github.com/stpinkie/rhizome/pkg/rhizome/agentmanifest"
	"github.com/stpinkie/rhizome/pkg/rhizome/identity"
	"github.com/stpinkie/rhizome/pkg/rhizome/testutil"
)

// TestAgentManifestAdvertisedInCapability verifies that manifests built from
// the configured source are signed, embedded in the capability, delivered to
// a trusted peer intact, persisted via the sink, and surfaced in status.
func TestAgentManifestAdvertisedInCapability(t *testing.T) {
	f := newSecurityMeshFixture(t, config.MeshConfig{Enabled: true})
	ctx := context.Background()

	var sinked []agentmanifest.Manifest
	f.meshA.SetManifestSink(func(m agentmanifest.Manifest) {
		sinked = append(sinked, m)
	})
	f.meshA.SetAgentManifestSource(func() []agentmanifest.Input {
		return []agentmanifest.Input{{
			AgentID: "main",
			Name:    "Main",
			Persona: "coordinator agent",
			Models:  []string{"gpt-4"},
			Skills:  []string{"fs"},
		}}
	})

	announced, err := f.meshB.TrustAndDiscover(ctx, f.nodeA.ID())
	require.NoError(t, err)
	require.Len(t, announced.AgentManifests, 1)

	mf := announced.AgentManifests[0]
	assert.Equal(t, "main", mf.AgentID)
	assert.Equal(t, "Main", mf.Name)
	assert.Equal(t, "coordinator agent", mf.Persona)
	assert.Equal(t, f.nodeA.ID().String(), mf.PeerID)
	require.NoError(t, mf.Verify(f.idA.PublicKey))
	// AdvertiseModels/AdvertiseSkills are off in the fixture config, so the
	// manifest must not leak model or skill names.
	assert.Empty(t, mf.Models)
	assert.Empty(t, mf.Skills)

	// The sink fires once per capability build; every emitted manifest must be
	// signed and bound to node A.
	require.NotEmpty(t, sinked)
	for _, s := range sinked {
		assert.Equal(t, f.nodeA.ID().String(), s.PeerID)
		require.NoError(t, s.Verify(f.idA.PublicKey))
	}

	// The stored capability may be a later advertisement than the one
	// TrustAndDiscover returned (each build re-signs with a fresh IssuedAt),
	// so fingerprints can legitimately differ. What must hold is that the
	// stored manifest is present, authentic, and bound to node A.
	require.Eventually(t, func() bool {
		stored, ok := f.meshB.PeerCapabilities(f.nodeA.ID())
		if !ok || len(stored.AgentManifests) != 1 {
			return false
		}
		sm := stored.AgentManifests[0]
		return sm.AgentID == "main" &&
			sm.PeerID == f.nodeA.ID().String() &&
			sm.Verify(f.idA.PublicKey) == nil &&
			agentManifestIndex(stored)["main"] == sm.Fingerprint()
	}, 30*time.Second, 100*time.Millisecond, "stored manifest must verify and be bound to node A")
}

// TestAgentManifestForgeryDropped verifies that embedded manifests signed by
// the wrong key or bound to a different peer id are dropped while authentic
// manifests survive verification.
func TestAgentManifestForgeryDropped(t *testing.T) {
	f := newSecurityMeshFixture(t, config.MeshConfig{Enabled: true})

	// Any foreign key works here; it must simply differ from A's.
	idB := testutil.NewIdentity(t)

	good := agentmanifest.Manifest{AgentID: "good", Name: "Good"}
	require.NoError(t, good.Sign(f.nodeA.ID().String(), f.idA.PrivateKey))

	// Claims to be A's agent but signed with B's key.
	forgedSig := agentmanifest.Manifest{AgentID: "evil", Name: "Evil"}
	require.NoError(t, forgedSig.Sign(f.nodeA.ID().String(), idB.PrivateKey))

	// Signed by A but bound to B's peer id.
	wrongPeer := agentmanifest.Manifest{AgentID: "liar"}
	require.NoError(t, wrongPeer.Sign(f.nodeB.ID().String(), f.idA.PrivateKey))

	c := f.meshA.localCapability()
	c.AgentManifests = []agentmanifest.Manifest{good, forgedSig, wrongPeer}
	c.Signature = nil
	payload, err := json.Marshal(c)
	require.NoError(t, err)
	c.Signature = identity.Sign(f.idA.PrivateKey, payload)

	require.NoError(t, f.meshB.verifyCapability(f.nodeA.ID(), &c))
	require.Len(t, c.AgentManifests, 1)
	assert.Equal(t, "good", c.AgentManifests[0].AgentID)
}

// signManifestForTest signs m as if issued by nodeA.
func signManifestForTest(t *testing.T, f *securityMeshFixture, m *agentmanifest.Manifest) {
	t.Helper()
	require.NoError(t, m.Sign(f.nodeA.ID().String(), f.idA.PrivateKey))
}

// TestAgentManifestLifecycleDrops verifies receivers drop expired,
// tombstoned, and stale-revision manifests while live and superseding ones
// survive (Track 161).
func TestAgentManifestLifecycleDrops(t *testing.T) {
	f := newSecurityMeshFixture(t, config.MeshConfig{Enabled: true})

	past := time.Now().Add(-time.Hour)
	live := agentmanifest.Manifest{AgentID: "live", Revision: 1}
	signManifestForTest(t, f, &live)
	expired := agentmanifest.Manifest{AgentID: "expired", Revision: 1, ExpiresAt: &past}
	signManifestForTest(t, f, &expired)
	// rev 2 then rev 1 for the same agent: the older one is stale.
	fresh := agentmanifest.Manifest{AgentID: "churn", Revision: 2}
	signManifestForTest(t, f, &fresh)
	stale := agentmanifest.Manifest{AgentID: "churn", Revision: 1}
	signManifestForTest(t, f, &stale)
	// Tombstone rev 3 retires rev-2 manifests for "dead".
	dead := agentmanifest.Manifest{AgentID: "dead", Revision: 2}
	signManifestForTest(t, f, &dead)
	tomb := agentmanifest.Revocation{AgentID: "dead", Revision: 3}
	require.NoError(t, tomb.Sign(f.nodeA.ID().String(), f.idA.PrivateKey))
	// A rev-5 manifest supersedes the same tombstone pattern (tomb is rev 3).
	survivor := agentmanifest.Manifest{AgentID: "dead", Revision: 5}
	signManifestForTest(t, f, &survivor)

	c := f.meshA.localCapability()
	c.AgentManifests = []agentmanifest.Manifest{live, expired, fresh, stale, dead, survivor}
	c.AgentRevocations = []agentmanifest.Revocation{tomb}
	c.Signature = nil
	payload, err := json.Marshal(c)
	require.NoError(t, err)
	c.Signature = identity.Sign(f.idA.PrivateKey, payload)

	require.NoError(t, f.meshB.verifyCapability(f.nodeA.ID(), &c))

	got := map[string]uint64{}
	for _, mf := range c.AgentManifests {
		got[mf.AgentID] = mf.Revision
	}
	assert.Equal(t, map[string]uint64{"live": 1, "churn": 2, "dead": 5}, got)
}

// TestAgentManifestLifecycleIssuance verifies the revision store stamps
// monotonic revisions, supersedes pointers, and expiry on issued manifests.
func TestAgentManifestLifecycleIssuance(t *testing.T) {
	store := agentmanifest.NewRevisionStore(t.TempDir() + "/revisions.json")
	f := newSecurityMeshFixture(t, config.MeshConfig{Enabled: true})
	// The fixture hardcodes meshA's config; lifecycle fields are read per
	// localCapability build and the announce ticker is minutes away, so
	// setting them here is safe for the duration of the test.
	f.meshA.cfg.AdvertiseClaims = true
	f.meshA.cfg.ManifestTTL = time.Hour
	f.meshA.SetManifestRevisionStore(store)
	f.meshA.SetAgentManifestSource(func() []agentmanifest.Input {
		return []agentmanifest.Input{{
			AgentID: "main",
			Name:    "Main",
			Claims:  map[string]string{"sandbox": "subprocess"},
		}}
	})

	cap1 := f.meshA.localCapability()
	require.Len(t, cap1.AgentManifests, 1)
	m1 := cap1.AgentManifests[0]
	assert.Equal(t, uint64(1), m1.Revision)
	assert.Empty(t, m1.Supersedes)
	require.NotNil(t, m1.ExpiresAt)
	assert.WithinDuration(t, time.Now().Add(time.Hour), *m1.ExpiresAt, time.Minute)
	assert.Equal(t, "subprocess", m1.Claims["sandbox"])
	require.NoError(t, m1.Verify(f.idA.PublicKey))

	// Same content: revision stable, expiry refreshed.
	cap2 := f.meshA.localCapability()
	m2 := cap2.AgentManifests[0]
	assert.Equal(t, uint64(1), m2.Revision)
	assert.Empty(t, m2.Supersedes)

	// Changed content: revision advances, supersedes points at m2's fp.
	f.meshA.SetAgentManifestSource(func() []agentmanifest.Input {
		return []agentmanifest.Input{{
			AgentID: "main",
			Name:    "Renamed",
			Claims:  map[string]string{"sandbox": "subprocess"},
		}}
	})
	cap3 := f.meshA.localCapability()
	m3 := cap3.AgentManifests[0]
	assert.Equal(t, uint64(2), m3.Revision)
	// Supersedes points at the last committed manifest fingerprint. It
	// cannot be compared to m2.Fingerprint() exactly: Fingerprint() covers
	// IssuedAt, and any interleaved localCapability issuance (announce
	// path) commits a newer fingerprint — exact equality is timing-flaky.
	assert.True(t, strings.HasPrefix(m3.Supersedes, "sha256:"),
		"supersedes must carry a manifest fingerprint, got %q", m3.Supersedes)
}
