package leasenet

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/stpinkie/rhizome/pkg/rhizome/lease"
	"github.com/stpinkie/rhizome/pkg/rhizome/leasegate"
)

func TestGateRejectsNonHolder(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mA, _ := newPair(t, ctx)

	gate := GateFor(mA)
	err := gate(lease.ScopeWorkspace, "fs_write", "hash1")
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
	require.NoError(t, gate(lease.ScopeWorkspace, "fs_write", "hash1"))
	require.NoError(t, gate(lease.ScopeWorkspace, "fs_write", "hash2"))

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

	err = GateFor(mA)(lease.ScopeWorkspace, "fs_write", "hash1")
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
