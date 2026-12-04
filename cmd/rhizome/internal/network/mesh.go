package network

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/multiformats/go-multiaddr"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/stpinkie/rhizome/cmd/rhizome/internal"
	"github.com/stpinkie/rhizome/pkg/config"
	"github.com/stpinkie/rhizome/pkg/rhizome/mesh"
	"github.com/stpinkie/rhizome/pkg/rhizome/network"
	toolshared "github.com/stpinkie/rhizome/pkg/tools/shared"
)

func NewPeersCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "peers",
		Short: "List trusted and connected peers",
		Run: func(cmd *cobra.Command, args []string) {
			cfg, err := config.LoadConfig(internal.GetConfigPath())
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error loading config: %v\n", err)
				os.Exit(1)
			}
			config.SetGlobal(cfg)

			if len(cfg.Mesh.TrustedPeers) == 0 {
				fmt.Println("No trusted peers configured.")
				return
			}

			fmt.Println("Trusted peers:")
			for _, p := range cfg.Mesh.TrustedPeers {
				fmt.Printf("  - %s\n", p)
			}
		},
	}
}

func NewTrustCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "trust <peer-id>",
		Short: "Add a peer to the trusted list",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			if err := internal.ValidatePeerID(args[0]); err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
			mutateTrustedPeers(args[0], true)
		},
	}
}

func NewUntrustCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "untrust <peer-id>",
		Short: "Remove a peer from the trusted list",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			if err := internal.ValidatePeerID(args[0]); err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
			mutateTrustedPeers(args[0], false)
		},
	}
}

func mutateTrustedPeers(peerID string, add bool) {
	cfg, err := config.LoadConfig(internal.GetConfigPath())
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error loading config: %v\n", err)
		os.Exit(1)
	}
	config.SetGlobal(cfg)

	var peers []string
	seen := make(map[string]bool)
	if add {
		peers = append(peers, peerID)
		seen[peerID] = true
	}

	for _, p := range cfg.Mesh.TrustedPeers {
		if p == peerID && !add {
			continue
		}
		if !seen[p] {
			peers = append(peers, p)
			seen[p] = true
		}
	}

	cfg.Mesh.TrustedPeers = peers

	if err := config.SaveConfig(internal.GetConfigPath(), cfg); err != nil {
		fmt.Fprintf(os.Stderr, "Error saving config: %v\n", err)
		os.Exit(1)
	}

	if add {
		fmt.Printf("Trusted peer %s\n", peerID)
	} else {
		fmt.Printf("Untrusted peer %s\n", peerID)
	}
}

// newMeshClientCommand builds the delegate/spawn pair: both validate
// <peer-multiaddr> <agent-id> <task>, join the trailing words into the task
// text, and dispatch via runMeshClient — spawn differs only in the async
// dispatch flag.
func newMeshClientCommand(use, short string, spawn bool) *cobra.Command {
	var attaches, reqClaims []string
	var maxCost string
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.MinimumNArgs(3),
		Run: func(cmd *cobra.Command, args []string) {
			maddr := args[0]
			if err := internal.ValidateMultiaddrWithPeerID(maddr); err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
			agentID, err := internal.ValidateAgentID(args[1])
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
			if err := internal.ValidateMaxCost(maxCost); err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
			task := ""
			if len(args) > 2 {
				for i, a := range args[2:] {
					if i > 0 {
						task += " "
					}
					task += a
				}
			}
			runMeshClient(cmd.Flags(), maddr, agentID, task, spawn)
		},
	}
	cmd.Flags().String("bootstrap", "", "Optional bootstrap multiaddr of a Rhizome daemon")
	cmd.Flags().
		StringArrayVar(&attaches, "attach", nil, "Attach a local file to the remote task (repeatable)")
	cmd.Flags().
		StringArrayVar(&reqClaims, "require-claim", nil,
			"Require the peer's agent manifest claims to satisfy every key=value pair (repeatable, all-of); also constrains failover candidates")
	cmd.Flags().
		StringVar(&maxCost, "max-cost", "",
			"Spend cap for this task (decimal); binds the request's econ max_charge — the peer may price_floor:-reject and failover proceeds")
	return cmd
}

func NewDelegateCommand() *cobra.Command {
	return newMeshClientCommand(
		"delegate <peer-multiaddr> <agent-id> <task>",
		"Delegate a task to a trusted peer (synchronous)", false)
}

func NewSpawnCommand() *cobra.Command {
	cmd := newMeshClientCommand(
		"spawn <peer-multiaddr> <agent-id> <task>",
		"Spawn a task on a trusted peer (asynchronous)", true)
	cmd.Flags().Bool("no-wait", false, "Submit the task and return its id without waiting for the result")
	return cmd
}

// dialMeshPeer starts a temporary node and mesh, connects to the peer at
// maddrStr, and returns the mesh plus the resolved peer id. The returned
// cleanup shuts everything down.
func dialMeshPeer(
	ctx context.Context,
	flags *pflag.FlagSet,
	maddrStr string,
) (*mesh.Mesh, peer.ID, func()) {
	home := config.GetHome()
	identityDir := filepath.Join(home, "identity")
	derived, _, err := internal.LoadIdentity(identityDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "No node identity found. Run: rhizome network onboard\n")
		os.Exit(1)
	}

	cfg, err := config.LoadConfig(internal.GetConfigPath())
	if err != nil {
		cfg = config.DefaultConfig()
	}
	config.SetGlobal(cfg)
	cfg.Mesh.Enabled = true

	maddr, err := multiaddr.NewMultiaddr(maddrStr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Invalid multiaddr %q: %v\n", maddrStr, err)
		os.Exit(1)
	}
	addrInfo, err := peer.AddrInfoFromP2pAddr(maddr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Could not extract peer info from %q: %v\n", maddrStr, err)
		os.Exit(1)
	}

	var bootstraps []string
	if b, _ := flags.GetString("bootstrap"); b != "" {
		bootstraps = append(bootstraps, b)
	} else {
		bootstraps = append(bootstraps, maddrStr)
	}

	node, err := network.NewNode(ctx, derived.Libp2pPrivKey, network.Config{
		ListenAddrs:    []string{"/ip4/127.0.0.1/tcp/0"},
		BootstrapPeers: bootstraps,
		NATTraversal:   cfg.Mesh.NATTraversal,
		StaticRelays:   cfg.Mesh.StaticRelays,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error starting node: %v\n", err)
		os.Exit(1)
	}

	m := mesh.NewMesh(node, nil, derived, cfg.Mesh, nil)
	// Enable the blob store so --attach can push files to the callee; the
	// shared ~/.rhizome/blobs dir is reaped by the daemon's blob TTL.
	m.SetBlobDir(filepath.Join(home, "blobs"))
	if err = m.Start(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "Error starting mesh: %v\n", err)
		_ = node.Close()
		os.Exit(1)
	}

	// Wait briefly for mDNS and bootstrap connections.
	time.Sleep(500 * time.Millisecond)

	if err = node.Connect(ctx, maddrStr); err != nil {
		fmt.Fprintf(os.Stderr, "Error connecting to peer %s: %v\n", maddrStr, err)
		_ = m.Stop()
		_ = node.Close()
		os.Exit(1)
	}

	if !cfg.Mesh.IsPeerTrusted(addrInfo.ID.String()) {
		m.TrustPeer(addrInfo.ID)
	}

	cleanup := func() {
		_ = m.Stop()
		_ = node.Close()
	}
	return m, addrInfo.ID, cleanup
}

// attachMedia converts --attach paths into mesh media attachments.
func attachMedia(flags *pflag.FlagSet) []mesh.MediaAttachment {
	paths, _ := flags.GetStringArray("attach")
	if len(paths) == 0 {
		return nil
	}
	out := make([]mesh.MediaAttachment, 0, len(paths))
	for _, p := range paths {
		if strings.TrimSpace(p) == "" {
			continue
		}
		out = append(out, mesh.MediaAttachment{Path: p})
	}
	return out
}

func runMeshClient(flags *pflag.FlagSet, maddrStr, agentID, task string, spawn bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	m, pid, cleanup := dialMeshPeer(ctx, flags, maddrStr)
	defer cleanup()

	media := attachMedia(flags)
	maxCost, _ := flags.GetString("max-cost")
	reqClaims, _ := flags.GetStringArray("require-claim")
	claims, err := internal.ParseRequireClaims(reqClaims)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	if err := m.PeerSatisfiesClaims(pid, agentID, claims); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	requires := mesh.Requirements{Claims: claims}

	if spawn {
		if noWait, _ := flags.GetBool("no-wait"); noWait {
			usedPeer, taskID, err := m.SubmitRemoteTaskWithPeer(ctx, pid, mesh.RemoteCall{
				TargetAgentID: agentID,
				SystemPrompt:  task,
				Media:         media,
				MaxCost:       maxCost,
				Requires:      requires,
			})
			if err != nil {
				fmt.Fprintf(os.Stderr, "Remote submit failed: %v\n", err)
				os.Exit(1)
			}
			if usedPeer == pid {
				fmt.Printf("Check progress: rhizome network task status %s %s\n", maddrStr, taskID)
			} else {
				fmt.Printf("Task: %s routed to peer %s (failover).\n", taskID, usedPeer)
				fmt.Printf("Check progress: rhizome network task status <peer-multiaddr> %s\n", taskID)
			}
			return
		}
	}

	var usage toolshared.RemoteUsage
	result, err := m.CallRemote(ctx, pid, mesh.RemoteCall{
		TargetAgentID: agentID,
		SystemPrompt:  task,
		Async:         spawn,
		Media:         media,
		UsageSink:     &usage,
		MaxCost:       maxCost,
		Requires:      requires,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Remote call failed: %v\n", err)
		os.Exit(1)
	}

	if result.ForUser != "" {
		fmt.Println(result.ForUser)
	} else {
		fmt.Println(result.ForLLM)
	}
	if usage != (toolshared.RemoteUsage{}) {
		fmt.Printf("Usage:  %s\n", formatUsageLine(&usage))
	}
}

// NewSavedPeersCommand returns the saved-peers command, which lists all
// persistent mesh peers from config (trusted + bootstrap) merged by peer id.
func NewSavedPeersCommand() *cobra.Command {
	var asJSON bool

	cmd := &cobra.Command{
		Use:   "saved-peers",
		Short: "List saved mesh peers from config",
		Long:  "List all peers persisted in mesh.trusted_peers and mesh.bootstrap_peers, merged by peer id.",
		Run: func(cmd *cobra.Command, args []string) {
			cfg, err := config.LoadConfig(internal.GetConfigPath())
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error loading config: %v\n", err)
				os.Exit(1)
			}
			config.SetGlobal(cfg)

			resp := mesh.BuildSavedPeersResponse(nil, cfg, false)

			if asJSON {
				data, err := json.MarshalIndent(resp, "", "  ")
				if err != nil {
					fmt.Fprintf(os.Stderr, "Error encoding saved peers: %v\n", err)
					os.Exit(1)
				}
				cmd.Println(string(data))
				return
			}

			if len(resp.SavedPeers) == 0 {
				cmd.Println("No saved peers.")
				return
			}

			cmd.Println("Saved peers:")
			for _, p := range resp.SavedPeers {
				status := ""
				if p.Trusted {
					status = "trusted"
				}
				cmd.Printf("  - %s", p.PeerID)
				if status != "" {
					cmd.Printf(" (%s)", status)
				}
				cmd.Println()
				if len(p.BootstrapAddrs) > 0 {
					cmd.Printf("      addrs: %s\n", strings.Join(p.BootstrapAddrs, ", "))
				}
			}
		},
	}

	cmd.Flags().BoolVar(&asJSON, "json", false, "Print saved peers as JSON")
	return cmd
}

// NewRemoveCommand returns the remove command, which removes a peer id from
// mesh.trusted_peers and any mesh.bootstrap_peers whose /p2p/ suffix matches.
func NewRemoveCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "remove <peer-id>",
		Short: "Remove a saved peer from the mesh config",
		Long:  "Remove the peer id from mesh.trusted_peers and delete any mesh.bootstrap_peers that contain the same peer id.",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			peerID := args[0]
			pid, err := peer.Decode(peerID)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Invalid peer id: %v\n", err)
				os.Exit(1)
			}

			configPath := internal.GetConfigPath()
			removed, err := mesh.RemoveSavedPeer(configPath, nil, pid)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error removing saved peer: %v\n", err)
				os.Exit(1)
			}

			if !removed {
				cmd.Printf("Peer %s is not in saved peers\n", pid.String())
				return
			}

			cmd.Printf("Removed peer %s\n", pid.String())
		},
	}
}
