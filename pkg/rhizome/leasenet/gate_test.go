package leasenet

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/stretchr/testify/require"

	"github.com/stpinkie/rhizome/pkg/rhizome/lease"
	"github.com/stpinkie/rhizome/pkg/rhizome/leasegate"
)

func TestGateRejectsNonHolder(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mA, _ := newPair(t, ctx)

	gate := GateFor(mA)
	_, err := gate(lease.ScopeWorkspace, "fs_write", []byte("hash1"))
	require.ErrorIs(t, err, leasegate.ErrNoLease)
}

func TestGateAcceptsAndChainsForHolder(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mA, _ := newPair(t, ctx)

	_, held, err := mA.Acquire(lease.ScopeWorkspace)
	require.NoError(t, err)
	require.True(t, held)

	gate := GateFor(mA)
	_, err = gate(lease.ScopeWorkspace, "fs_write", []byte("hash1"))
	require.NoError(t, err)
	_, err = gate(lease.ScopeWorkspace, "fs_write", []byte("hash2"))
	require.NoError(t, err)

	s, err := mA.storeFor(lease.ScopeWorkspace)
	require.NoError(t, err)
	require.Len(t, s.Entries(), 2)
}

func TestGateRejectsWhenFenced(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mA, _ := newPair(t, ctx)

	_, held, err := mA.Acquire(lease.ScopeWorkspace)
	require.NoError(t, err)
	require.True(t, held)

	// Simulate partition: peers were seen, then contact lost past TTL/2.
	mA.mu.Lock()
	mA.everPeers = true
	mA.lastContact = time.Now().Add(-time.Minute)
	mA.mu.Unlock()

	_, err = GateFor(mA)(lease.ScopeWorkspace, "fs_write", []byte("hash1"))
	require.ErrorIs(t, err, leasegate.ErrFenced)
}

func TestRenewAllCampaignsUnheldScopes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mA, _ := newPair(t, ctx)

	mA.renewAll()

	for _, scope := range lease.Scopes() {
		require.True(t, mA.Holds(scope), "expected %s held after campaign", scope)
	}
}

func TestForwardWriteReachesHolder(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mA, mB := newPair(t, ctx)

	_, held, err := mA.Acquire(lease.ScopeWorkspace)
	require.NoError(t, err)
	require.True(t, held)
	waitFor(t, "B learns record + keys", func() bool {
		rec := mB.Record(lease.ScopeWorkspace)
		return rec != nil && rec.Holder == mA.cfg.PeerID
	})

	// Holder-side executor records what it received.
	var gotOp string
	var gotPayload []byte
	mA.RegisterForwarder(lease.ScopeWorkspace, func(
		_ context.Context, _ peer.ID, op string, payload []byte,
	) (json.RawMessage, error) {
		gotOp, gotPayload = op, payload
		return json.RawMessage(`{"ok":true}`), nil
	})

	// B is not the holder — its gate must forward to A.
	gateB := GateFor(mB)
	res, err := gateB(lease.ScopeWorkspace, "fs_write", []byte("notes.txt\x00hello"))
	require.NoError(t, err)
	require.JSONEq(t, `{"ok":true}`, string(res))

	waitFor(t, "executor invoked", func() bool { return gotOp != "" })
	require.Equal(t, "fs_write", gotOp)
	require.Equal(t, "notes.txt\x00hello", string(gotPayload))

	// The forwarded write is committed to A's workspace chain.
	s, err := mA.storeFor(lease.ScopeWorkspace)
	require.NoError(t, err)
	require.NotEmpty(t, s.Entries())
}

func TestForwardWriteRejectsStaleEpoch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mA, mB := newPair(t, ctx)

	_, held, err := mA.Acquire(lease.ScopeWorkspace)
	require.NoError(t, err)
	require.True(t, held)
	waitFor(t, "B learns record", func() bool {
		return mB.Record(lease.ScopeWorkspace) != nil
	})

	mA.RegisterForwarder(lease.ScopeWorkspace, func(
		_ context.Context, _ peer.ID, op string, payload []byte,
	) (json.RawMessage, error) {
		return json.RawMessage(`{}`), nil
	})

	// Forge a forward carrying a wrong epoch — must be rejected.
	badEpoch := mB.Record(lease.ScopeWorkspace).Epoch + 99
	payload := []byte("x")
	sig := ed25519.Sign(mB.cfg.LeasePriv,
		forwardSigPayload(lease.ScopeWorkspace, badEpoch, "fs_write", payload))
	resp := mA.HandleRequest(context.Background(), mApeer(t, mB), Request{
		Op: OpForwardWrite, Scope: lease.ScopeWorkspace,
		WriteOp: "fs_write", WritePayload: base64.StdEncoding.EncodeToString(payload),
		WriteSig:   hex.EncodeToString(sig),
		WriteEpoch: badEpoch,
		LeasePub:   mB.pubHex(), Keys: mB.keysSnapshot(),
	})
	require.False(t, resp.OK)
	require.Contains(t, resp.Error, "stale_epoch")
}
