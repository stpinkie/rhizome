package daemon

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/stpinkie/rhizome/pkg/config"
	"github.com/stpinkie/rhizome/pkg/rhizome/identity"
	"github.com/stpinkie/rhizome/pkg/rhizome/lease"
	"github.com/stpinkie/rhizome/pkg/rhizome/leasegate"
	"github.com/stpinkie/rhizome/pkg/rhizome/leasenet"
	"github.com/stpinkie/rhizome/pkg/rhizome/network"
)

// startLeaseAuthority brings up the A2 lease layer (docs/design/
// lease-resume.md): lease key derivation, record/chain persistence under
// <home>/lease, the /rhizome/lease/1.0.0 transport, the renew+campaign
// loop, and the process-wide write gate installed for fenced surfaces
// (workspace fs, web3 signing, config saves).
func startLeaseAuthority(
	ctx context.Context,
	node *network.Node,
	derived *identity.Derived,
	home string,
	lc config.MeshLeaseConfig,
) error {
	priv, pub, err := lease.DeriveKey(derived.PrivateKey)
	if err != nil {
		return fmt.Errorf("derive lease key: %w", err)
	}

	mgr, err := leasenet.NewManager(leasenet.ManagerConfig{
		PeerID:        node.Host().ID().String(),
		Dir:           filepath.Join(home, "lease"),
		LeasePriv:     priv,
		LeasePub:      pub,
		TTL:           lc.TTL,
		Heartbeat:     lc.Heartbeat,
		ChainMaxBytes: lc.ChainMaxBytes,
		ChainKeep:     lc.ChainKeep,
	})
	if err != nil {
		return fmt.Errorf("lease manager: %w", err)
	}

	transport := leasenet.NewTransport(node.Host(), mgr)
	if err := transport.Start(ctx); err != nil {
		return fmt.Errorf("lease transport: %w", err)
	}

	leasegate.Install(leasenet.GateFor(mgr))
	go mgr.Run(ctx)
	return nil
}
