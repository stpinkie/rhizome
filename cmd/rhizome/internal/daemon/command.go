package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/spf13/cobra"

	"github.com/stpinkie/rhizome/cmd/rhizome/internal"
	"github.com/stpinkie/rhizome/pkg"
	"github.com/stpinkie/rhizome/pkg/acp"
	"github.com/stpinkie/rhizome/pkg/config"
	runtimeevents "github.com/stpinkie/rhizome/pkg/events"
	"github.com/stpinkie/rhizome/pkg/gateway"
	"github.com/stpinkie/rhizome/pkg/logger"
	"github.com/stpinkie/rhizome/pkg/mcp"
	"github.com/stpinkie/rhizome/pkg/modules"
	"github.com/stpinkie/rhizome/pkg/providers"
	"github.com/stpinkie/rhizome/pkg/rhizome/mesh"
	"github.com/stpinkie/rhizome/pkg/rhizome/network"
	"github.com/stpinkie/rhizome/pkg/rhizome/pair"
	"github.com/stpinkie/rhizome/pkg/rhizome/swarm"
	"github.com/stpinkie/rhizome/pkg/rhizome/sync"
	"github.com/stpinkie/rhizome/pkg/sessionhome"
	"github.com/stpinkie/rhizome/pkg/skills"
)

// persistPairedPeer writes a freshly paired peer into mesh.trusted_peers and
// mesh.bootstrap_peers so the trust survives daemon restarts.
func persistPairedPeer(configPath, peerID string, addrs []string) error {
	cfg, err := config.LoadConfig(configPath)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	seen := map[string]bool{peerID: true}
	peers := []string{peerID}
	for _, p := range cfg.Mesh.TrustedPeers {
		if !seen[p] {
			peers = append(peers, p)
			seen[p] = true
		}
	}
	cfg.Mesh.TrustedPeers = peers
	for _, a := range addrs {
		dup := false
		for _, b := range cfg.Mesh.BootstrapPeers {
			if b == a {
				dup = true
				break
			}
		}
		if !dup {
			cfg.Mesh.BootstrapPeers = append(cfg.Mesh.BootstrapPeers, a)
		}
	}
	return config.SaveConfig(configPath, cfg)
}

func NewDaemonCommand() *cobra.Command {
	var listenAddrs []string
	var bootstrapPeers []string
	var debug bool
	var allowEmpty bool
	var noDHT bool
	var noGateway bool
	var syncCommitInterval time.Duration
	var syncAnnounceInterval time.Duration

	cmd := &cobra.Command{
		Use:   "daemon",
		Short: "Run a long-running Rhizome P2P node and gateway",
		RunE: func(cmd *cobra.Command, args []string) error {
			home := internal.GetRhizomeHome()
			identityDir := filepath.Join(home, "identity")

			derived, name, err := internal.LoadIdentity(identityDir)
			if err != nil {
				fmt.Fprintf(os.Stderr, "No node identity found at %s\n", identityDir)
				fmt.Fprintf(os.Stderr, "Run: rhizome network onboard\n")
				return err
			}

			cfg, err := config.LoadConfig(internal.GetConfigPath())
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}
			config.SetGlobal(cfg)

			// mesh.role=worker forces DHT, the relay service, and the AutoNAT
			// service off; the role wins over the individual settings.
			for _, field := range cfg.Mesh.ApplyRoleOverrides() {
				logger.Warnf("mesh.role=worker: forcing mesh.%s off (role wins over explicit config)", field)
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			// Shared runtime event bus for mesh, DHT, and agent events.
			eventBus := runtimeevents.NewBus()

			dhtEnabled := cfg.Mesh.DHTEnabled && !noDHT
			allBootstrapPeers := make([]string, 0, len(bootstrapPeers)+len(cfg.Mesh.BootstrapPeers))
			allBootstrapPeers = append(allBootstrapPeers, bootstrapPeers...)
			allBootstrapPeers = append(allBootstrapPeers, cfg.Mesh.BootstrapPeers...)
			node, err := network.NewNode(ctx, derived.Libp2pPrivKey, network.Config{
				ListenAddrs:    listenAddrs,
				BootstrapPeers: allBootstrapPeers,
				DHT: network.DHTConfig{
					Enabled:           dhtEnabled,
					Server:            cfg.Mesh.DHTServer,
					Rendezvous:        cfg.Mesh.DHTRendezvous,
					BootstrapPeers:    cfg.Mesh.DHTBootstrap,
					ReprovideInterval: cfg.Mesh.DHTReprovideInterval,
				},
				Timeouts:          &cfg.Timeouts.Network,
				NATTraversal:      cfg.Mesh.NATTraversal,
				RelayService:      cfg.Mesh.RelayService,
				NATService:        cfg.Mesh.NATService,
				StaticRelays:      cfg.Mesh.StaticRelays,
				ForceReachability: cfg.Mesh.ForceReachability,
				PublicAddrs:       cfg.Mesh.PublicAddrs,
			})
			if err != nil {
				return fmt.Errorf("failed to start Rhizome node: %w", err)
			}
			defer node.Close()
			node.SetEventBus(eventBus)

			workspace := filepath.Join(home, pkg.WorkspaceName)
			commitInterval := syncCommitInterval
			if commitInterval == 0 {
				commitInterval = config.DefaultSyncCommitInterval
			}
			announceInterval := syncAnnounceInterval
			if announceInterval == 0 {
				announceInterval = config.DefaultSyncAnnounceInterval
			}

			syncer, err := sync.NewSyncer(ctx, sync.Config{
				Workspace:        workspace,
				NodeName:         name,
				Node:             node,
				AutoSync:         true,
				CommitInterval:   commitInterval,
				AnnounceInterval: announceInterval,
				Exclude:          config.DefaultSyncExclude,
				Timeouts:         &cfg.Timeouts.Sync,
			})
			if err != nil {
				return fmt.Errorf("failed to open workspace sync: %w", err)
			}
			if err := syncer.Start(ctx); err != nil {
				return fmt.Errorf("failed to start syncer: %w", err)
			}
			defer syncer.Stop()

			var rhizomeMesh *mesh.Mesh
			if cfg.Mesh.Enabled {
				rhizomeMesh = mesh.NewMesh(node, syncer, derived, cfg.Mesh, nil)
				rhizomeMesh.SetName(name)
				if cfg.Mesh.AdvertiseModels {
					rhizomeMesh.SetModelList(cfg.ModelList)
				}
				if cfg.Mesh.AdvertiseSkills {
					rhizomeMesh.SetSkillsLoader(skills.NewSkillsLoader(
						workspace,
						filepath.Join(home, "skills"),
						"",
					))
				}
				rhizomeMesh.SetTaskStorePath(filepath.Join(home, "mesh-tasks.jsonl"))
				rhizomeMesh.SetScoreStorePath(filepath.Join(home, "mesh-peer-scores.json"))
				rhizomeMesh.SetBlobDir(filepath.Join(home, "blobs"))
				rhizomeMesh.SetEventBus(eventBus)

				// §14 session-home: pinned per-session homes with signed,
				// hash-chained replicated writes. The service must exist
				// before Mesh.Start so /rhizome/session-home/1.0.0 registers;
				// the gateway picks it up for store decoration + endpoints.
				if cfg.Mesh.SessionHome.Enabled {
					shCfg := cfg.Mesh.SessionHome
					shSvc, shErr := sessionhome.NewService(sessionhome.Config{
						Enabled:          true,
						MaxSnapshotBytes: shCfg.MaxSnapshotBytes,
						EventRetention:   shCfg.EventRetention,
						FetchTimeout:     shCfg.FetchTimeout,
						WriteTimeout:     shCfg.WriteTimeout,
					}, filepath.Join(home, "session-home"), rhizomeMesh.PeerIDString(), rhizomeMesh.SessionHomeRemote())
					if shErr != nil {
						fmt.Fprintf(os.Stderr, "session-home failed to initialize: %v\n", shErr)
					} else {
						rhizomeMesh.SetSessionHomeService(shSvc)
						gateway.SetSessionHomeService(shSvc)
					}
				}

				// Track 143 web3 close-out (economy tag only).
				wireEconSettler(cfg, home, rhizomeMesh)

				if err := rhizomeMesh.Start(ctx); err != nil {
					return fmt.Errorf("failed to start mesh: %w", err)
				}
				defer rhizomeMesh.Stop()

				// Trust pairing: /rhizome/pair/1.0.0 — bundle-based peer
				// admission. Codes persist at <home>/pair-codes.json.
				pairMgr := pair.New(node.Host(), derived, home, pair.Hooks{
					TrustPeer: rhizomeMesh.TrustPeer,
					Persist: func(peerID string, addrs []string) error {
						return persistPairedPeer(internal.GetConfigPath(), peerID, addrs)
					},
					Event: func(kind runtimeevents.Kind, attrs map[string]any) {
						eventBus.PublishNonBlocking(runtimeevents.Event{
							Kind:   kind,
							Source: runtimeevents.Source{Component: "mesh"},
							Attrs:  attrs,
						})
					},
					// Minted bundles echo the node's advertised settlement
					// terms so acceptors see the price sheet before trusting.
					Economy: econAdvertHook(cfg),
				})
				go func() { _ = pairMgr.Start(ctx) }()
				gateway.SetPairManager(pairMgr)
			}

			// Swarm layer: named groups of trusted peers. Requires the mesh
			// (trust gate) to be running.
			var rhizomeSwarm *swarm.Swarm
			if cfg.Swarm.Enabled && rhizomeMesh != nil {
				rhizomeSwarm = swarm.New(node, derived, cfg.Swarm, rhizomeMesh.IsTrusted, eventBus, home)
				if err := rhizomeSwarm.Start(ctx); err != nil {
					return fmt.Errorf("failed to start swarm: %w", err)
				}
				defer rhizomeSwarm.Stop()
				gateway.SetSwarm(rhizomeSwarm)
			} else if cfg.Swarm.Enabled {
				fmt.Fprintln(
					os.Stderr,
					"swarm.enabled is set but mesh.enabled is off; swarm requires the mesh trust layer",
				)
			}

			// A2 lease authority (docs/design/lease-resume.md): per-scope
			// leases + fencing. Requires the mesh; mesh.lease.enabled gates it.
			if rhizomeMesh != nil && cfg.Mesh.Lease.Enabled {
				if err := startLeaseAuthority(ctx, node, derived, home, workspace, cfg); err != nil {
					fmt.Fprintf(os.Stderr, "lease authority failed to start: %v\n", err)
				}
			}

			// acp.server.remote on the headless path: with --no-gateway there
			// is no gateway agent loop, so a dedicated headless runtime backs
			// the RemoteMux. With the gateway up it serves on the gateway loop.
			if cfg.ACP.Server.Remote {
				switch {
				case rhizomeMesh == nil:
					fmt.Fprintln(os.Stderr,
						"acp.server.remote is set but mesh.enabled is off; remote ACP requires the mesh trust layer")
				case noGateway:
					stack, mux, err := startHeadlessRemoteACP(cfg, home, rhizomeMesh)
					if err != nil {
						fmt.Fprintf(os.Stderr, "remote ACP serving failed: %v\n", err)
					} else {
						defer stack.Close()
						defer func() {
							stack.Bus.RemoveStreamDelegate(mux)
							mux.Close()
						}()
					}
				}
			}

			// Companion modules: catalog-driven sidecars supervised by the
			// daemon. A bad modules section warns but never blocks startup —
			// per-module errors surface in `rhizome module status` and the log.
			configPath := internal.GetConfigPath()
			moduleMgr := modules.NewManager(home, cfg, eventBus,
				func(c *config.Config) error { return config.SaveConfig(configPath, c) })
			if err := modules.ValidateConfig(cfg, moduleMgr.LookupSpec); err != nil {
				fmt.Fprintf(os.Stderr, "module config warning: %v\n", err)
			}
			moduleSup := modules.NewSupervisor(moduleMgr)
			// module:// api_base resolution rides the daemon's Manager so
			// provides endpoints see live running-state (and can autostart
			// ondemand modules for opted-in bindings).
			providers.SetModuleEndpointResolver(func(moduleID, provideType string, autostart bool) (string, error) {
				return moduleMgr.ResolveProvideEndpoint(
					modules.ModuleURIScheme+moduleID, provideType, autostart)
			})
			// Generated agents.list bindings (provides.acp_agent) resolve
			// their env_secrets through the module manager at ACP spawn.
			acp.SetEnvSecretResolver(moduleMgr.ResolveEnvSecret)
			mcp.SetEnvSecretResolver(moduleMgr.ResolveEnvSecret)
			if err := moduleMgr.ReconcileProvides(); err != nil {
				fmt.Fprintf(os.Stderr, "module provides reconcile warning: %v\n", err)
			}
			// Module stream bridge: protocol-declaring modules get
			// RHIZOME_BRIDGE_ADDR/TOKEN plus inbound libp2p splicing.
			// Bound on the node, not the gateway mux, so it works
			// under --no-gateway.
			if moduleMgr.AnyEnabledProtocolModules() {
				// Inbound peer→module splicing is gated on the mesh trust
				// set; without a mesh every inbound stream is refused.
				var trustFn func(peer.ID) bool
				if rhizomeMesh != nil {
					trustFn = rhizomeMesh.IsTrusted
				}
				bridge, err := modules.NewBridge(node.Host(), moduleMgr, trustFn)
				if err != nil {
					fmt.Fprintf(os.Stderr, "module bridge failed to bind: %v\n", err)
				} else {
					moduleMgr.SetBridgeAddr(bridge.Addr())
					if rhizomeMesh != nil {
						// peer_score bridge action → mesh score store;
						// dht_provide/dht_find → the node's namespaced DHT.
						bridge.SetPeerScoreRecorder(rhizomeMesh.RecordPeerOutcome)
						bridge.SetDHTQuerier(meshDHTQuerier{rhizomeMesh})
					}
					bridge.Start()
					defer func() { _ = bridge.Close() }()
				}
			}
			moduleSup.StartEnabled()
			defer moduleSup.StopAll() // modules stop before mesh teardown (LIFO)
			gateway.SetModuleManager(moduleMgr)

			// Module capability adverts: serving modules' advert.json files
			// ride inside the signed mesh manifest (allows.market_serve).
			if rhizomeMesh != nil {
				rhizomeMesh.SetModuleAdvertProvider(moduleMgr.ModuleAdverts)
			}

			fmt.Printf("%s Rhizome daemon online\n", internal.Logo)
			fmt.Printf("  Name:    %s\n", name)
			fmt.Printf("  Peer ID: %s\n", node.PeerID())
			fmt.Printf("  Workspace: %s\n", workspace)
			fmt.Printf("  Addrs:   %s\n", strings.Join(node.BootstrapAddrs(), ", "))

			if noGateway {
				<-ctx.Done()
				return nil
			}
			return gateway.RunWithMesh(debug, home, internal.GetConfigPath(), allowEmpty, rhizomeMesh, eventBus)
		},
	}

	cmd.Flags().StringArrayVar(&listenAddrs, "listen", []string{"/ip4/0.0.0.0/tcp/0"}, "Multiaddrs to listen on")
	cmd.Flags().StringArrayVar(&bootstrapPeers, "bootstrap", nil, "Bootstrap peer multiaddrs")
	cmd.Flags().BoolVarP(&debug, "debug", "d", false, "Enable debug logging")
	cmd.Flags().
		BoolVarP(&allowEmpty, "allow-empty", "E", false, "Start gateway in limited mode without a default model")
	cmd.Flags().BoolVar(&noDHT, "no-dht", false, "Disable public DHT discovery")
	cmd.Flags().BoolVar(&noGateway, "no-gateway", false, "Do not start the HTTP gateway (useful for testing)")
	cmd.Flags().
		DurationVar(&syncCommitInterval, "sync-commit-interval", 0, "Interval between auto-sync commits (default 1m)")
	cmd.Flags().
		DurationVar(&syncAnnounceInterval, "sync-announce-interval", 0, "Interval between sync announcements (default 1m)")

	return cmd
}

// meshDHTQuerier adapts the mesh's namespaced DHT methods to the module
// bridge's DHTQuerier interface (Provide/FindProviders names).
type meshDHTQuerier struct{ m *mesh.Mesh }

func (q meshDHTQuerier) Provide(ctx context.Context, ns string) error {
	return q.m.DHTProvide(ctx, ns)
}

func (q meshDHTQuerier) FindProviders(
	ctx context.Context, ns string,
) ([]peer.AddrInfo, error) {
	return q.m.DHTFindProviders(ctx, ns)
}
