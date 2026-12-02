package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/stpinkie/rhizome/cmd/rhizome/internal"
	"github.com/stpinkie/rhizome/pkg/config"
	"github.com/stpinkie/rhizome/pkg/fileutil"
	"github.com/stpinkie/rhizome/pkg/rhizome/identity"
	"github.com/stpinkie/rhizome/pkg/rhizome/lease"
	"github.com/stpinkie/rhizome/pkg/rhizome/leasegate"
	"github.com/stpinkie/rhizome/pkg/rhizome/leasenet"
	"github.com/stpinkie/rhizome/pkg/rhizome/network"
	"github.com/stpinkie/rhizome/pkg/web3"
)

// startLeaseAuthority brings up the A2 lease layer (docs/design/
// lease-resume.md): lease key derivation, record/chain persistence under
// <home>/lease, the /rhizome/lease/1.0.0 transport, the renew+campaign
// loop, the process-wide write gate, and ForwardWrite executors for
// workspace fs, config saves, and signing (full entry replication — the
// holder mirrors it into its queue and executes with seed-derived keys).
func startLeaseAuthority(
	ctx context.Context,
	node *network.Node,
	derived *identity.Derived,
	home string,
	workspace string,
	cfg *config.Config,
) error {
	lc := cfg.Mesh.Lease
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
	// Start blocks until ctx ends (stream handler + peer notify lifetime)
	// — run it like pairMgr.Start, not synchronously.
	go func() { _ = transport.Start(ctx) }()

	// ForwardWrite executors — run only on the lease-holder when a peer
	// proxies a write here. Payloads are the canonical bytes the sender's
	// gate produced: "path\x00content" for fs/config writes.
	mgr.RegisterForwarder(lease.ScopeWorkspace, func(
		_ context.Context, _ peer.ID, op string, payload []byte,
	) (json.RawMessage, error) {
		if op != "fs_write" {
			return nil, fmt.Errorf("unsupported workspace op %q", op)
		}
		path, content, ok := splitPayload(payload)
		if !ok {
			return nil, fmt.Errorf("malformed fs_write payload")
		}
		dst, err := resolveWorkspacePath(workspace, path)
		if err != nil {
			return nil, err
		}
		if err := fileutil.WriteFileAtomic(dst, content, 0o600); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]string{"written": path})
	})
	mgr.RegisterForwarder(lease.ScopeConfig, func(
		_ context.Context, _ peer.ID, op string, payload []byte,
	) (json.RawMessage, error) {
		if op != "config_save" {
			return nil, fmt.Errorf("unsupported config op %q", op)
		}
		path, data, ok := splitPayload(payload)
		if !ok {
			return nil, fmt.Errorf("malformed config_save payload")
		}
		_ = path // sender's path is informational; the holder saves to its own
		var cfg config.Config
		if err := json.Unmarshal(data, &cfg); err != nil {
			return nil, fmt.Errorf("decode forwarded config: %w", err)
		}
		if err := config.SaveConfig(internal.GetConfigPath(), &cfg); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]string{"saved": internal.GetConfigPath()})
	})

	// Signing executor — signing replication (WS4): the forwarded payload
	// is the full PendingEntry; the holder mirrors it into its queue and
	// executes with its seed-derived wallet keys.
	stack, err := web3.OpenSigningStack(home, &cfg.Tools.Web3.Signing)
	if err != nil {
		return fmt.Errorf("web3 signing stack: %w", err)
	}
	mgr.RegisterForwarder(
		lease.ScopeSigning, signingForwardExecutor(stack, web3.NewProvider(cfg)))

	leasegate.Install(leasenet.GateFor(mgr))
	go mgr.Run(ctx)
	return nil
}

// splitPayload decodes the canonical "head\x00tail" write payload used by
// the fs/config gates.
func splitPayload(payload []byte) (head string, tail []byte, ok bool) {
	idx := -1
	for i, b := range payload {
		if b == 0 {
			idx = i
			break
		}
	}
	if idx < 0 {
		return "", nil, false
	}
	return string(payload[:idx]), payload[idx+1:], true
}

// resolveWorkspacePath joins an agent-supplied relative path under the
// workspace root, rejecting absolute paths and ".." escapes.
func resolveWorkspacePath(root, path string) (string, error) {
	if path == "" || filepath.IsAbs(path) || strings.HasPrefix(path, "~") {
		return "", fmt.Errorf("lease forward: unsafe path %q", path)
	}
	clean := filepath.Clean(path)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("lease forward: path escapes workspace: %q", path)
	}
	return filepath.Join(root, clean), nil
}
