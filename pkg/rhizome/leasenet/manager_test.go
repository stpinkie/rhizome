package leasenet

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"path/filepath"
	"testing"
	"time"

	libp2p "github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/stretchr/testify/require"

	"github.com/stpinkie/rhizome/pkg/rhizome/lease"
)

func newTestHosts(t *testing.T, ctx context.Context) (host.Host, host.Host) {
	t.Helper()
	hA, err := libp2p.New(libp2p.ListenAddrStrings("/ip4/127.0.0.1/tcp/0"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = hA.Close() })
	hB, err := libp2p.New(libp2p.ListenAddrStrings("/ip4/127.0.0.1/tcp/0"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = hB.Close() })
	require.NoError(t, hA.Connect(ctx, peer.AddrInfo{ID: hB.ID(), Addrs: hB.Addrs()}))
	return hA, hB
}

func leaseKey(t *testing.T) (ed25519.PrivateKey, ed25519.PublicKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	return priv, pub
}

// newPair builds two connected managers, each with its own transport
// started on a child of ctx. The child is cancelled and transports are
// drained in a cleanup registered after the TempDir calls, so it runs
// before TempDir removal — Windows cannot delete files a live stream
// handler is still writing (TestGateRejectsWhenFenced flake).
func newPair(t *testing.T, ctx context.Context) (*Manager, *Manager) {
	t.Helper()
	pctx, pcancel := context.WithCancel(ctx)
	hA, hB := newTestHosts(t, pctx)

	var dones []chan struct{}
	build := func(h host.Host, name string) *Manager {
		priv, pub := leaseKey(t)
		mgr, err := NewManager(ManagerConfig{
			PeerID:    h.ID().String(),
			Dir:       filepath.Join(t.TempDir(), name),
			LeasePriv: priv,
			LeasePub:  pub,
			TTL:       10 * time.Second,
			Heartbeat: 3 * time.Second,
		})
		require.NoError(t, err)
		tr := NewTransport(h, mgr)
		mgr.AttachTransport(tr)
		done := make(chan struct{})
		dones = append(dones, done)
		go func() { _ = tr.Start(pctx); close(done) }()
		return mgr
	}
	mA, mB := build(hA, "a"), build(hB, "b")
	t.Cleanup(func() {
		pcancel()
		for _, d := range dones {
			<-d
		}
		// Stream handlers are not tracked by Transport.Start — give
		// in-flight record/chain writes a beat to finish before the
		// TempDir cleanups (registered earlier, run later in LIFO).
		time.Sleep(150 * time.Millisecond)
	})
	return mA, mB
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestAcquireReplicatesToPeer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mA, mB := newPair(t, ctx)

	_, held, err := mA.Acquire(lease.ScopeWorkspace)
	require.NoError(t, err)
	require.True(t, held)

	waitFor(t, "B to learn workspace record", func() bool {
		rec := mB.Record(lease.ScopeWorkspace)
		return rec != nil && rec.Holder == mA.cfg.PeerID && rec.Epoch == 1
	})
}

func TestRenewExtendsExpiryOnPeer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mA, mB := newPair(t, ctx)

	_, held, err := mA.Acquire(lease.ScopeConfig)
	require.NoError(t, err)
	require.True(t, held)
	waitFor(t, "B record", func() bool { return mB.Record(lease.ScopeConfig) != nil })

	before := mB.Record(lease.ScopeConfig).ExpiresAt
	// ExpiresAt has one-second granularity — wait for the clock to tick
	// so the renewal's expiry is strictly later.
	time.Sleep(1100 * time.Millisecond)
	mA.renewAll()

	waitFor(t, "B expiry extension", func() bool {
		rec := mB.Record(lease.ScopeConfig)
		return rec != nil && rec.ExpiresAt > before
	})
}

func TestChainAppendReplicates(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mA, mB := newPair(t, ctx)

	_, _, err := mA.Acquire(lease.ScopeWorkspace)
	require.NoError(t, err)
	waitFor(t, "B record", func() bool { return mB.Record(lease.ScopeWorkspace) != nil })

	_, err = mA.AppendEntry(lease.ScopeWorkspace, "write", "abc123")
	require.NoError(t, err)
	_, err = mA.AppendEntry(lease.ScopeWorkspace, "write", "def456")
	require.NoError(t, err)

	waitFor(t, "B chain catch-up", func() bool {
		s, err := mB.storeFor(lease.ScopeWorkspace)
		if err != nil {
			return false
		}
		return len(s.Entries()) == 2
	})

	// B's entries verify under the signer's lease pubkey.
	s, err := mB.storeFor(lease.ScopeWorkspace)
	require.NoError(t, err)
	for _, e := range s.Entries() {
		pub, ok := mB.pubFor(e.Signer)
		require.True(t, ok, "signer pubkey resolvable")
		require.True(t, e.VerifyEntry(pub))
	}
}

func TestReleasePropagates(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mA, mB := newPair(t, ctx)

	_, held, err := mA.Acquire(lease.ScopeTasks)
	require.NoError(t, err)
	require.True(t, held)
	waitFor(t, "B record", func() bool { return mB.Record(lease.ScopeTasks) != nil })

	require.NoError(t, mA.Release(lease.ScopeTasks))
	waitFor(t, "B sees release", func() bool {
		rec := mB.Record(lease.ScopeTasks)
		return rec != nil && rec.Released
	})
	require.False(t, mB.Holds(lease.ScopeTasks))
}

func TestAcquireRaceResolvesDeterministically(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mA, mB := newPair(t, ctx)

	// Simultaneous genesis campaigns — records converge to one winner.
	done := make(chan struct{}, 2)
	go func() { _, _, _ = mA.Acquire(lease.ScopeTasks); done <- struct{}{} }()
	go func() { _, _, _ = mB.Acquire(lease.ScopeTasks); done <- struct{}{} }()
	<-done
	<-done

	waitFor(t, "converged record", func() bool {
		ra, rb := mA.Record(lease.ScopeTasks), mB.Record(lease.ScopeTasks)
		return ra != nil && rb != nil &&
			ra.Holder == rb.Holder && ra.Epoch == rb.Epoch && ra.Hash() == rb.Hash()
	})
}

func TestAcquireRejectsUnknownScope(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mA, _ := newPair(t, ctx)

	_, _, err := mA.Acquire("bogus-scope")
	require.Error(t, err)
}

func TestLeaseStateQuery(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mA, mB := newPair(t, ctx)

	_, held, err := mA.Acquire(lease.ScopeSigning)
	require.NoError(t, err)
	require.True(t, held)
	waitFor(t, "B record", func() bool { return mB.Record(lease.ScopeSigning) != nil })

	resp := mB.HandleRequest(context.Background(), mApeer(t, mA), Request{
		Op: OpLeaseState, Scope: lease.ScopeSigning,
		LeasePub: mB.pubHex(), Keys: mB.keysSnapshot(),
	})
	require.True(t, resp.OK)
	require.Len(t, resp.Records, 1)
	require.Equal(t, mA.cfg.PeerID, resp.Records[0].Holder)
}

func mApeer(t *testing.T, m *Manager) peer.ID {
	t.Helper()
	pid, err := peer.Decode(m.cfg.PeerID)
	require.NoError(t, err)
	return pid
}
