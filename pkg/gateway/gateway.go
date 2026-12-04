package gateway

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/stpinkie/rhizome/pkg/acp"
	"github.com/stpinkie/rhizome/pkg/agent"
	"github.com/stpinkie/rhizome/pkg/audio/asr"
	"github.com/stpinkie/rhizome/pkg/audio/tts"
	"github.com/stpinkie/rhizome/pkg/bus"
	"github.com/stpinkie/rhizome/pkg/channels"
	_ "github.com/stpinkie/rhizome/pkg/channels/deltachat"
	_ "github.com/stpinkie/rhizome/pkg/channels/dingtalk"
	_ "github.com/stpinkie/rhizome/pkg/channels/discord"
	_ "github.com/stpinkie/rhizome/pkg/channels/feishu"
	_ "github.com/stpinkie/rhizome/pkg/channels/irc"
	_ "github.com/stpinkie/rhizome/pkg/channels/line"
	_ "github.com/stpinkie/rhizome/pkg/channels/maixcam"
	_ "github.com/stpinkie/rhizome/pkg/channels/mqtt"
	_ "github.com/stpinkie/rhizome/pkg/channels/onebot"
	_ "github.com/stpinkie/rhizome/pkg/channels/pico"
	_ "github.com/stpinkie/rhizome/pkg/channels/qq"
	_ "github.com/stpinkie/rhizome/pkg/channels/slack"
	_ "github.com/stpinkie/rhizome/pkg/channels/slack_webhook"
	_ "github.com/stpinkie/rhizome/pkg/channels/teams_webhook"
	_ "github.com/stpinkie/rhizome/pkg/channels/telegram"
	_ "github.com/stpinkie/rhizome/pkg/channels/vk"
	_ "github.com/stpinkie/rhizome/pkg/channels/wecom"
	_ "github.com/stpinkie/rhizome/pkg/channels/weixin"
	_ "github.com/stpinkie/rhizome/pkg/channels/whatsapp"
	_ "github.com/stpinkie/rhizome/pkg/channels/whatsapp_native"
	"github.com/stpinkie/rhizome/pkg/config"
	"github.com/stpinkie/rhizome/pkg/cron"
	"github.com/stpinkie/rhizome/pkg/devices"
	runtimeevents "github.com/stpinkie/rhizome/pkg/events"
	"github.com/stpinkie/rhizome/pkg/health"
	"github.com/stpinkie/rhizome/pkg/heartbeat"
	"github.com/stpinkie/rhizome/pkg/logger"
	"github.com/stpinkie/rhizome/pkg/media"
	"github.com/stpinkie/rhizome/pkg/netbind"
	"github.com/stpinkie/rhizome/pkg/pid"
	"github.com/stpinkie/rhizome/pkg/providers"
	"github.com/stpinkie/rhizome/pkg/rhizome/agentmanifest"
	"github.com/stpinkie/rhizome/pkg/rhizome/agentrpc"
	"github.com/stpinkie/rhizome/pkg/rhizome/attest"
	"github.com/stpinkie/rhizome/pkg/rhizome/mesh"
	"github.com/stpinkie/rhizome/pkg/skills"
	"github.com/stpinkie/rhizome/pkg/state"
	"github.com/stpinkie/rhizome/pkg/tools"
	toolshared "github.com/stpinkie/rhizome/pkg/tools/shared"
	"github.com/stpinkie/rhizome/pkg/web3"
)

const (
	logPath   = "logs"
	panicFile = "gateway_panic.log"
	logFile   = "gateway.log"
)

type services struct {
	CronService         *cron.CronService
	HeartbeatService    *heartbeat.HeartbeatService
	MediaStore          media.MediaStore
	ChannelManager      *channels.Manager
	DeviceService       *devices.Service
	HealthServer        *health.Server
	ACPManager          *acp.ClientManager
	VoiceAgentCancel    context.CancelFunc
	Web3WatchCancel     context.CancelFunc
	Web3ReconcileCancel context.CancelFunc
	manualReloadChan    chan struct{}
	reloading           atomic.Bool
	authToken           string
}

type startupBlockedProvider struct {
	reason string
}

func logChannelVoiceCapabilities(cm *channels.Manager, asrAvailable bool, ttsAvailable bool) {
	if cm == nil {
		return
	}

	names := cm.GetEnabledChannels()
	sort.Strings(names)
	for _, name := range names {
		ch, ok := cm.GetChannel(name)
		if !ok {
			continue
		}
		caps := channels.DetectVoiceCapabilities(name, ch, asrAvailable, ttsAvailable)
		logger.InfoCF("voice", "Channel voice capabilities", map[string]any{
			"channel": name,
			"asr":     caps.ASR,
			"tts":     caps.TTS,
		})
	}
}

func (p *startupBlockedProvider) Chat(
	_ context.Context,
	_ []providers.Message,
	_ []providers.ToolDefinition,
	_ string,
	_ map[string]any,
) (*providers.LLMResponse, error) {
	return nil, fmt.Errorf("%s", p.reason)
}

func (p *startupBlockedProvider) GetDefaultModel() string {
	return ""
}

// Run starts the gateway runtime using the configuration loaded from configPath.
func Run(debug bool, homePath, configPath string, allowEmptyStartup bool) (runErr error) {
	return RunWithMesh(debug, homePath, configPath, allowEmptyStartup, nil, nil)
}

// RunWithMesh starts the gateway with an optional mesh layer for remote
// sub-turn routing and capability exchange.
func RunWithMesh(
	debug bool,
	homePath, configPath string,
	allowEmptyStartup bool,
	rhizomeMesh *mesh.Mesh,
	eventBus runtimeevents.Bus,
) (runErr error) {
	startedAt := time.Now()
	panicPath := filepath.Join(homePath, logPath, panicFile)
	panicFunc, err := logger.InitPanic(panicPath)
	if err != nil {
		return fmt.Errorf("error initializing panic log: %w", err)
	}
	defer panicFunc()

	if err = logger.EnableFileLogging(filepath.Join(homePath, logPath, logFile)); err != nil {
		logger.Fatal(fmt.Sprintf("error enabling file logging: %v", err))
	}
	defer logger.DisableFileLogging()

	if debug {
		logger.SetLevel(logger.DEBUG)
	} else {
		logger.SetLevelFromString(config.ResolveGatewayLogLevel(configPath))
	}
	defer func() {
		if runErr != nil {
			logger.ErrorCF("gateway", "Gateway startup failed", map[string]any{
				"config_path": configPath,
				"error":       runErr.Error(),
				"home_path":   homePath,
				"allow_empty": allowEmptyStartup,
				"debug":       debug,
			})
		}
	}()

	cfg, err := config.LoadConfig(configPath)
	if err != nil {
		return fmt.Errorf("error loading config: %w", err)
	}

	if err = preCheckConfig(cfg); err != nil {
		return fmt.Errorf("config pre-check failed: %w", err)
	}

	if cfg.ACP.Server.Remote {
		// Remote ACP sessions run turns on channel "acp"; inject the
		// process-local channel entry so routing/streaming gates pass.
		acp.InjectChannelConfig(cfg)
	}

	// Debug mode permanently overrides the config log level to DEBUG.
	if debug {
		fmt.Println("🔍 Debug mode enabled")
	} else {
		effectiveLogLevel := config.EffectiveGatewayLogLevel(cfg)
		logger.SetLevelFromString(effectiveLogLevel)
		logger.Infof("Log level set to %q", effectiveLogLevel)
	}

	bindPlan, listenResult, err := openGatewayListeners(cfg.Gateway.Host, cfg.Gateway.Port)
	if err != nil {
		return fmt.Errorf("error opening gateway listeners: %w", err)
	}

	// Enforce singleton: write PID file with generated token.
	pidData, err := pid.WritePidFile(homePath, bindPlan.ProbeHost, cfg.Gateway.Port)
	if err != nil {
		logger.Warnf("write pid file failed: %v", err)
		for _, ln := range listenResult.Listeners {
			_ = ln.Close()
		}
		return fmt.Errorf("singleton check failed: %w", err)
	}
	defer pid.RemovePidFile(homePath)
	closeListeners := true
	defer func() {
		if !closeListeners {
			return
		}
		for _, ln := range listenResult.Listeners {
			_ = ln.Close()
		}
	}()

	provider, modelID, err := createStartupProvider(cfg, allowEmptyStartup)
	if err != nil {
		return fmt.Errorf("error creating provider: %w", err)
	}

	if modelID != "" {
		cfg.Agents.Defaults.ModelName = modelID
	}

	msgBus := bus.NewMessageBus()

	agentLoopOpts := []agent.AgentLoopOption{}
	if eventBus != nil {
		agentLoopOpts = append(agentLoopOpts, agent.WithRuntimeEvents(eventBus))
	}
	if sh := currentSessionHome(); sh != nil {
		agentLoopOpts = append(agentLoopOpts, agent.WithSessionHome(sh))
	}
	agentLoop := agent.NewAgentLoop(cfg, msgBus, provider, agentLoopOpts...)
	mediaStore := media.NewFileMediaStoreWithCleanup(media.MediaCleanerConfig{
		Enabled:  true,
		MaxAge:   config.Global().MediaMaxAge(),
		Interval: config.Global().MediaCleanupInterval(),
	})
	agentLoop.SetMediaStore(mediaStore)
	msgBus.SetEventPublisher(agentLoop.RuntimeEventBus())

	// ACP client: when agents.list entries carry acp bindings, install the
	// process manager as the external runner (mesh dispatch), the acp_run
	// tool invoker, and the middle link of the sub-turn spawner chain
	// (remote → acp → local).
	acpManager := acp.NewClientManager(cfg, agentLoop.GetRegistry)
	if acpManager != nil {
		acpManager.SetMediaStore(mediaStore)
		agentLoop.SetExternalAgentRunner(acpManager.RunRemote)
		agentLoop.SetACPInvoker(acpManager)
	}
	localSpawner := agent.NewSubTurnSpawner(agentLoop)
	spawnerChain := acp.NewSpawner(acpManager, agentLoop.GetRegistry, localSpawner)
	if rhizomeMesh == nil {
		if acpManager != nil {
			agentLoop.SetSubTurnSpawner(spawnerChain)
		}
	}

	if rhizomeMesh != nil {
		if eventBus != nil {
			rhizomeMesh.SetEventBus(eventBus)
		}
		local := spawnerChain
		rhizomeMesh.SetAgentLister(func() []string {
			return agentLoop.GetRegistry().ListAgentIDs()
		})
		// Per-agent identity manifests (AIEOS-style): signed by the node key,
		// embedded into capability announcements, and persisted under
		// <workspace>/agents/ so they sync to peers alongside other state.
		// Revision counters live outside the synced workspace — manifests
		// and tombstones sync, counters must not.
		manifestDir := filepath.Join(cfg.WorkspacePath(), "agents")
		revisionStore := agentmanifest.NewRevisionStore(
			filepath.Join(config.GetHome(), "agent-manifest-revisions.json"))
		rhizomeMesh.SetAgentManifestSource(func() []agentmanifest.Input {
			registry := agentLoop.GetRegistry()
			var out []agentmanifest.Input
			// Revoked agents are not re-announced: the tombstone file is the
			// durable record and receivers drop manifests at or below its
			// revision. Removing the tombstone un-revokes on the next emit.
			revocations := agentmanifest.LoadRevocations(manifestDir)
			ourPeer := rhizomeMesh.PeerIDString()
			for _, id := range registry.ListAgentIDs() {
				inst, ok := registry.GetAgent(id)
				if !ok || inst == nil {
					continue
				}
				revoked := false
				for i := range revocations {
					r := &revocations[i]
					if r.AgentID == id && r.PeerID == ourPeer &&
						r.Revision >= revisionStore.Current(id) {
						revoked = true
						break
					}
				}
				if revoked {
					continue
				}
				in := agentmanifest.Input{
					AgentID: inst.ID,
					Name:    inst.Name,
					Models:  append([]string{inst.Model}, inst.Fallbacks...),
					Skills:  append([]string(nil), inst.SkillsFilter...),
					Claims:  manifestClaims(cfg, inst),
				}
				// Evolved-skill summary: count + digest only — peers learn
				// that evolution produced skills, never which ones.
				in.EvolvedSkills = agentmanifest.EvolvedSkillSummaryFor(
					skills.EvolvedSkillNames(inst.Workspace))
				if d, ok := registry.GetAgentDescriptor(inst.ID); ok && d != nil {
					in.Persona = d.Description
					if in.Name == "" {
						in.Name = d.Name
					}
				}
				out = append(out, in)
			}
			return out
		})
		rhizomeMesh.SetManifestSink(func(mf agentmanifest.Manifest) {
			if err := mf.SaveTo(manifestDir); err != nil {
				logger.WarnCF("mesh", "failed to persist agent manifest", map[string]any{
					"agent_id": mf.AgentID,
					"error":    err.Error(),
				})
			}
		})
		rhizomeMesh.SetManifestRevisionStore(revisionStore)
		rhizomeMesh.SetManifestRevocationSource(func() []agentmanifest.Revocation {
			return agentmanifest.LoadRevocations(manifestDir)
		})
		// Attestation receipts (Track 165): bounded JSONL trail under the
		// synced agents/ dir; contents ride capability announces.
		rhizomeMesh.SetAttestStore(attest.NewStore(
			filepath.Join(manifestDir, "attestations"), cfg.Mesh.AttestMax))
		// The media store lets the mesh register fetched attachments and
		// resolve result artifacts for remote tasks.
		rhizomeMesh.SetMediaStore(mediaStore)
		rhizomeMesh.SetRunFunc(
			func(ctx context.Context, req agentrpc.Request) (*toolshared.ToolResult, *toolshared.RemoteUsage, error) {
				var toolNames []string
				for _, t := range req.Tools {
					if strings.TrimSpace(t.Name) != "" {
						toolNames = append(toolNames, t.Name)
					}
				}
				dreq := agent.RemoteDispatchRequest{
					AgentID:    req.TargetAgentID,
					Model:      req.Model,
					Tools:      toolNames,
					Prompt:     req.SystemPrompt,
					Media:      req.Media,
					SessionKey: "mesh-" + req.CorrelationID,
					SenderID:   "mesh",
				}
				var usage toolshared.RemoteUsage
				if req.WantUsage {
					dreq.UsageSink = &usage
				}
				resp, mediaRefs, pErr := agentLoop.ProcessRemoteDispatch(ctx, dreq)
				if pErr != nil {
					return nil, nil, pErr
				}
				result := toolshared.NewToolResult(resp)
				result.Media = mediaRefs
				if !req.WantUsage || usage == (toolshared.RemoteUsage{}) {
					// Unnegotiated, or negotiated but unmetered (e.g. the target
					// is an external ACP agent — no local LLM calls to sum).
					return result, nil, nil
				}
				return result, &usage, nil
			},
		)
		remoteSpawner := mesh.NewRemoteSpawner(rhizomeMesh, local)
		remoteSpawner.SetLocalAgentChecker(func(id string) bool {
			_, ok := agentLoop.GetRegistry().GetAgent(id)
			return ok
		})
		agentLoop.SetSubTurnSpawner(remoteSpawner)

		// acp.remote: agents.list[].acp.remote bindings dial the peer over
		// /rhizome/acp/1.0.0 through the trust-gated dialer.
		if acpManager != nil {
			acpManager.SetRemoteDialer(remoteACPDialer(rhizomeMesh))
		}
		// acp.server.remote: serve ACP to trusted peers on the same protocol.
		if cfg.ACP.Server.Remote {
			remoteMux, err := startRemoteACP(cfg, homePath, agentLoop, msgBus, mediaStore, rhizomeMesh)
			if err != nil {
				logger.WarnCF("acp", "remote ACP serving failed to start",
					map[string]any{"error": err.Error()})
			} else {
				defer func() {
					msgBus.RemoveStreamDelegate(remoteMux)
					remoteMux.Close()
				}()
			}
		}

		if sw := currentSwarm(); sw != nil {
			wireSwarm(sw, rhizomeMesh, agentLoop, cfg)
		}
	}
	publishGatewayEvent(agentLoop, runtimeevents.KindGatewayStart, startedAt, nil)

	fmt.Println("\n📦 Agent Status:")
	startupStatus := collectGatewayStartupStatus(agentLoop.GetStartupInfo())
	fmt.Printf("  • Tools: %d loaded\n", startupStatus.toolsCount)
	fmt.Printf("  • Skills: %d/%d available\n", startupStatus.skillsAvailable, startupStatus.skillsTotal)

	logger.InfoCF("agent", "Agent initialized", startupStatus.logFields)

	runningServices, err := setupAndStartServices(
		cfg,
		agentLoop,
		msgBus,
		pidData.Token,
		homePath,
		configPath,
		rhizomeMesh,
		listenResult,
	)
	if err != nil {
		if acpManager != nil {
			acpManager.Close()
		}
		return err
	}
	runningServices.ACPManager = acpManager
	// All services (channels + shared HTTP server) are up; mark the health
	// server ready so GET /ready reports "ready". The health endpoints are
	// mounted on the shared gateway mux, so Health.Server.Start() (which would
	// otherwise set this) is never called — we flip the flag explicitly here.
	runningServices.HealthServer.SetReady(true)
	publishGatewayEvent(agentLoop, runtimeevents.KindGatewayReady, startedAt, nil)
	closeListeners = false

	// Setup manual reload channel for /reload endpoint
	manualReloadChan := make(chan struct{}, 1)
	runningServices.manualReloadChan = manualReloadChan
	reloadTrigger := func() error {
		if !runningServices.reloading.CompareAndSwap(false, true) {
			return fmt.Errorf("reload already in progress")
		}
		select {
		case manualReloadChan <- struct{}{}:
			return nil
		default:
			// Should not happen, but reset flag if channel is full
			runningServices.reloading.Store(false)
			return fmt.Errorf("reload already queued")
		}
	}
	runningServices.HealthServer.SetReloadFunc(reloadTrigger)
	agentLoop.SetReloadFunc(reloadTrigger)

	for _, bindHost := range listenResult.BindHosts {
		fmt.Printf("✓ Gateway started on %s\n", net.JoinHostPort(bindHost, strconv.Itoa(cfg.Gateway.Port)))
	}
	fmt.Println("Press Ctrl+C to stop")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go agentLoop.Run(ctx)

	var configReloadChan <-chan *config.Config
	stopWatch := func() {}
	if cfg.Gateway.HotReload {
		configReloadChan, stopWatch = setupConfigWatcherPolling(configPath, debug)
		logger.Info("Config hot reload enabled")
	}
	defer stopWatch()

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)

	for {
		select {
		case <-sigChan:
			logger.Info("Shutting down...")
			shutdownGateway(runningServices, agentLoop, provider, msgBus, true)
			return nil
		case newCfg := <-configReloadChan:
			if !runningServices.reloading.CompareAndSwap(false, true) {
				logger.Warn("Config reload skipped: another reload is in progress")
				continue
			}
			err := executeReload(ctx, agentLoop, newCfg, &provider, runningServices, msgBus, allowEmptyStartup, debug)
			if err != nil {
				logger.Errorf("Config reload failed: %v", err)
			}
		case <-manualReloadChan:
			logger.Info("Manual reload triggered via /reload endpoint")
			newCfg, err := config.LoadConfig(configPath)
			if err != nil {
				logger.Errorf("Error loading config for manual reload: %v", err)
				runningServices.reloading.Store(false)
				continue
			}
			if err = newCfg.ValidateModelList(); err != nil {
				logger.Errorf("Config validation failed: %v", err)
				runningServices.reloading.Store(false)
				continue
			}
			err = executeReload(ctx, agentLoop, newCfg, &provider, runningServices, msgBus, allowEmptyStartup, debug)
			if err != nil {
				logger.Errorf("Manual reload failed: %v", err)
			} else {
				logger.Info("Manual reload completed successfully")
			}
		}
	}
}

func preCheckConfig(cfg *config.Config) error {
	if cfg.Gateway.Port <= 0 || cfg.Gateway.Port > 65535 {
		return fmt.Errorf("invalid gateway port: %d, port must be between 1 and 65535", cfg.Gateway.Port)
	}
	return nil
}

type gatewayStartupStatus struct {
	toolsCount      int
	skillsAvailable int
	skillsTotal     int
	logFields       map[string]any
}

func collectGatewayStartupStatus(startupInfo map[string]any) gatewayStartupStatus {
	status := gatewayStartupStatus{logFields: map[string]any{}}

	if toolsInfo, ok := startupInfo["tools"].(map[string]any); ok {
		if count, ok := startupInfoInt(toolsInfo["count"]); ok {
			status.toolsCount = count
			status.logFields["tools_count"] = count
		}
	}

	if skillsInfo, ok := startupInfo["skills"].(map[string]any); ok {
		if total, ok := startupInfoInt(skillsInfo["total"]); ok {
			status.skillsTotal = total
			status.logFields["skills_total"] = total
		}
		if available, ok := startupInfoInt(skillsInfo["available"]); ok {
			status.skillsAvailable = available
			status.logFields["skills_available"] = available
		}
	}

	return status
}

func startupInfoInt(value any) (int, bool) {
	switch v := value.(type) {
	case int:
		return v, true
	case int32:
		return int(v), true
	case int64:
		return int(v), true
	case float32:
		return int(v), true
	case float64:
		return int(v), true
	default:
		return 0, false
	}
}

func executeReload(
	ctx context.Context,
	agentLoop *agent.AgentLoop,
	newCfg *config.Config,
	provider *providers.LLMProvider,
	runningServices *services,
	msgBus *bus.MessageBus,
	allowEmptyStartup bool,
	debug bool,
) (err error) {
	startedAt := time.Now()
	publishGatewayEvent(agentLoop, runtimeevents.KindGatewayReloadStarted, startedAt, nil)
	defer runningServices.reloading.Store(false)
	defer func() {
		if err != nil {
			publishGatewayEvent(agentLoop, runtimeevents.KindGatewayReloadFailed, startedAt, err)
			return
		}
		publishGatewayEvent(agentLoop, runtimeevents.KindGatewayReloadCompleted, startedAt, nil)
	}()

	err = handleConfigReload(ctx, agentLoop, newCfg, provider, runningServices, msgBus, allowEmptyStartup, debug)
	return err
}

func createStartupProvider(
	cfg *config.Config,
	allowEmptyStartup bool,
) (providers.LLMProvider, string, error) {
	modelName := cfg.Agents.Defaults.GetModelName()
	if modelName == "" && allowEmptyStartup {
		reason := "no default model configured; gateway started in limited mode"
		fmt.Printf("⚠ Warning: %s\n", reason)
		logger.WarnCF("gateway", "Gateway started without default model", map[string]any{
			"limited_mode": true,
		})
		return &startupBlockedProvider{reason: reason}, "", nil
	}

	provider, modelID, err := providers.CreateProvider(cfg)
	if err != nil {
		return nil, "", err
	}
	return provider, modelID, nil
}

func setupAndStartServices(
	cfg *config.Config,
	agentLoop *agent.AgentLoop,
	msgBus *bus.MessageBus,
	authToken string,
	homePath string,
	configPath string,
	rhizomeMesh *mesh.Mesh,
	listenResult netbind.OpenResult,
) (*services, error) {
	runningServices := &services{}

	execTimeout := config.Global().ToolCronExecTimeout()
	var err error
	runningServices.CronService, err = setupCronTool(
		agentLoop,
		msgBus,
		cfg.WorkspacePath(),
		cfg.Agents.Defaults.RestrictToWorkspace,
		execTimeout,
		cfg,
	)
	if err != nil {
		return nil, fmt.Errorf("error setting up cron service: %w", err)
	}
	if err = runningServices.CronService.Start(); err != nil {
		return nil, fmt.Errorf("error starting cron service: %w", err)
	}
	fmt.Println("✓ Cron service started")

	runningServices.HeartbeatService = heartbeat.NewHeartbeatService(
		cfg.WorkspacePath(),
		cfg.Heartbeat.Interval,
		cfg.Heartbeat.Enabled,
	)
	runningServices.HeartbeatService.SetBus(msgBus)
	runningServices.HeartbeatService.SetHandler(createHeartbeatHandler(agentLoop))
	if err = runningServices.HeartbeatService.Start(); err != nil {
		return nil, fmt.Errorf("error starting heartbeat service: %w", err)
	}
	fmt.Println("✓ Heartbeat service started")

	runningServices.MediaStore = media.NewFileMediaStoreWithCleanup(media.MediaCleanerConfig{
		Enabled:  config.Global().Tools.MediaCleanup.Enabled,
		MaxAge:   config.Global().MediaMaxAge(),
		Interval: config.Global().MediaCleanupInterval(),
	})
	if fms, ok := runningServices.MediaStore.(*media.FileMediaStore); ok {
		fms.Start()
	}

	runningServices.ChannelManager, err = channels.NewManager(
		cfg,
		msgBus,
		runningServices.MediaStore,
		channels.WithRuntimeEvents(agentLoop.RuntimeEventBus()),
	)
	if err != nil {
		if fms, ok := runningServices.MediaStore.(*media.FileMediaStore); ok {
			fms.Stop()
		}
		return nil, fmt.Errorf("error creating channel manager: %w", err)
	}

	agentLoop.SetChannelManager(runningServices.ChannelManager)
	agentLoop.SetMediaStore(runningServices.MediaStore)

	transcriber := asr.DetectTranscriber(cfg)
	if transcriber != nil {
		agentLoop.SetTranscriber(transcriber)
		logger.InfoCF("voice", "Transcription enabled (agent-level)", map[string]any{"provider": transcriber.Name()})
	}

	ttsAvailable := tts.DetectTTS(cfg) != nil

	enabledChannels := runningServices.ChannelManager.GetEnabledChannels()
	if len(enabledChannels) > 0 {
		fmt.Printf("✓ Channels enabled: %s\n", enabledChannels)
	} else {
		fmt.Println("⚠ Warning: No channels enabled")
	}

	runningServices.authToken = authToken
	runningServices.HealthServer = health.NewServer(listenResult.ProbeHost, cfg.Gateway.Port, authToken)

	var listenAddr string
	if len(listenResult.Listeners) > 0 {
		listenAddr = listenResult.Listeners[0].Addr().String()
	} else {
		listenAddr = net.JoinHostPort(listenResult.ProbeHost, strconv.Itoa(cfg.Gateway.Port))
	}
	runningServices.ChannelManager.SetupHTTPServerListeners(
		listenResult.Listeners,
		listenAddr,
		runningServices.HealthServer,
	)

	if err = runningServices.ChannelManager.RegisterHTTPHandler(
		"/network/status",
		newNetworkStatusHandler(rhizomeMesh, authToken, homePath, configPath),
	); err != nil {
		return nil, fmt.Errorf("error registering network status handler: %w", err)
	}

	if err = runningServices.ChannelManager.RegisterHTTPHandler(
		"/network/saved-peers",
		newNetworkSavedPeersHandler(rhizomeMesh, authToken, configPath),
	); err != nil {
		return nil, fmt.Errorf("error registering network saved peers handler: %w", err)
	}

	if err = runningServices.ChannelManager.RegisterHTTPHandler(
		"/network/tasks",
		newNetworkTasksHandler(rhizomeMesh, authToken),
	); err != nil {
		return nil, fmt.Errorf("error registering network tasks handler: %w", err)
	}

	if err = runningServices.ChannelManager.RegisterHTTPHandler(
		"/network/audit",
		newNetworkAuditHandler(authToken, homePath),
	); err != nil {
		return nil, fmt.Errorf("error registering network audit handler: %w", err)
	}

	if err = runningServices.ChannelManager.RegisterHTTPHandler(
		"/network/tasks/events",
		newNetworkTaskEventsHandler(rhizomeMesh, authToken),
	); err != nil {
		return nil, fmt.Errorf("error registering network task events handler: %w", err)
	}

	if err = runningServices.ChannelManager.RegisterHTTPHandler(
		"/network/activity",
		newNetworkActivityHandler(rhizomeMesh, authToken),
	); err != nil {
		return nil, fmt.Errorf("error registering network activity handler: %w", err)
	}

	manifestDir := filepath.Join(cfg.WorkspacePath(), "agents")
	manifestsHandler := newNetworkManifestsHandler(rhizomeMesh, authToken, manifestDir)
	for _, pattern := range []string{
		"/network/manifests",
		"/network/manifests/revoke",
		"/network/manifests/verify",
	} {
		if err = runningServices.ChannelManager.RegisterHTTPHandler(
			pattern, manifestsHandler,
		); err != nil {
			return nil, fmt.Errorf("error registering network manifests handler: %w", err)
		}
	}

	attestHandler := newNetworkAttestHandler(rhizomeMesh, authToken)
	for _, pattern := range []string{
		"/network/attest",
		"/network/attest/show",
		"/network/attest/verify",
		"/network/attest/endorse",
	} {
		if err = runningServices.ChannelManager.RegisterHTTPHandler(
			pattern, attestHandler,
		); err != nil {
			return nil, fmt.Errorf("error registering network attest handler: %w", err)
		}
	}

	if err = runningServices.ChannelManager.RegisterHTTPHandler(
		"/network/trace",
		newNetworkTraceHandler(rhizomeMesh, authToken),
	); err != nil {
		return nil, fmt.Errorf("error registering network trace handler: %w", err)
	}

	if err = runningServices.ChannelManager.RegisterHTTPHandler(
		"/network/events",
		newNetworkEventsHandler(rhizomeMesh, authToken),
	); err != nil {
		return nil, fmt.Errorf("error registering network events handler: %w", err)
	}

	swarmsHandler := newNetworkSwarmsHandler(authToken, configPath)
	if err = runningServices.ChannelManager.RegisterHTTPHandler(
		"/network/swarms",
		swarmsHandler,
	); err != nil {
		return nil, fmt.Errorf("error registering network swarms handler: %w", err)
	}

	if err = runningServices.ChannelManager.RegisterHTTPHandler(
		"/network/swarms/",
		swarmsHandler,
	); err != nil {
		return nil, fmt.Errorf("error registering network swarm sub-resource handler: %w", err)
	}

	if err = runningServices.ChannelManager.RegisterHTTPHandler(
		"/network/swarms/events",
		newNetworkSwarmEventsHandler(authToken),
	); err != nil {
		return nil, fmt.Errorf("error registering network swarm events handler: %w", err)
	}

	pairHandler := newNetworkPairHandler(authToken)
	for _, path := range []string{"/network/pair", "/network/pair/"} {
		if err = runningServices.ChannelManager.RegisterHTTPHandler(path, pairHandler); err != nil {
			return nil, fmt.Errorf("error registering network pair handler %s: %w", path, err)
		}
	}

	skillsHandler := newNetworkSkillsHandler(rhizomeMesh, authToken)
	for _, path := range []string{"/network/skills", "/network/skills/"} {
		if err = runningServices.ChannelManager.RegisterHTTPHandler(path, skillsHandler); err != nil {
			return nil, fmt.Errorf("error registering network skills handler %s: %w", path, err)
		}
	}

	sessionHomeHandler := newNetworkSessionHomeHandler(authToken)
	for _, path := range []string{"/network/session-home", "/network/session-home/"} {
		if err = runningServices.ChannelManager.RegisterHTTPHandler(path, sessionHomeHandler); err != nil {
			return nil, fmt.Errorf("error registering network session-home handler %s: %w", path, err)
		}
	}

	econHandler := newNetworkEconomyHandler(rhizomeMesh, authToken)
	for _, path := range []string{"/network/economy", "/network/economy/"} {
		if err = runningServices.ChannelManager.RegisterHTTPHandler(path, econHandler); err != nil {
			return nil, fmt.Errorf("error registering network economy handler %s: %w", path, err)
		}
	}

	modHandler := newModuleHandler(authToken)
	for _, path := range []string{"/modules", "/modules/"} {
		if err = runningServices.ChannelManager.RegisterHTTPHandler(path, modHandler); err != nil {
			return nil, fmt.Errorf("error registering module handler %s: %w", path, err)
		}
	}

	web3Handler := newWeb3Handler(authToken, cfg, homePath, agentLoop.RuntimeEventBus())
	for _, path := range []string{"/web3", "/web3/"} {
		if err = runningServices.ChannelManager.RegisterHTTPHandler(path, web3Handler); err != nil {
			return nil, fmt.Errorf("error registering web3 handler %s: %w", path, err)
		}
	}

	evolutionHdl := newEvolutionHandler(agentLoop, cfg, authToken, rhizomeMesh)
	for _, path := range []string{"/evolution", "/evolution/"} {
		if err = runningServices.ChannelManager.RegisterHTTPHandler(path, evolutionHdl); err != nil {
			return nil, fmt.Errorf("error registering evolution handler %s: %w", path, err)
		}
	}

	// Log watches poll eth_getLogs into web3.event runtime events, and the
	// pending-tx reconciler sweeps broadcast entries — both need the
	// signing stack's shared pending store, so the stack opens whenever
	// web3 is enabled (watches only run when configured).
	if cfg.Tools.Web3.Enabled {
		stack, werr := web3.OpenSigningStack(homePath, &cfg.Tools.Web3.Signing)
		if werr == nil {
			bus := agentLoop.RuntimeEventBus()
			runner := web3.NewWatchRunner(
				web3.NewProvider(cfg), stack.Registry, cfg.Tools.Web3.Watches,
				web3.WalletDir(homePath), cfg.Tools.Web3.GetMaxLogRange(),
				cfg.Tools.Web3.WatchConfirmations,
				func(kind string, attrs map[string]any) {
					if bus == nil {
						return
					}
					bus.PublishNonBlocking(runtimeevents.Event{
						Kind:     runtimeevents.Kind(kind),
						Source:   runtimeevents.Source{Component: "web3"},
						Severity: runtimeevents.SeverityInfo,
						Attrs:    attrs,
					})
				})
			var watchCtx context.Context
			var watchCancel context.CancelFunc
			if runner.Len() > 0 {
				watchCtx, watchCancel = context.WithCancel(context.Background())
				runningServices.Web3WatchCancel = watchCancel
				go runner.Run(watchCtx)
				logger.InfoCF("web3", "log watches started",
					map[string]any{"count": runner.Len()})
			}
			// Reconcile broadcast txs: confirm receipts and resubmit
			// dropped mempool entries with identical signed bytes. Own
			// cancel so the sweep stops even with no watches configured.
			reconcileCtx, reconcileCancel := context.WithCancel(context.Background())
			runningServices.Web3ReconcileCancel = reconcileCancel
			go web3.NewPendingReconciler(
				stack.Pending, web3.NewProvider(cfg)).Run(reconcileCtx)
		}
	}

	if err = runningServices.ChannelManager.StartAll(context.Background()); err != nil {
		return nil, fmt.Errorf("error starting channels: %w", err)
	}

	logChannelVoiceCapabilities(runningServices.ChannelManager, transcriber != nil, ttsAvailable)

	if transcriber != nil {
		// Start Voice Agent Orchestrator after channels are ready.
		vaCtx, vaCancel := context.WithCancel(context.Background())
		runningServices.VoiceAgentCancel = vaCancel
		voiceAgent := asr.NewAgent(msgBus, transcriber)
		voiceAgent.Start(vaCtx)
	}

	healthAddr := net.JoinHostPort(listenResult.ProbeHost, strconv.Itoa(cfg.Gateway.Port))
	fmt.Printf(
		"✓ Health endpoints available at http://%s/health, /ready and /reload (POST)\n",
		healthAddr,
	)

	stateManager := state.NewManager(cfg.WorkspacePath())
	runningServices.DeviceService = devices.NewService(devices.Config{
		Enabled:    cfg.Devices.Enabled,
		MonitorUSB: cfg.Devices.MonitorUSB,
	}, stateManager)
	runningServices.DeviceService.SetBus(msgBus)
	if err = runningServices.DeviceService.Start(context.Background()); err != nil {
		logger.ErrorCF("device", "Error starting device service", map[string]any{"error": err.Error()})
	} else if cfg.Devices.Enabled {
		fmt.Println("✓ Device event service started")
	}

	return runningServices, nil
}

func stopAndCleanupServices(runningServices *services, shutdownTimeout time.Duration, isReload bool) {
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer shutdownCancel()

	// reload should not stop channel manager
	if !isReload && runningServices.ChannelManager != nil {
		runningServices.ChannelManager.StopAll(shutdownCtx)
	}
	if runningServices.VoiceAgentCancel != nil {
		runningServices.VoiceAgentCancel()
	}
	if runningServices.Web3WatchCancel != nil {
		runningServices.Web3WatchCancel()
	}
	if runningServices.Web3ReconcileCancel != nil {
		runningServices.Web3ReconcileCancel()
	}
	if runningServices.DeviceService != nil {
		runningServices.DeviceService.Stop()
	}
	if runningServices.HeartbeatService != nil {
		runningServices.HeartbeatService.Stop()
	}
	if runningServices.CronService != nil {
		runningServices.CronService.Stop()
	}
	if runningServices.MediaStore != nil {
		if fms, ok := runningServices.MediaStore.(*media.FileMediaStore); ok {
			fms.Stop()
		}
	}
	if runningServices.ACPManager != nil {
		runningServices.ACPManager.Close()
	}
}

func shutdownGateway(
	runningServices *services,
	agentLoop *agent.AgentLoop,
	provider providers.LLMProvider,
	msgBus *bus.MessageBus,
	fullShutdown bool,
) {
	publishGatewayEvent(agentLoop, runtimeevents.KindGatewayShutdown, time.Time{}, nil)

	if cp, ok := provider.(providers.StatefulProvider); ok && fullShutdown {
		cp.Close()
	}

	stopAndCleanupServices(runningServices, config.Global().GatewayGracefulShutdown(), false)

	if fullShutdown && msgBus != nil {
		msgBus.Close()
	}

	agentLoop.Stop()
	agentLoop.Close()

	logger.Info("✓ Gateway stopped")
}

func handleConfigReload(
	ctx context.Context,
	al *agent.AgentLoop,
	newCfg *config.Config,
	providerRef *providers.LLMProvider,
	runningServices *services,
	msgBus *bus.MessageBus,
	allowEmptyStartup bool,
	debug bool,
) error {
	logger.Info("🔄 Config file changed, reloading...")

	newModel := newCfg.Agents.Defaults.ModelName

	logger.Infof(" New model is '%s', recreating provider...", newModel)

	logger.Info("  Stopping all services...")
	stopAndCleanupServices(runningServices, config.Global().GatewayServiceShutdown(), true)

	newProvider, newModelID, err := createStartupProvider(newCfg, allowEmptyStartup)
	if err != nil {
		logger.Errorf("  ⚠ Error creating new provider: %v", err)
		logger.Warn("  Attempting to restart services with old provider and config...")
		if restartErr := restartServices(al, runningServices, msgBus); restartErr != nil {
			logger.Errorf("  ⚠ Failed to restart services: %v", restartErr)
		}
		return fmt.Errorf("error creating new provider: %w", err)
	}

	if newModelID != "" {
		newCfg.Agents.Defaults.ModelName = newModelID
	}

	reloadCtx, reloadCancel := context.WithTimeout(context.Background(), config.Global().GatewayProviderReload())
	defer reloadCancel()

	if err := al.ReloadProviderAndConfig(reloadCtx, newProvider, newCfg); err != nil {
		logger.Errorf("  ⚠ Error reloading agent loop: %v", err)
		if cp, ok := newProvider.(providers.StatefulProvider); ok {
			cp.Close()
		}
		logger.Warn("  Attempting to restart services with old provider and config...")
		if restartErr := restartServices(al, runningServices, msgBus); restartErr != nil {
			logger.Errorf("  ⚠ Failed to restart services: %v", restartErr)
		}
		return fmt.Errorf("error reloading agent loop: %w", err)
	}

	*providerRef = newProvider

	logger.Info("  Restarting all services with new configuration...")
	if err := restartServices(al, runningServices, msgBus); err != nil {
		logger.Errorf("  ⚠ Error restarting services: %v", err)
		return fmt.Errorf("error restarting services: %w", err)
	}

	logger.Info("  ✓ Provider, configuration, and services reloaded successfully (thread-safe)")

	// Debug mode permanently overrides the config log level to DEBUG.
	if !debug {
		// Update log level last so that reload-related info/warn logs above are not suppressed.
		effectiveLogLevel := config.EffectiveGatewayLogLevel(newCfg)
		logger.SetLevelFromString(effectiveLogLevel)
		logger.Infof("Log level changing from current to %q", effectiveLogLevel)
	}

	return nil
}

func restartServices(
	al *agent.AgentLoop,
	runningServices *services,
	msgBus *bus.MessageBus,
) error {
	cfg := al.GetConfig()

	execTimeout := config.Global().ToolCronExecTimeout()
	var err error
	runningServices.CronService, err = setupCronTool(
		al,
		msgBus,
		cfg.WorkspacePath(),
		cfg.Agents.Defaults.RestrictToWorkspace,
		execTimeout,
		cfg,
	)
	if err != nil {
		return fmt.Errorf("error restarting cron service: %w", err)
	}
	if err = runningServices.CronService.Start(); err != nil {
		return fmt.Errorf("error restarting cron service: %w", err)
	}
	fmt.Println("  ✓ Cron service restarted")

	runningServices.HeartbeatService = heartbeat.NewHeartbeatService(
		cfg.WorkspacePath(),
		cfg.Heartbeat.Interval,
		cfg.Heartbeat.Enabled,
	)
	runningServices.HeartbeatService.SetBus(msgBus)
	runningServices.HeartbeatService.SetHandler(createHeartbeatHandler(al))
	if err = runningServices.HeartbeatService.Start(); err != nil {
		return fmt.Errorf("error restarting heartbeat service: %w", err)
	}
	fmt.Println("  ✓ Heartbeat service restarted")

	runningServices.MediaStore = media.NewFileMediaStoreWithCleanup(media.MediaCleanerConfig{
		Enabled:  config.Global().Tools.MediaCleanup.Enabled,
		MaxAge:   config.Global().MediaMaxAge(),
		Interval: config.Global().MediaCleanupInterval(),
	})
	if fms, ok := runningServices.MediaStore.(*media.FileMediaStore); ok {
		fms.Start()
	}
	if runningServices.ChannelManager != nil {
		runningServices.ChannelManager.SetMediaStore(runningServices.MediaStore)
	}
	al.SetMediaStore(runningServices.MediaStore)

	al.SetChannelManager(runningServices.ChannelManager)

	if err = runningServices.ChannelManager.Reload(context.Background(), cfg); err != nil {
		return fmt.Errorf("error reload channels: %w", err)
	}
	fmt.Println("  ✓ Channels restarted.")

	enabledChannels := runningServices.ChannelManager.GetEnabledChannels()
	if len(enabledChannels) > 0 {
		fmt.Printf("  ✓ Channels enabled: %s\n", enabledChannels)
	} else {
		fmt.Println("  ⚠ Warning: No channels enabled")
	}

	stateManager := state.NewManager(cfg.WorkspacePath())
	runningServices.DeviceService = devices.NewService(devices.Config{
		Enabled:    cfg.Devices.Enabled,
		MonitorUSB: cfg.Devices.MonitorUSB,
	}, stateManager)
	runningServices.DeviceService.SetBus(msgBus)
	if err := runningServices.DeviceService.Start(context.Background()); err != nil {
		logger.WarnCF("device", "Failed to restart device service", map[string]any{"error": err.Error()})
	} else if cfg.Devices.Enabled {
		fmt.Println("  ✓ Device event service restarted")
	}

	transcriber := asr.DetectTranscriber(cfg)
	al.SetTranscriber(transcriber)
	if transcriber != nil {
		logger.InfoCF("voice", "Transcription re-enabled (agent-level)", map[string]any{"provider": transcriber.Name()})

		// Start Voice Agent Orchestrator on reload
		vaCtx, vaCancel := context.WithCancel(context.Background())
		runningServices.VoiceAgentCancel = vaCancel
		voiceAgent := asr.NewAgent(msgBus, transcriber)
		voiceAgent.Start(vaCtx)
	} else {
		logger.InfoCF("voice", "Transcription disabled", nil)
	}

	ttsAvailable := tts.DetectTTS(cfg) != nil
	logChannelVoiceCapabilities(runningServices.ChannelManager, transcriber != nil, ttsAvailable)
	// NOTE: PID file is written once at startup and not updated on reload.
	// Changing the gateway listen address requires a full restart.

	return nil
}

func setupConfigWatcherPolling(configPath string, debug bool) (chan *config.Config, func()) {
	configChan := make(chan *config.Config, 1)
	stop := make(chan struct{})
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()

		lastModTime := getFileModTime(configPath)
		lastSize := getFileSize(configPath)

		ticker := time.NewTicker(config.Global().GatewayConfigReloadInterval())
		defer ticker.Stop()

		for {
			select {
			case <-ticker.C:
				currentModTime := getFileModTime(configPath)
				currentSize := getFileSize(configPath)

				if currentModTime.After(lastModTime) || currentSize != lastSize {
					if debug {
						logger.Debugf("🔍 Config file change detected")
					}

					time.Sleep(config.Global().GatewayConfigReloadDebounce())

					lastModTime = currentModTime
					lastSize = currentSize

					newCfg, err := config.LoadConfig(configPath)
					if err != nil {
						logger.Errorf("⚠ Error loading new config: %v", err)
						logger.Warn("  Using previous valid config")
						continue
					}

					if err := newCfg.ValidateModelList(); err != nil {
						logger.Errorf("  ⚠ New config validation failed: %v", err)
						logger.Warn("  Using previous valid config")
						continue
					}

					logger.Info("✓ Config file validated and loaded")

					select {
					case configChan <- newCfg:
					default:
						logger.Warn("⚠ Previous config reload still in progress, skipping")
					}
				}
			case <-stop:
				return
			}
		}
	}()

	stopFunc := func() {
		close(stop)
		wg.Wait()
	}

	return configChan, stopFunc
}

func getFileModTime(path string) time.Time {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

func getFileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

func setupCronTool(
	agentLoop *agent.AgentLoop,
	msgBus *bus.MessageBus,
	workspace string,
	restrict bool,
	execTimeout time.Duration,
	cfg *config.Config,
) (*cron.CronService, error) {
	cronStorePath := filepath.Join(workspace, "cron", "jobs.json")

	cronService := cron.NewCronService(cronStorePath, nil)

	var cronTool *tools.CronTool
	if cfg.Tools.IsToolEnabled("cron") {
		var err error
		cronTool, err = tools.NewCronTool(cronService, agentLoop, msgBus, workspace, restrict, execTimeout, cfg)
		if err != nil {
			return nil, fmt.Errorf("critical error during CronTool initialization: %w", err)
		}

		agentLoop.RegisterTool(cronTool)
	}

	if cronTool != nil {
		cronService.SetOnJob(func(job *cron.CronJob) (string, error) {
			result := cronTool.ExecuteJob(context.Background(), job)
			return result, nil
		})
	}

	return cronService, nil
}

func createHeartbeatHandler(agentLoop *agent.AgentLoop) func(prompt, channel, chatID string) *tools.ToolResult {
	return func(prompt, channel, chatID string) *tools.ToolResult {
		if channel == "" || chatID == "" {
			channel, chatID = "cli", "direct"
		}

		response, err := agentLoop.ProcessHeartbeat(context.Background(), prompt, channel, chatID)
		if err != nil {
			return tools.ErrorResult(fmt.Sprintf("Heartbeat error: %v", err))
		}
		if response == "HEARTBEAT_OK" {
			return tools.SilentResult("Heartbeat OK")
		}
		return tools.SilentResult(response)
	}
}
