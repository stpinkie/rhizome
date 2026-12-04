package mesh

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p/core/host"
	libnet "github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"
	"golang.org/x/time/rate"

	"github.com/stpinkie/rhizome/pkg/config"
	runtimeevents "github.com/stpinkie/rhizome/pkg/events"
	"github.com/stpinkie/rhizome/pkg/logger"
	"github.com/stpinkie/rhizome/pkg/media"
	"github.com/stpinkie/rhizome/pkg/rhizome/agentmanifest"
	"github.com/stpinkie/rhizome/pkg/rhizome/agentrpc"
	"github.com/stpinkie/rhizome/pkg/rhizome/agenttask"
	"github.com/stpinkie/rhizome/pkg/rhizome/attest"
	"github.com/stpinkie/rhizome/pkg/rhizome/blob"
	"github.com/stpinkie/rhizome/pkg/rhizome/econ"
	"github.com/stpinkie/rhizome/pkg/rhizome/identity"
	rnet "github.com/stpinkie/rhizome/pkg/rhizome/network"
	"github.com/stpinkie/rhizome/pkg/rhizome/p2putil"
	"github.com/stpinkie/rhizome/pkg/rhizome/peeradverts"
	"github.com/stpinkie/rhizome/pkg/rhizome/stream"
	rsync "github.com/stpinkie/rhizome/pkg/rhizome/sync"
	"github.com/stpinkie/rhizome/pkg/sessionhome"
	"github.com/stpinkie/rhizome/pkg/skills"
	toolshared "github.com/stpinkie/rhizome/pkg/tools/shared"
)

const (
	// CapsProtocolID is the libp2p protocol used for capability exchange.
	CapsProtocolID = protocol.ID("/rhizome/caps/1.0.0")

	capFrameAnnounce = byte(1)
	capFrameQuery    = byte(2)
	capFrameResponse = byte(3)
)

// Capability describes what a peer is willing/able to run.
type Capability struct {
	PeerID    string          `json:"peer_id"`
	Models    []string        `json:"models,omitempty"`
	Skills    []string        `json:"skills,omitempty"`
	Agents    []string        `json:"agents,omitempty"`
	Timestamp int64           `json:"timestamp"`
	Allows    map[string]bool `json:"allows,omitempty"`
	// ActiveTasks is the number of non-terminal remote tasks the peer is
	// currently executing, as of the manifest timestamp. Callers use it as a
	// least-loaded hint when picking a peer; it goes stale within the
	// manifest freshness window.
	ActiveTasks int `json:"active_tasks,omitempty"`
	// ShareableSkills lists installed skill names the peer will serve over
	// /rhizome/skill/1.0.0 (the mesh.skill_share allowlist ∩ installed).
	ShareableSkills []string `json:"shareable_skills,omitempty"`
	// AgentManifests carries per-agent AIEOS-style identity manifests, each
	// signed by the issuing node's Ed25519 identity. The outer capability
	// signature covers them; each is also independently verified on receipt.
	AgentManifests []agentmanifest.Manifest `json:"agent_manifests,omitempty"`
	// AgentRevocations carries signed revocation tombstones for agent
	// manifests, emitted alongside the manifests they retire. Emit-when-set
	// with the same wire-compat posture as AgentManifests: receivers drop
	// manifests at or below a tombstone's revision.
	AgentRevocations []agentmanifest.Revocation `json:"agent_revocations,omitempty"`
	// Role is the node's mesh participation tier ("worker" when set; absent
	// means "full"). It is emitted only for non-default roles: the signature
	// covers the re-marshaled manifest, so unconditionally adding a new field
	// would fail verification on peers running older builds — a worker simply
	// cannot be verified by them, which is acceptable because worker-aware
	// consumers require this version anyway.
	Role string `json:"role,omitempty"`
	// ModuleAdverts carries per-module capability adverts (module id → raw
	// advert JSON) for serving modules — enabled modules whose serve_enabled
	// field is truthy and that published a valid advert.json. Emit-when-set
	// with the same wire-compat posture as Role: old builds drop the field on
	// decode, fail signature verification on re-marshal, and reject the whole
	// manifest — accepted because advert consumers require this build anyway.
	// The advert bytes are module-authored and deliberately public (they
	// broadcast to every connected peer); the outer signature authenticates
	// them as issued by PeerID.
	ModuleAdverts map[string]json.RawMessage `json:"module_adverts,omitempty"`
	// Attestations carries signed attestation receipts issued by this node
	// (or relayed receipts it vouches storing). Each is independently
	// signed; receivers verify against the issuer key and only persist
	// receipts arriving from trusted peers. Emit-when-set.
	Attestations []attest.Attestation `json:"attestations,omitempty"`
	// Economy advertises the node's paired-settlement terms ({unit,
	// price_sheet, payout?, accepts[]}) when mesh.economy is enabled. Emit-
	// when-set with the same wire-compat posture as Role/ModuleAdverts:
	// old builds drop the field on decode, fail signature verification on
	// re-marshal, and reject the whole manifest — accepted because economy
	// consumers require this build anyway. Only seller-side terms are
	// advertised; buyer-private fields (bill_peers, max_cost_*, settle_*)
	// never leave the local config.
	Economy *config.EconAdvert `json:"economy,omitempty"`
	// Signature covers the canonical encoding of all fields above, proving
	// the manifest was issued by PeerID. Unsigned manifests are rejected
	// unless mesh.require_signed_caps is disabled; a mesh.cap.unsigned
	// event is emitted either way.
	Signature []byte `json:"signature,omitempty"`
}

// PeerCapability is a minimal view of a peer's capability for status output.
type PeerCapability struct {
	Models          []string `json:"models,omitempty"`
	Skills          []string `json:"skills,omitempty"`
	Agents          []string `json:"agents,omitempty"`
	ActiveTasks     int      `json:"active_tasks,omitempty"`
	ShareableSkills []string `json:"shareable_skills,omitempty"`
	// AgentManifests maps agent id to manifest fingerprint for status output.
	AgentManifests map[string]string `json:"agent_manifests,omitempty"`
	// Role mirrors Capability.Role — "worker" when the peer declared the
	// reduced-footprint tier, empty for full nodes.
	Role string `json:"role,omitempty"`
}

// PeerConnInfo describes one live connection to a peer.
type PeerConnInfo struct {
	RemoteMultiaddr string `json:"remote_multiaddr"`
	Direction       string `json:"direction"` // inbound|outbound
	Transport       string `json:"transport"` // quic|tcp|relay|other
	StreamCount     int    `json:"stream_count"`
	OpenedAt        string `json:"opened_at,omitempty"`
}

// PeerScoreView is the JSON-facing snapshot of a peer's quality score.
type PeerScoreView struct {
	Successes    int     `json:"successes"`
	Failures     int     `json:"failures"`
	AvgLatencyMs float64 `json:"avg_latency_ms"`
	LastError    string  `json:"last_error,omitempty"`
	Score        float64 `json:"score"`
	// Decay is the evidence-freshness weight applied to Score (1 = fully
	// fresh). Nil when score decay is disabled.
	Decay *float64          `json:"decay,omitempty"`
	Ops   map[string]OpStat `json:"ops,omitempty"`
	// Outcomes lists recent market-session reports (peer_score bridge
	// action) plus in-core economy outcomes — session refs + value
	// commitments, never amounts.
	Outcomes []PeerOutcome `json:"outcomes,omitempty"`
	// Econ is the bilateral-economy split for this peer (Track 146):
	// charges issued/received, settle/dispute counts, accrued balances.
	Econ *econ.PeerSummary `json:"econ,omitempty"`
}

// BandwidthView reports in/out byte totals and current rates.
type BandwidthView struct {
	TotalIn  int64   `json:"total_in"`
	TotalOut int64   `json:"total_out"`
	RateIn   float64 `json:"rate_in"`
	RateOut  float64 `json:"rate_out"`
}

// PeerStatus is the JSON-friendly status for one connected peer.
type PeerStatus struct {
	PeerID     string         `json:"peer_id"`
	Addrs      []string       `json:"addrs"`
	Trusted    bool           `json:"trusted"`
	Capability PeerCapability `json:"capability,omitempty"`

	Conns     []PeerConnInfo `json:"conns,omitempty"`
	LatencyMs float64        `json:"latency_ms,omitempty"`
	Score     *PeerScoreView `json:"score,omitempty"`
	LastSeen  string         `json:"last_seen,omitempty"`
	Bandwidth *BandwidthView `json:"bandwidth,omitempty"`
}

// NetworkStatus is the combined mesh/DHT snapshot returned by Mesh.NetworkStatus.
type NetworkStatus struct {
	Name         string          `json:"name"`
	NodeIndex    uint32          `json:"node_index"`
	PeerID       string          `json:"peer_id"`
	Identity     string          `json:"identity"`
	Reachability string          `json:"reachability,omitempty"`
	Addrs        []string        `json:"addrs,omitempty"`
	RelayedAddrs []string        `json:"relayed_addrs,omitempty"`
	Peers        []PeerStatus    `json:"peers,omitempty"`
	DHT          *rnet.DHTStatus `json:"dht,omitempty"`
	Bandwidth    *BandwidthView  `json:"bandwidth,omitempty"`
}

// RankedPeer is a capable peer with its capability and routing score.
type RankedPeer struct {
	PID   peer.ID
	Cap   Capability
	Score int64
}

// Mesh is the decentralized agent runtime layer over a Rhizome node.
type Mesh struct {
	node   *rnet.Node
	syncer *rsync.Syncer
	id     *identity.Derived
	cfg    config.MeshConfig
	host   host.Host

	caps   map[peer.ID]Capability
	capsMu sync.RWMutex

	trust   map[peer.ID]bool
	trustMu sync.RWMutex

	rpc        *agentrpc.Transport
	cap        *CapsTransport
	taskRPC    *agenttask.Transport
	blob       *blob.Transport
	blobStore  *blob.Store
	mediaStore media.MediaStore
	tasks      *TaskStore
	scoreStore *PeerScoreStore
	runFunc    func(ctx context.Context, req agentrpc.Request) (*toolshared.ToolResult, *toolshared.RemoteUsage, error)

	models   []string
	modelsMu sync.RWMutex

	agentLister   func() []string
	agentListerMu sync.RWMutex

	// manifestSource supplies unsigned per-agent manifest fields; manifestSink
	// persists each signed manifest (e.g. into the synced workspace).
	manifestSource func() []agentmanifest.Input
	manifestSink   func(agentmanifest.Manifest)
	// manifestRevisionStore, when set, stamps lifecycle fields
	// (revision/supersedes/expires_at) on issued manifests.
	manifestRevisionStore *agentmanifest.RevisionStore
	// manifestRevocationSource supplies local revocation tombstones to
	// embed in capability announces (e.g. the synced agents/ directory).
	manifestRevocationSource func() []agentmanifest.Revocation
	// attestStore is the bounded local receipt trail (agents/attestations/);
	// its contents embed into capability announces and inbound receipts
	// from trusted peers ingest into it.
	attestStore *attest.Store
	manifestMu  sync.RWMutex
	// manifestInvokeMu serializes source/sink invocation: localCapability runs
	// concurrently (announce loop, caps stream handler) and sinks are not
	// required to be goroutine-safe — the gateway sink writes manifest files.
	manifestInvokeMu sync.Mutex

	// agentRevocations records tombstones learned from peers' capability
	// announces, keyed "<peer>|<agent>"; manifestSeenRev tracks the highest
	// accepted manifest revision per key for stale-revision drops.
	agentRevocations    map[string]agentmanifest.Revocation
	manifestSeenRev     map[string]uint64
	manifestLifecycleMu sync.Mutex

	// moduleAdvertProvider supplies per-module advert JSON for the signed
	// capability manifest (the daemon wires the modules.Manager reader).
	// Invoked on each localCapability build; reads must be cheap.
	moduleAdvertProvider   func() map[string]json.RawMessage
	moduleAdvertProviderMu sync.RWMutex

	skillsLoader   *skills.SkillsLoader
	skillsLoaderMu sync.RWMutex

	skillShareMu sync.RWMutex

	stop   chan struct{}
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	// inflightMu is the shutdown gate for inbound stream handlers that run
	// on libp2p's own goroutines (announce callbacks, signed-envelope
	// protocols): handlers RLock for their whole run and bail on stopped,
	// and Stop sets stopped under Lock after cancel — draining anything
	// in flight while late arrivals queue then see stopped.
	inflightMu   sync.RWMutex
	stopped      bool
	eventBus     runtimeevents.Bus
	activity     *activityFeed
	activityOnce sync.Once
	name         string

	replay      *replayGuard
	rateMu      sync.Mutex
	peerLims    map[peer.ID]*rate.Limiter
	globalLim   *rate.Limiter
	auditLog    *auditLogger
	activityLog *auditLogger

	// econSent records the negotiated terms per submitted remote task id
	// (caller side) so a later result's charge can be verified against
	// what was actually sent. Bounded at maxEconSent entries.
	econSentMu sync.Mutex
	econSent   map[string]econSentRecord

	// econLedger is the bilateral charge book (Track 140). Writes are
	// advisory like the audit trail — a failed open never breaks serving.
	econLedger *econ.Ledger

	// econSettler is the close-out rail (Track 143 web3 backend) —
	// injected by the daemon when settle_backend=web3; nil leaves web3
	// offers rejected and EconomySettleWeb3 erroring.
	econSettler econ.Settler //nolint:unused // written only under -tags economy
	// inflight is the payer-side crash journal for web3 close-out —
	// records are written before any payment submission so a restart
	// resumes instead of double-paying.
	inflight *econ.InflightJournal
	// settleDrive serializes journal-record drives between the watcher
	// and synchronous settle calls (one driver per record at a time).
	settleDrive   map[string]bool
	settleDriveMu sync.Mutex //nolint:unused // contended only under -tags economy

	// overdueNotified dedupes the per-epoch overdue penalty beyond the
	// bounded score Outcomes list — an evicted ref must not re-arm the
	// penalty while the same debt epoch stays unpaid.
	overdueNotified   map[string]time.Time
	overdueNotifiedMu sync.Mutex //nolint:unused // contended only under -tags economy

	// sessionHome is the §14 session-home service; the protocol handler is
	// registered on Start when mesh.session_home.enabled.
	sessionHome   *sessionhome.Service
	sessionHomeMu sync.RWMutex
}

// maxEconSent bounds the caller-side negotiated-terms journal.
const maxEconSent = 1024

// econSentRecord journals what a submitted task carried: the negotiated
// terms (nil = unnegotiated — a charge arriving for it is unsolicited)
// and the caller-side correlation id for ledger bookkeeping.
type econSentRecord struct {
	terms  *econ.Terms
	corrID string
}

// NewMesh creates a mesh layer over an existing node and syncer.
func NewMesh(
	node *rnet.Node,
	syncer *rsync.Syncer,
	id *identity.Derived,
	cfg config.MeshConfig,
	runFunc func(ctx context.Context, req agentrpc.Request) (*toolshared.ToolResult, *toolshared.RemoteUsage, error),
) *Mesh {
	// Bucket-B quarantine (ALIGNMENT.md §3): without the `economy` build tag
	// the paired-settlement runtime is inert — config types still parse, but
	// Enabled is forced off so adverts, negotiation, billing, and settle
	// paths all no-op.
	if !economyBuild {
		cfg.Economy.Enabled = false
	}
	m := &Mesh{
		node:             node,
		syncer:           syncer,
		id:               id,
		cfg:              cfg,
		host:             node.Host(),
		caps:             make(map[peer.ID]Capability),
		agentRevocations: make(map[string]agentmanifest.Revocation),
		manifestSeenRev:  make(map[string]uint64),
		trust:            make(map[peer.ID]bool),
		runFunc:          runFunc,
		stop:             make(chan struct{}),
		replay:           newReplayGuard(cfg.RequestMaxSkew),
		econSent:         make(map[string]econSentRecord),
		settleDrive:      make(map[string]bool),
		overdueNotified:  make(map[string]time.Time),
	}
	if economyBuild {
		m.inflight = econ.OpenInflightJournal(econ.InflightJournalPath(config.GetHome()))
		if l, err := econ.OpenLedger(defaultLedgerPath()); err != nil {
			logger.WarnCF("mesh", "economy ledger open failed; charges will not be journaled", map[string]any{
				"error": err.Error(),
			})
		} else {
			m.econLedger = l
		}
	}
	if cfg.AuditLog {
		m.auditLog = newAuditLogger(defaultAuditPath())
	}
	if cfg.ActivityLog {
		m.activityLog = newAuditLogger(defaultActivityPath())
	}
	m.rpc = agentrpc.NewTransport(m.host, m)
	m.tasks = NewTaskStore()
	m.scoreStore = NewPeerScoreStore()
	m.scoreStore.SetHalfLife(cfg.ScoreHalfLife)
	m.taskRPC = agenttask.NewTransport(m.host, m)
	m.cap = NewCapsTransportWithPolicy(
		m.host,
		func(pid peer.ID, c Capability) {
			// Runs on a libp2p stream goroutine: hold the inflight read
			// gate so Stop drains us, and bail after shutdown.
			m.inflightMu.RLock()
			defer m.inflightMu.RUnlock()
			if m.stopped {
				return
			}
			if err := m.verifyCapability(pid, &c); err != nil {
				m.publishMeshEvent(runtimeevents.KindMeshError, map[string]any{
					"stage":   "capability.announce",
					"error":   err.Error(),
					"peer_id": pid.String(),
				})
				return
			}
			m.SetCapability(pid, c)
		},
		m.isTrusted,
		m.localCapability,
		func(pid peer.ID, allowed bool) {
			m.publishMeshEvent(runtimeevents.KindMeshCapabilityQueried, map[string]any{
				"peer_id":  pid.String(),
				"outgoing": false,
				"allowed":  allowed,
			})
		},
	)
	return m
}

// SetEventBus sets the runtime event bus used to publish mesh events.
func (m *Mesh) SetEventBus(bus runtimeevents.Bus) {
	m.eventBus = bus
	m.startActivityFeed()
}

// SetAuditPath overrides the audit trail location. An empty path disables
// file-based auditing (the mesh.remote.audit event is still emitted).
func (m *Mesh) SetAuditPath(path string) {
	if path == "" {
		m.auditLog = nil
		return
	}
	m.auditLog = newAuditLogger(path)
}

// SetActivityPath overrides the activity trail location. An empty path
// disables the durable mirror (the in-memory feed is unaffected). Must be
// called before SetEventBus for the warm-load to pick the override.
func (m *Mesh) SetActivityPath(path string) {
	if path == "" {
		m.activityLog = nil
		return
	}
	m.activityLog = newAuditLogger(path)
}

// AuditPath returns the mesh audit trail location, or "" when auditing is
// disabled.
func (m *Mesh) AuditPath() string {
	if m == nil || m.auditLog == nil {
		return ""
	}
	return m.auditLog.path
}

// TaskInfo returns the stored snapshot for one task id regardless of owner —
// the operator trace surface is unscoped like the audit trail.
func (m *Mesh) TaskInfo(taskID string) (MeshTaskSnapshot, bool) {
	if m == nil || m.tasks == nil {
		return MeshTaskSnapshot{}, false
	}
	return m.tasks.Get(taskID)
}

// SetName sets the human-readable node name included in NetworkStatus.
func (m *Mesh) SetName(name string) {
	m.name = name
}

// Name returns the human-readable node name, if any.
func (m *Mesh) Name() string {
	if m == nil {
		return ""
	}
	return m.name
}

// Connect dials a peer by its multiaddr using the mesh's underlying node.
func (m *Mesh) Connect(ctx context.Context, addr string) error {
	if m == nil || m.node == nil {
		return fmt.Errorf("mesh not ready")
	}
	return m.node.Connect(ctx, addr)
}

// publishMeshEvent publishes a non-blocking mesh runtime event if a bus is configured.
func (m *Mesh) publishMeshEvent(kind runtimeevents.Kind, attrs map[string]any) {
	if m.eventBus == nil {
		return
	}
	severity := runtimeevents.SeverityInfo
	if kind == runtimeevents.KindMeshError {
		severity = runtimeevents.SeverityError
	}
	m.eventBus.PublishNonBlocking(runtimeevents.Event{
		Kind:     kind,
		Severity: severity,
		Source: runtimeevents.Source{
			Component: "mesh",
		},
		Attrs: attrs,
	})
}

// recordPeerCall records the outcome and latency of a call to a peer.
// It is used by CallRemote and taskCall to build a quality score for PickPeer.
// op labels the operation ("delegate", "spawn", "submit", "result", …) for
// the per-operation score breakdown.
func (m *Mesh) recordPeerCall(pid peer.ID, op string, success bool, latency time.Duration, err error) {
	if m.scoreStore == nil {
		return
	}
	m.scoreStore.Record(pid, op, success, latency, err)
}

// Start registers the agent and capability protocol handlers.
func (m *Mesh) Start(ctx context.Context) error {
	m.ctx, m.cancel = context.WithCancel(ctx)

	// Publish a terminal event when a running task is evicted to make room,
	// so the owner sees a coherent error state instead of a silent drop.
	m.tasks.SetOnEvict(func(t *MeshTask) {
		m.publishMeshEvent(runtimeevents.KindMeshTaskUpdate, map[string]any{
			"peer_id":  t.Owner.String(),
			"task_id":  t.ID,
			"agent_id": t.AgentID,
			"status":   string(agenttask.StatusError),
			"error":    t.Err,
		})
	})

	// Recover any tasks and peer scores persisted from a previous run. Running
	// tasks cannot be resumed (their goroutine context is gone), so they are
	// marked as errors.
	restarted, err := m.tasks.Load()
	if err != nil {
		logger.Warnf("failed to load persisted tasks: %v", err)
	} else {
		for _, t := range restarted {
			m.publishMeshEvent(runtimeevents.KindMeshTaskUpdate, map[string]any{
				"peer_id":  t.Owner.String(),
				"task_id":  t.ID,
				"agent_id": t.AgentID,
				"status":   string(agenttask.StatusError),
				"error":    t.Err,
			})
		}
	}

	if m.scoreStore != nil {
		if err := m.scoreStore.Load(); err != nil {
			logger.Warnf("failed to load peer scores: %v", err)
		}
	}

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		_ = m.rpc.Start(m.ctx)
	}()

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		_ = m.cap.Start(m.ctx)
	}()

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		_ = m.taskRPC.Start(m.ctx)
	}()

	// The blob protocol serves trusted peers file transfer for remote task
	// attachments and artifacts.
	m.startBlob()

	// The skill protocol serves shareable skills (mesh.skill_share) as blob
	// bundles to trusted peers.
	m.startSkill()

	// The session-home protocol serves pinned session writes, event
	// catch-up, and snapshot fetch for agent sessions (§14).
	m.startSessionHome()

	// The economy protocol serves the paired-settlement handshake
	// (/rhizome/econ/1.0.0) — per-request gated on mesh.economy.enabled so
	// the stream is inert on non-economy nodes.
	m.startEcon()

	// The web3 close-out watcher drives live in-flight settle records —
	// approval resolution, broadcast confirmation, phase-2 delivery. It
	// runs whenever the journal exists: a settler injected post-Start
	// (tests, late wiring) still picks up journaled records, and each
	// drive step no-ops cleanly when the backend is absent.
	if m.inflight != nil {
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			m.settleWatchLoop(m.ctx)
		}()
	}

	// The overdue sweep applies the non-settlement reputation pressure:
	// a payer whose accrued receivable sits over settle_threshold past
	// settle_grace_period records one econ_settle failure per debt epoch.
	if m.cfg.Economy.Enabled && m.cfg.Economy.SettleGracePeriod > 0 && m.econLedger != nil {
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			m.econWatchLoop(m.ctx)
		}()
	}

	for _, p := range m.cfg.TrustedPeers {
		pid, err := peer.Decode(p)
		if err != nil {
			continue
		}
		m.trust[pid] = true
	}

	// Eagerly advertise capabilities to newly connected trusted peers.
	m.node.OnConnected(func(ev rnet.PeerEvent) {
		if !m.isTrusted(ev.PeerID) {
			return
		}
		m.advertiseTo(ev.PeerID)
	})

	// Start periodic capability advertisement.
	m.wg.Add(1)
	go m.announceLoop(m.ctx)

	return nil
}

// SetRunFunc sets the function used to execute remote agent requests.
// It is typically called by the gateway after the AgentLoop is created.
// The returned usage report is non-nil only when req.WantUsage is set and
// the run could be metered locally.
func (m *Mesh) SetRunFunc(
	fn func(ctx context.Context, req agentrpc.Request) (*toolshared.ToolResult, *toolshared.RemoteUsage, error),
) {
	m.runFunc = fn
}

// SetMediaStore injects the agent media store used to register attachment
// refs for inbound remote tasks and to resolve outbound result artifacts.
// Without it, remote requests carrying media are rejected.
func (m *Mesh) SetMediaStore(store media.MediaStore) {
	m.mediaStore = store
}

// SetTaskStorePath enables persistence of the task store at the given path.
// It must be called before Mesh.Start.
func (m *Mesh) SetTaskStorePath(path string) {
	if m.tasks == nil {
		m.tasks = NewTaskStore()
	}
	m.tasks.SetPath(path)
}

// SetScoreStorePath enables persistence of the peer score store at the given
// path. It must be called before Mesh.Start.
func (m *Mesh) SetScoreStorePath(path string) {
	if m.scoreStore == nil {
		m.scoreStore = NewPeerScoreStore()
	}
	m.scoreStore.SetPath(path)
}

// TaskEvents returns a channel of mesh task events (submit/update) and a
// cleanup function. If peerID is non-empty, the stream only includes events
// whose attrs contain that peer id.
func (m *Mesh) TaskEvents(ctx context.Context, peerID string) (<-chan runtimeevents.Event, func(), error) {
	if m.eventBus == nil {
		return nil, nil, fmt.Errorf("event bus not configured")
	}

	filter := m.eventBus.Channel().OfKind(
		runtimeevents.KindMeshTaskSubmit,
		runtimeevents.KindMeshTaskUpdate,
	)

	if peerID != "" {
		pid, err := peer.Decode(peerID)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid peer id: %w", err)
		}
		want := pid.String()
		filter = filter.Filter(func(evt runtimeevents.Event) bool {
			s, _ := evt.Attrs["peer_id"].(string)
			return s == want
		})
	}

	sub, ch, err := filter.SubscribeChan(ctx, runtimeevents.SubscribeOptions{
		Name:         "task-events",
		Buffer:       64,
		Backpressure: runtimeevents.DropOldest,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("subscribe to task events: %w", err)
	}

	cleanup := func() {
		_ = sub.Close()
	}
	return ch, cleanup, nil
}

// Stop cleanly shuts down the mesh.
func (m *Mesh) Stop() error {
	if m.cancel != nil {
		m.cancel()
	}
	close(m.stop)
	// Drain inbound handlers running on libp2p's goroutines: anything
	// holding RLock finishes; new arrivals queue behind this Lock and
	// then bail on stopped.
	m.inflightMu.Lock()
	m.stopped = true
	m.inflightMu.Unlock()
	if m.blobStore != nil {
		m.blobStore.Stop()
	}
	if m.tasks != nil {
		m.tasks.Close()
	}
	if m.scoreStore != nil {
		m.scoreStore.Close()
	}
	m.wg.Wait()
	return nil
}

func (m *Mesh) makeErrorResponse(req agentrpc.Request, message string) (agentrpc.Response, error) {
	resp := agentrpc.Response{
		CorrelationID: req.CorrelationID,
		Nonce:         req.Nonce,
		Status:        "error",
		Error:         message,
	}
	if err := m.signResponse(&resp); err != nil {
		return agentrpc.Response{}, fmt.Errorf("sign response: %w", err)
	}
	return resp, nil
}

// HandleRequest implements agentrpc.Handler for incoming remote agent tasks.
func (m *Mesh) HandleRequest(from peer.ID, req agentrpc.Request) (agentrpc.Response, error) {
	started := time.Now()
	op := "delegate"
	if req.Async {
		op = "spawn"
	}
	reject := func(msg string) (agentrpc.Response, error) {
		m.publishMeshEvent(runtimeevents.KindMeshError, map[string]any{
			"stage":          "remote.request",
			"error":          msg,
			"peer_id":        from.String(),
			"agent_id":       req.TargetAgentID,
			"correlation_id": req.CorrelationID,
			"op":             op,
		})
		m.auditMesh(from, op, req.TargetAgentID, req.CorrelationID, "rejected", started, msg)
		return m.makeErrorResponse(req, msg)
	}

	if !m.isTrusted(from) {
		return reject(fmt.Sprintf("peer %s is not trusted", from))
	}
	if err := m.verifyRequest(from, req); err != nil {
		return reject(fmt.Sprintf("verify request: %v", err))
	}

	// Replay protection. Requests must carry a nonce and timestamp, both
	// covered by the signature; requests without them are rejected.
	if req.Nonce == "" || req.Timestamp == 0 {
		return reject("request missing nonce/timestamp")
	}
	if err := m.replay.check(from, req.Nonce, req.Timestamp); err != nil {
		return reject(fmt.Sprintf("replay check failed: %v", err))
	}

	if err := m.checkRemoteAllowed(from, op, req.TargetAgentID); err != nil {
		return reject(fmt.Sprintf("forbidden: %v", err))
	}
	if !m.allowRate(from) {
		return reject("rate_limited: too many requests")
	}

	// Paired-settlement negotiation (v0.17.0 Track 139): a caller on
	// mesh.economy.bill_peers must carry valid economy terms; an unbilled
	// caller's Econ field is inert and ignored.
	billing := m.econBills(from)
	if err := econ.Negotiate(&m.cfg.Economy, from.String(), req.Econ); err != nil {
		return reject(err.Error())
	}

	startKind, endKind := m.remoteAgentEventKinds(req.Async)
	m.publishMeshEvent(startKind, map[string]any{
		"peer_id":        from.String(),
		"agent_id":       req.TargetAgentID,
		"correlation_id": req.CorrelationID,
		"async":          req.Async,
	})

	parent := m.ctx
	if parent == nil {
		parent = context.Background()
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = m.cfg.RemoteTimeout
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	// Resolve blob:// attachment refs into local media:// refs for the run.
	if len(req.Media) > 0 {
		scope := "mesh:" + req.CorrelationID
		refs, mErr := m.fetchInboundMedia(ctx, req.Media, scope)
		if mErr != nil {
			return reject(fmt.Sprintf("attachments: %v", mErr))
		}
		req.Media = refs
		defer m.releaseMediaScope(scope)
	}

	// Billed runs are always metered — the charge receipt carries the usage
	// snapshot regardless of the caller's want_usage ask.
	runReq := req
	if billing {
		runReq.WantUsage = true
	}
	result, usage, err := m.runFunc(ctx, runReq)
	if err == nil {
		// Publish result artifacts as blob refs the caller can pull.
		m.publishOutboundMedia(result)
	}
	chargeUsage := usage
	if !req.WantUsage {
		usage = nil
	}

	status := "ok"
	if err != nil {
		status = "error"
	}
	m.publishMeshEvent(endKind, map[string]any{
		"peer_id":        from.String(),
		"agent_id":       req.TargetAgentID,
		"correlation_id": req.CorrelationID,
		"async":          req.Async,
		"status":         status,
	})
	m.auditMesh(from, op, req.TargetAgentID, req.CorrelationID, status, started, errString(err))

	if err != nil {
		resp := agentrpc.Response{
			CorrelationID: req.CorrelationID,
			Nonce:         req.Nonce,
			Status:        "error",
			Error:         err.Error(),
		}
		if signErr := m.signResponse(&resp); signErr != nil {
			return agentrpc.Response{}, fmt.Errorf("sign response: %w", signErr)
		}
		return resp, nil
	}

	resp := agentrpc.Response{
		CorrelationID: req.CorrelationID,
		Nonce:         req.Nonce,
		Status:        "ok",
		Result:        result,
		Usage:         usage,
	}
	// Success-only billing: the signed charge lands on the response, and
	// the callee books it receivable.
	if billing {
		resp.Charge = m.econCharge(req.Econ, chargeUsage)
		m.recordEconCharge(
			econ.DirectionReceivable, from.String(), "", req.CorrelationID,
			resp.Charge, result)
	}
	if err := m.signResponse(&resp); err != nil {
		return agentrpc.Response{}, fmt.Errorf("sign response: %w", err)
	}
	return resp, nil
}

// CallRemote sends an agent task to a trusted peer and waits for the result.
// If preferred is empty, the best connected, capable peer is selected
// automatically. If mesh.task_failover is enabled and the first peer fails,
// the call is retried on the next-best capable peer. Async calls go through
// the task protocol (/rhizome/agent-task/1.0.0) and poll for completion;
// peers without task protocol support fall back to the synchronous agent
// protocol.
func (m *Mesh) CallRemote(
	ctx context.Context,
	preferred peer.ID,
	call RemoteCall,
) (*toolshared.ToolResult, error) {
	if preferred != "" && !m.isTrusted(preferred) {
		return nil, fmt.Errorf("peer %s is not trusted", preferred)
	}
	if _, ok := econ.ParseDecimal(call.MaxCost); call.MaxCost != "" && !ok {
		return nil, fmt.Errorf("invalid max_cost %q: not a canonical decimal", call.MaxCost)
	}

	if call.Async {
		if result, err, ok := m.callRemoteTask(ctx, preferred, call); ok {
			return result, err
		}
		// Peer does not support the task protocol; fall through to the
		// synchronous request/response protocol for compatibility.
	}

	req := agentrpc.Request{
		CorrelationID: newCorrelationID(),
		TargetAgentID: call.TargetAgentID,
		Model:         call.Model,
		SystemPrompt:  call.SystemPrompt,
		Timeout:       m.cfg.RemoteTimeout,
		Tools:         toolNamesToRefs(call.Tools),
		Async:         call.Async,
		Nonce:         newTaskNonce(),
		Timestamp:     time.Now().Unix(),
	}

	candidates := m.syncCandidates(preferred, call.TargetAgentID, call.Requires, call.MaxCost)
	if len(candidates) == 0 {
		return nil, fmt.Errorf(
			"no trusted, connected peer advertises agent %q for op delegate%s",
			call.TargetAgentID, reqSuffix(call.Requires))
	}

	maxAttempts := m.cfg.TaskRetries
	if maxAttempts <= 0 {
		maxAttempts = 3
	}
	startKind, endKind := m.remoteAgentEventKinds(call.Async)
	m.publishMeshEvent(startKind, map[string]any{
		"peer_id":        candidates[0].PID.String(),
		"agent_id":       call.TargetAgentID,
		"correlation_id": req.CorrelationID,
		"async":          call.Async,
	})

	var lastErr error
	for i, c := range candidates {
		pid := c.PID
		if i > 0 && !m.cfg.TaskFailover {
			break
		}

		// Negotiate usage reporting per candidate: only peers whose stored
		// manifest advertises allows.usage_report get want_usage.
		req.WantUsage = m.peerAllowsUsageReport(pid)
		// Negotiate paired-settlement terms per candidate: only peers whose
		// stored manifest advertises economy (and only when our economy is
		// enabled) get the signed econ block.
		req.Econ = m.econTermsFor(pid, call.MaxCost)

		// Push local attachments to this candidate once; the signed request
		// carries the resulting blob refs bound to that peer.
		if len(call.Media) > 0 {
			refs, mErr := m.remoteMediaRefs(ctx, pid, call.Media)
			if mErr != nil {
				lastErr = mErr
				continue
			}
			req.Media = refs
		}

		for attempt := 0; attempt < maxAttempts; attempt++ {
			if attempt > 0 {
				m.node.ForceReconnect(ctx, pid)
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(250 * time.Millisecond):
				}
			}

			// Sign the request payload with the local node key. Media refs
			// are per-candidate, so signing happens inside the loop.
			req.Signature = nil
			payload, err := json.Marshal(req)
			if err != nil {
				return nil, fmt.Errorf("encode request: %w", err)
			}
			req.Signature = identity.Sign(m.id.PrivateKey, payload)

			op := remoteCallOp(call)
			start := time.Now()
			resp, err := m.rpc.Call(ctx, pid, req)
			latency := time.Since(start)
			if err != nil {
				m.recordPeerCall(pid, op, false, latency, err)
				lastErr = err
				if !m.isSyncRetryable(err) {
					break
				}
				continue
			}
			if err := m.verifyResponse(pid, &resp); err != nil {
				m.recordPeerCall(pid, op, false, latency, err)
				lastErr = err
				if !m.isSyncRetryable(err) {
					break
				}
				continue
			}
			// The signed response must echo the request nonce so it is bound
			// to this exact request and cannot be replayed for another.
			if req.Nonce != "" && resp.Nonce != req.Nonce {
				err := fmt.Errorf("response nonce does not match request")
				m.recordPeerCall(pid, op, false, latency, err)
				lastErr = err
				if !m.isSyncRetryable(err) {
					break
				}
				continue
			}
			if resp.Status != "ok" {
				err := fmt.Errorf("remote agent failed: %s", resp.Error)
				m.recordPeerCall(pid, op, false, latency, err)
				m.publishMeshEvent(endKind, map[string]any{
					"peer_id":        pid.String(),
					"agent_id":       call.TargetAgentID,
					"correlation_id": req.CorrelationID,
					"async":          call.Async,
					"error":          err.Error(),
				})
				// Economy refusals (price_floor:/econ:) happen before the
				// task executes — failing over to the next candidate is
				// safe; other task failures are not retried to avoid
				// duplicate execution.
				if isEconRejection(resp.Error) {
					lastErr = err
					break
				}
				return nil, err
			}
			// Verify the signed charge against the cached advert when the
			// request negotiated economy terms.
			if err := m.verifyCharge(pid, req.Econ, resp.Charge); err != nil {
				m.recordPeerCall(pid, op, false, latency, err)
				m.recordEconOutcome(pid.String(), OpEconCharge, OutcomeFailed,
					req.CorrelationID, chargeOutcomeHash(resp.Charge))
				lastErr = err
				break
			}
			m.recordPeerCall(pid, op, true, latency, nil)
			// A verified charge is booked payable on the caller side.
			m.recordEconCharge(
				econ.DirectionPayable, pid.String(), "", req.CorrelationID,
				resp.Charge, resp.Result)
			m.publishMeshEvent(endKind, map[string]any{
				"peer_id":        pid.String(),
				"agent_id":       call.TargetAgentID,
				"correlation_id": req.CorrelationID,
				"async":          call.Async,
			})
			if resp.Usage != nil && call.UsageSink != nil {
				*call.UsageSink = *resp.Usage
			}
			// Pull blob:// result artifacts into local media refs.
			m.localizeResultMedia(ctx, resp.Result, "mesh-result:"+req.CorrelationID)
			return resp.Result, nil
		}

		if lastErr != nil {
			m.publishMeshEvent(endKind, map[string]any{
				"peer_id":        pid.String(),
				"agent_id":       call.TargetAgentID,
				"correlation_id": req.CorrelationID,
				"async":          call.Async,
				"error":          lastErr.Error(),
			})
		}
	}
	return nil, fmt.Errorf("call remote failed: %w", lastErr)
}

// syncCandidates returns connected, trusted peers able to delegate the given
// agent. The preferred peer, if given, is tried first; failover candidates
// are constrained to manifests satisfying req and to advertised prices that
// fit the call's max-cost cap.
func (m *Mesh) syncCandidates(
	preferred peer.ID,
	agentID string,
	req Requirements,
	maxCost string,
) []RankedPeer {
	exclude := make(map[peer.ID]bool)
	if preferred != "" {
		exclude[preferred] = true
	}
	candidates := m.PickPeerRankedWithCost(agentID, "delegate", req, exclude, maxCost)
	if preferred != "" {
		candidates = append([]RankedPeer{{PID: preferred}}, candidates...)
	}
	return candidates
}

// isEconRejection reports whether a remote error is a pre-execution
// economy refusal (price_floor:/econ:) — safe to fail over, the task
// never ran on that callee.
func isEconRejection(remoteErr string) bool {
	return strings.HasPrefix(remoteErr, econ.RejectPriceFloor) ||
		strings.HasPrefix(remoteErr, econ.RejectEcon)
}

// isSyncRetryable reports whether a synchronous call failure is worth retrying
// on the same or another peer. Task execution failures are not retried to
// avoid duplicate execution; local signing errors and context cancellation are
// also not retried.
func (m *Mesh) isSyncRetryable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	msg := err.Error()
	nonRetryable := []string{
		"encode request",
		"remote agent failed",
		"is not trusted",
	}
	for _, s := range nonRetryable {
		if strings.Contains(msg, s) {
			return false
		}
	}
	return true
}

// Advertise sends the local capability manifest to all connected peers.
func (m *Mesh) Advertise(ctx context.Context) {
	capability := m.localCapability()
	for _, pid := range m.node.ConnectedPeers() {
		if pid == m.node.ID() {
			continue
		}
		m.advertiseToWithCap(ctx, pid, capability)
	}
}

func (m *Mesh) advertiseTo(pid peer.ID) {
	ctx, cancel := context.WithTimeout(m.ctx, 5*time.Second)
	defer cancel()
	m.advertiseToWithCap(ctx, pid, m.localCapability())
}

func (m *Mesh) advertiseToWithCap(ctx context.Context, pid peer.ID, capability Capability) {
	go func(p peer.ID) {
		_ = m.cap.Send(ctx, p, capability)
	}(pid)
}

// announceLoop periodically re-advertises capabilities. The interval defaults
// to the configured DHT reprovide interval to keep capability info fresh.
func (m *Mesh) announceLoop(ctx context.Context) {
	defer m.wg.Done()

	m.Advertise(ctx)

	interval := m.cfg.DHTReprovideInterval
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.Advertise(ctx)
		}
	}
}

// SetModelList sets the list of model names to advertise. It filters out
// disabled and virtual models and strips all other metadata to avoid leaking
// sensitive configuration.
func (m *Mesh) SetModelList(models config.SecureModelList) {
	m.modelsMu.Lock()
	defer m.modelsMu.Unlock()

	m.models = m.models[:0]
	for _, model := range models {
		if model == nil || !model.Enabled || model.IsVirtual() || model.ModelName == "" {
			continue
		}
		m.models = append(m.models, model.ModelName)
	}
}

// SetSkillsLoader sets the skills loader used to discover skill names for
// capability advertisement.
func (m *Mesh) SetSkillsLoader(loader *skills.SkillsLoader) {
	m.skillsLoaderMu.Lock()
	defer m.skillsLoaderMu.Unlock()
	m.skillsLoader = loader
}

func (m *Mesh) remoteAgentEventKinds(async bool) (start, end runtimeevents.Kind) {
	if async {
		return runtimeevents.KindMeshRemoteSpawnStart, runtimeevents.KindMeshRemoteSpawnEnd
	}
	return runtimeevents.KindMeshRemoteDelegateStart, runtimeevents.KindMeshRemoteDelegateEnd
}

// localCapability builds a capability manifest from local configuration.
func (m *Mesh) localCapability() Capability {
	c := Capability{
		PeerID:    m.node.PeerID(),
		Timestamp: time.Now().Unix(),
		Allows:    make(map[string]bool),
	}
	c.Allows["delegate"] = m.cfg.AllowRemoteDelegate
	c.Allows["spawn"] = m.cfg.AllowRemoteSpawn
	c.Allows["sync"] = true
	// usage_report advertises that this node can meter remote tasks and
	// will honor want_usage on delegate/spawn requests. A map key (not a
	// new struct field) so old builds re-marshal manifests unchanged.
	c.Allows["usage_report"] = true
	// session_home advertises support for /rhizome/session-home/1.0.0 —
	// only while the service is actually installed and enabled.
	if m.SessionHomeEnabled() {
		c.Allows["session_home"] = true
	}
	if m.cfg.EffectiveRole() == config.MeshRoleWorker {
		c.Role = config.MeshRoleWorker
	}
	if m.tasks != nil {
		c.ActiveTasks = m.tasks.ActiveCount()
	}

	if m.cfg.AdvertiseModels {
		m.modelsMu.RLock()
		c.Models = append([]string(nil), m.models...)
		m.modelsMu.RUnlock()
	}
	if m.cfg.AdvertiseSkills {
		m.skillsLoaderMu.RLock()
		loader := m.skillsLoader
		m.skillsLoaderMu.RUnlock()
		if loader != nil {
			seen := make(map[string]bool)
			for _, info := range loader.ListSkills() {
				if info.Name == "" || seen[info.Name] {
					continue
				}
				seen[info.Name] = true
				c.Skills = append(c.Skills, info.Name)
			}
		}
	}
	c.ShareableSkills = m.shareableSkills()

	// Advertise the configured agent ids so remote spawn/delegate can target
	// them. The gateway wires the registry's live agent list via SetAgentLister.
	m.agentListerMu.RLock()
	lister := m.agentLister
	m.agentListerMu.RUnlock()
	if lister != nil {
		c.Agents = lister()
	}
	if len(c.Agents) == 0 {
		c.Agents = append(c.Agents, "main")
	}

	// Sign and embed per-agent identity manifests. Model/skill fields inside
	// a manifest honor the same advertise flags as the capability itself;
	// claims honor mesh.advertise_claims, and lifecycle fields
	// (revision/supersedes/expires_at) are stamped when a revision store is
	// installed.
	m.manifestMu.RLock()
	manifestSource, manifestSink := m.manifestSource, m.manifestSink
	revisionStore, revocationSource := m.manifestRevisionStore, m.manifestRevocationSource
	m.manifestMu.RUnlock()
	if manifestSource != nil {
		m.manifestInvokeMu.Lock()
		for _, in := range manifestSource() {
			mf := agentmanifest.Manifest{
				AgentID: in.AgentID, Name: in.Name, Persona: in.Persona,
				ManifestVersion: 1,
			}
			if m.cfg.AdvertiseModels {
				mf.Models = in.Models
			}
			if m.cfg.AdvertiseSkills {
				mf.Skills = in.Skills
				mf.EvolvedSkills = in.EvolvedSkills
			}
			if m.cfg.AdvertiseClaims {
				mf.Claims = in.Claims
			}
			var decision agentmanifest.RevisionDecision
			lifecycle := false
			if revisionStore != nil {
				now := time.Now().UTC()
				mf.IssuedAt = now
				if m.cfg.ManifestTTL > 0 {
					expires := now.Add(m.cfg.ManifestTTL)
					mf.ExpiresAt = &expires
				}
				decision = revisionStore.Decide(mf.AgentID, mf.ContentFingerprint())
				mf.Revision = decision.Revision
				mf.Supersedes = decision.Supersedes
				lifecycle = true
			}
			if !agentmanifest.ValidAgentID(mf.AgentID) {
				continue
			}
			if err := mf.Sign(m.node.PeerID(), m.id.PrivateKey); err != nil {
				continue
			}
			if lifecycle {
				revisionStore.Commit(mf.AgentID, decision, mf.Fingerprint())
			}
			c.AgentManifests = append(c.AgentManifests, mf)
			if manifestSink != nil {
				manifestSink(mf)
			}
		}
		m.manifestInvokeMu.Unlock()
	}

	// Embed revocation tombstones so receivers can retire manifests this
	// node has revoked (Track 161). Emit-when-set like the manifests.
	if revocationSource != nil {
		if revocations := revocationSource(); len(revocations) > 0 {
			c.AgentRevocations = revocations
		}
	}

	// Serving modules contribute capability adverts — module-authored JSON
	// merged into the signed manifest. Presence opts the node into
	// allows.market_serve (the map key that survives old-build re-marshal).
	m.moduleAdvertProviderMu.RLock()
	advertFn := m.moduleAdvertProvider
	m.moduleAdvertProviderMu.RUnlock()
	if advertFn != nil {
		if adverts := advertFn(); len(adverts) > 0 {
			c.ModuleAdverts = adverts
			c.Allows["market_serve"] = true
		}
	}

	// Embed local attestation receipts (bounded by mesh.attest_max). Receipts
	// are self-signed; peers re-verify against the issuer key on receipt.
	m.manifestMu.RLock()
	attestStore := m.attestStore
	m.manifestMu.RUnlock()
	if attestStore != nil {
		if receipts, err := attestStore.All(); err == nil && len(receipts) > 0 {
			c.Attestations = receipts
		}
	}

	// Paired-settlement terms — emitted only when mesh.economy is enabled
	// (emit-when-set; see the Capability.Economy comment). Also mirrored
	// into the pair bundle at mint time via the pair manager's provider.
	c.Economy = m.cfg.Economy.Advert()

	m.signCapability(&c)
	return c
}

// signCapability signs the canonical capability payload with the node key.
func (m *Mesh) signCapability(c *Capability) {
	c.Signature = nil
	payload, err := json.Marshal(c)
	if err != nil {
		return
	}
	c.Signature = identity.Sign(m.id.PrivateKey, payload)
}

// verifyCapability authenticates a capability received from a peer. It
// enforces that the claimed peer id matches the sender and, when the
// manifest is signed, that the signature verifies against the sender's
// public key and the timestamp is fresh. Unsigned manifests are flagged
// via the mesh.cap.unsigned event and rejected unless
// mesh.require_signed_caps is disabled.
//
// Note on trust boundaries: this function runs for every incoming capability
// announce, including from untrusted peers. A passing result means the
// manifest is authentic — it does NOT mean the peer is authorized to run
// remote tasks. Capability *storage* (m.caps) is separate from remote
// *execution* authorization (trust + ACL + rate limits in HandleRequest).
// An untrusted peer's valid capability may be stored for informational
// purposes but cannot trigger any agent work on this node.
func (m *Mesh) verifyCapability(from peer.ID, c *Capability) error {
	if c.PeerID == "" {
		c.PeerID = from.String()
	}
	if c.PeerID != from.String() {
		return fmt.Errorf("capability claims peer %s but was sent by %s", c.PeerID, from)
	}

	if len(c.Signature) == 0 {
		m.publishMeshEvent(runtimeevents.KindMeshCapabilityUnsigned, map[string]any{
			"peer_id": from.String(),
		})
		if m.cfg.RequireSignedCaps {
			return fmt.Errorf("unsigned capability manifest from peer %s", from)
		}
		m.ingestRevocations(from, c.AgentRevocations)
		c.AgentManifests = m.filterAgentManifests(from, c.AgentManifests)
		c.ModuleAdverts = m.filterModuleAdverts(from, c.ModuleAdverts)
		m.ingestAttestations(from, c.Attestations)
		return nil
	}

	sig := c.Signature
	c.Signature = nil
	defer func() { c.Signature = sig }()

	payload, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("encode capability: %w", err)
	}
	pub := m.host.Peerstore().PubKey(from)
	if pub == nil {
		return fmt.Errorf("no public key for peer %s", from)
	}
	ok, err := pub.Verify(payload, sig)
	if err != nil {
		return fmt.Errorf("verify capability signature: %w", err)
	}
	if !ok {
		return fmt.Errorf("invalid capability signature from peer %s", from)
	}

	if age := time.Since(time.Unix(c.Timestamp, 0)); c.Timestamp == 0 || age < 0 || age > capabilityMaxAge {
		return fmt.Errorf("capability timestamp outside allowed window")
	}

	// Each embedded agent manifest is independently signed; verify against the
	// sender's key and drop forgeries rather than rejecting the whole manifest.
	// Runs after the outer signature check since it covers the manifest list.
	// Revocations ingest first so tombstones in the same announce apply.
	m.ingestRevocations(from, c.AgentRevocations)
	c.AgentManifests = m.filterAgentManifests(from, c.AgentManifests)
	c.ModuleAdverts = m.filterModuleAdverts(from, c.ModuleAdverts)
	m.ingestAttestations(from, c.Attestations)
	return nil
}

// ingestAttestations persists attestation receipts embedded in a capability
// announce. Receipts are only accepted from trusted peers; each receipt is
// independently verified against its issuer's key (resolved via the
// peerstore — typically the announce sender itself). Failures drop with an
// audit line; they never reject the capability.
func (m *Mesh) ingestAttestations(from peer.ID, batch []attest.Attestation) {
	if len(batch) == 0 {
		return
	}
	store := m.AttestStore()
	if store == nil || !m.isTrusted(from) {
		if len(batch) > 0 {
			m.auditMesh(from, "attest", "", "", "dropped", time.Now(),
				"attestations from untrusted peer or attest disabled")
		}
		return
	}
	var accepted []attest.Attestation
	for _, a := range batch {
		if !a.Kind.Valid() || a.Expired(time.Now().UTC()) {
			continue
		}
		pub, ok := m.attestIssuerKey(a.IssuerPeer)
		if !ok {
			m.auditMesh(from, "attest", "", a.ID, "dropped", time.Now(),
				"unknown issuer key")
			continue
		}
		if err := a.Verify(pub); err != nil {
			m.auditMesh(from, "attest", "", a.ID, "dropped", time.Now(), err.Error())
			continue
		}
		accepted = append(accepted, a)
	}
	if err := store.AppendAll(accepted); err != nil {
		m.auditMesh(from, "attest", "", "", "error", time.Now(), err.Error())
	}
	// Track 166: endorsement receipts seed peer scores — capped, flagged
	// source:attested, decayed by the existing half-life. The subject must
	// resolve to a manifest we hold so the endorsed peer is identifiable.
	for _, a := range accepted {
		if a.Kind != attest.KindEndorsement {
			continue
		}
		if pid, ok := m.peerForManifestFingerprint(a.Subject); ok && m.scoreStore != nil {
			m.scoreStore.SeedAttested(pid, a.IssuedAt)
		}
	}
}

// peerForManifestFingerprint resolves a "sha256:" manifest fingerprint to
// the peer that advertised it.
func (m *Mesh) peerForManifestFingerprint(fp string) (peer.ID, bool) {
	for _, mf := range m.ReceivedAgentManifests() {
		if mf.Fingerprint() == fp {
			if pid, err := peer.Decode(mf.PeerID); err == nil {
				return pid, true
			}
		}
	}
	return "", false
}

// attestIssuerKey resolves the Ed25519 public key for an attestation
// issuer through the peerstore — typically the announce sender itself.
func (m *Mesh) attestIssuerKey(issuer string) (ed25519.PublicKey, bool) {
	if issuer == "" {
		return nil, false
	}
	return m.PeerManifestKey(issuer)
}

// manifestLifecycleKey scopes revocation/stale-revision tracking to one
// issuer's view of one agent.
func manifestLifecycleKey(peerID, agentID string) string {
	return peerID + "|" + agentID
}

// ingestRevocations records authentic revocation tombstones announced by a
// peer. Each tombstone carries its own signature, so ingest does not depend
// on the capability's signed/unsigned posture — only on the sender's key.
func (m *Mesh) ingestRevocations(from peer.ID, revocations []agentmanifest.Revocation) {
	if len(revocations) == 0 {
		return
	}
	pub := m.host.Peerstore().PubKey(from)
	if pub == nil {
		return
	}
	raw, err := pub.Raw()
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return
	}
	for i := range revocations {
		r := revocations[i]
		if r.PeerID != from.String() || r.Verify(ed25519.PublicKey(raw)) != nil {
			continue
		}
		key := manifestLifecycleKey(from.String(), r.AgentID)
		m.manifestLifecycleMu.Lock()
		if existing, ok := m.agentRevocations[key]; !ok || r.Revision >= existing.Revision {
			m.agentRevocations[key] = r
		}
		m.manifestLifecycleMu.Unlock()
	}
}

// filterAgentManifests drops embedded agent manifests whose PeerID does not
// match the sender or whose Ed25519 signature fails verification against the
// sender's public key. Invalid entries are reported via a mesh.error event.
func (m *Mesh) filterAgentManifests(from peer.ID, manifests []agentmanifest.Manifest) []agentmanifest.Manifest {
	if len(manifests) == 0 {
		return manifests
	}
	pub := m.host.Peerstore().PubKey(from)
	if pub == nil {
		return nil
	}
	raw, err := pub.Raw()
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil
	}
	valid := manifests[:0]
	dropped := 0
	expired, revoked, stale := 0, 0, 0
	now := time.Now()
	for i := range manifests {
		mf := manifests[i]
		if mf.PeerID != from.String() || mf.Verify(ed25519.PublicKey(raw)) != nil {
			dropped++
			continue
		}
		// Lifecycle enforcement (Track 161): expired manifests, manifests
		// retired by an ingested tombstone, and manifests older than the
		// highest revision already accepted from this issuer are dropped.
		// Revision 0 (pre-lifecycle builds) skips the stale check but is
		// still subject to expiry and revocation.
		key := manifestLifecycleKey(from.String(), mf.AgentID)
		if mf.ExpiresAt != nil && !mf.ExpiresAt.After(now) {
			expired++
			dropped++
			continue
		}
		m.manifestLifecycleMu.Lock()
		if tomb, ok := m.agentRevocations[key]; ok && tomb.Revision >= mf.Revision {
			m.manifestLifecycleMu.Unlock()
			revoked++
			dropped++
			continue
		}
		if mf.Revision > 0 && m.manifestSeenRev[key] > mf.Revision {
			m.manifestLifecycleMu.Unlock()
			stale++
			dropped++
			continue
		}
		if mf.Revision > m.manifestSeenRev[key] {
			m.manifestSeenRev[key] = mf.Revision
		}
		m.manifestLifecycleMu.Unlock()
		valid = append(valid, mf)
	}
	if dropped > 0 {
		m.publishMeshEvent(runtimeevents.KindMeshError, map[string]any{
			"stage":   "capability.agent_manifest",
			"error":   fmt.Sprintf("dropped %d invalid agent manifest(s)", dropped),
			"peer_id": from.String(),
			"expired": expired,
			"revoked": revoked,
			"stale":   stale,
		})
	}
	return valid
}

const (
	// moduleAdvertMaxBytes bounds one advert entry — the same bound the
	// module-side reader enforces on advert.json files.
	moduleAdvertMaxBytes = 16 << 10
	// moduleAdvertTotalMaxBytes bounds the whole ModuleAdverts map per
	// manifest; adverts are informational so oversized entries are dropped
	// rather than failing the manifest.
	moduleAdvertTotalMaxBytes = 64 << 10
)

// filterModuleAdverts drops module adverts that exceed the per-entry and
// total byte bounds. Runs after the outer signature check (the bytes were
// authentic — we simply decline to store oversized payloads).
func (m *Mesh) filterModuleAdverts(from peer.ID, adverts map[string]json.RawMessage) map[string]json.RawMessage {
	if len(adverts) == 0 {
		return adverts
	}
	total := 0
	dropped := 0
	for id, adv := range adverts {
		if len(adv) > moduleAdvertMaxBytes || total+len(adv) > moduleAdvertTotalMaxBytes {
			delete(adverts, id)
			dropped++
			continue
		}
		total += len(adv)
	}
	if dropped > 0 {
		m.publishMeshEvent(runtimeevents.KindMeshError, map[string]any{
			"stage":   "capability.module_advert",
			"error":   fmt.Sprintf("dropped %d oversized module advert(s)", dropped),
			"peer_id": from.String(),
		})
	}
	return adverts
}

// SetAgentLister sets the function used to enumerate local agent ids for
// capability advertisement. It is called each time a capability is built so
// reloads are reflected without further wiring.
func (m *Mesh) SetAgentLister(fn func() []string) {
	m.agentListerMu.Lock()
	defer m.agentListerMu.Unlock()
	m.agentLister = fn
}

// SetAgentManifestSource sets the function that supplies per-agent manifest
// fields (id, name, persona, models, skills). Each input is stamped with the
// node peer id and timestamp, signed with the node identity, embedded into
// the capability manifest, and passed to the manifest sink.
func (m *Mesh) SetAgentManifestSource(fn func() []agentmanifest.Input) {
	m.manifestMu.Lock()
	defer m.manifestMu.Unlock()
	m.manifestSource = fn
}

// SetManifestSink registers a callback invoked with each freshly signed
// local agent manifest (e.g. to persist it into the synced workspace).
func (m *Mesh) SetManifestSink(fn func(agentmanifest.Manifest)) {
	m.manifestMu.Lock()
	defer m.manifestMu.Unlock()
	m.manifestSink = fn
}

// SetManifestRevisionStore installs the lifecycle store that stamps
// revision/supersedes/expires_at on issued manifests (Track 161). Passing
// nil disables lifecycle fields — manifests keep the pre-lifecycle wire
// shape (revision 0, no expiry).
func (m *Mesh) SetManifestRevisionStore(store *agentmanifest.RevisionStore) {
	m.manifestMu.Lock()
	defer m.manifestMu.Unlock()
	m.manifestRevisionStore = store
}

// SetManifestRevocationSource registers a function supplying local
// revocation tombstones to embed in capability announces (e.g. the synced
// agents/ directory's *.revoked.json files).
func (m *Mesh) SetManifestRevocationSource(fn func() []agentmanifest.Revocation) {
	m.manifestMu.Lock()
	defer m.manifestMu.Unlock()
	m.manifestRevocationSource = fn
}

// SetAttestStore installs the bounded attestation receipt trail. Its
// contents embed into capability announces; inbound receipts from trusted
// peers ingest into it. Passing nil disables attestations entirely.
func (m *Mesh) SetAttestStore(store *attest.Store) {
	m.manifestMu.Lock()
	defer m.manifestMu.Unlock()
	m.attestStore = store
}

// AttestStore returns the installed receipt trail, or nil.
func (m *Mesh) AttestStore() *attest.Store {
	m.manifestMu.RLock()
	defer m.manifestMu.RUnlock()
	return m.attestStore
}

// IssueAttestation signs a with this node's identity, stamps the id, and
// appends it to the receipt trail. Returns the signed receipt.
func (m *Mesh) IssueAttestation(a *attest.Attestation) (*attest.Attestation, error) {
	store := m.AttestStore()
	if store == nil {
		return nil, fmt.Errorf("attestations not configured")
	}
	if err := a.Sign(m.PeerIDString(), m.id.PrivateKey); err != nil {
		return nil, err
	}
	if err := store.Append(a); err != nil {
		return nil, err
	}
	return a, nil
}

// Attestations returns the local receipt trail (oldest first).
func (m *Mesh) Attestations() ([]attest.Attestation, error) {
	store := m.AttestStore()
	if store == nil {
		return nil, fmt.Errorf("attestations not configured")
	}
	return store.All()
}

// Attestation returns one local receipt by id.
func (m *Mesh) Attestation(id string) (*attest.Attestation, error) {
	store := m.AttestStore()
	if store == nil {
		return nil, fmt.Errorf("attestations not configured")
	}
	return store.Get(id)
}

// SetModuleAdvertProvider sets the function that supplies per-module
// capability adverts (module id → advert JSON). The daemon wires the
// modules manager's reader over <module_dir>/advert.json. Called on every
// localCapability build so advert changes propagate on the next announce;
// a non-empty result opts the manifest into allows.market_serve.
func (m *Mesh) SetModuleAdvertProvider(fn func() map[string]json.RawMessage) {
	m.moduleAdvertProviderMu.Lock()
	defer m.moduleAdvertProviderMu.Unlock()
	m.moduleAdvertProvider = fn
}

// QueryCapability fetches the current capability from a trusted peer.
func (m *Mesh) QueryCapability(ctx context.Context, pid peer.ID) (Capability, error) {
	if !m.isTrusted(pid) {
		return Capability{}, fmt.Errorf("peer %s is not trusted", pid)
	}

	m.publishMeshEvent(runtimeevents.KindMeshCapabilityQueried, map[string]any{
		"peer_id":  pid.String(),
		"outgoing": true,
	})

	capability, err := m.cap.Query(ctx, pid)
	if err != nil {
		return Capability{}, err
	}
	if err := m.verifyCapability(pid, &capability); err != nil {
		return Capability{}, err
	}
	return capability, nil
}

// TrustAndDiscover trusts a peer, eagerly fetches its capability, stores it,
// and advertises the local capability back. It returns the fetched capability.
func (m *Mesh) TrustAndDiscover(ctx context.Context, pid peer.ID) (Capability, error) {
	m.TrustPeer(pid)

	capability, err := m.QueryCapability(ctx, pid)
	if err != nil {
		return Capability{}, err
	}

	m.SetCapability(pid, capability)
	m.advertiseTo(pid)
	return capability, nil
}

// SetCapability stores a capability received from a peer and journals its
// module adverts and economy terms so companion modules can discover
// peer-side services via <RHIZOME_HOME>/peer-adverts.json.
func (m *Mesh) SetCapability(pid peer.ID, c Capability) {
	m.capsMu.Lock()
	m.caps[pid] = c
	m.capsMu.Unlock()
	var econJSON json.RawMessage
	if c.Economy != nil {
		// Marshal failure is impossible for this value type, but a nil
		// marshal error path costs nothing — the journal just gets no
		// economy bytes for this announce.
		econJSON, _ = json.Marshal(c.Economy)
	}
	if err := peeradverts.Record(
		config.GetHome(), pid.String(), m.isTrusted(pid), c.ModuleAdverts, econJSON,
	); err != nil {
		logger.WarnCF("mesh", "peer advert journal write failed", map[string]any{
			"peer_id": pid.String(), "error": err.Error(),
		})
	}

	m.publishMeshEvent(runtimeevents.KindMeshCapabilityReceived, map[string]any{
		"peer_id":      pid.String(),
		"models_count": len(c.Models),
		"skills_count": len(c.Skills),
		"agents_count": len(c.Agents),
		"trusted":      m.isTrusted(pid),
	})
}

// PeerCapabilities returns the last known capability for a peer.
func (m *Mesh) PeerCapabilities(pid peer.ID) (Capability, bool) {
	m.capsMu.RLock()
	defer m.capsMu.RUnlock()
	c, ok := m.caps[pid]
	return c, ok
}

// PeerSatisfiesClaims reports whether the peer's advertised agent manifests
// satisfy every wanted claim pair for agentID ("" / "*" = any manifest).
// Used by explicit-peer commands (--require-claim) where no PickPeer
// filtering happens; the error names the unmet pairs for the operator.
func (m *Mesh) PeerSatisfiesClaims(pid peer.ID, agentID string, want map[string]string) error {
	if len(want) == 0 {
		return nil
	}
	c, ok := m.PeerCapabilities(pid)
	if ok && claimsSatisfied(c, agentID, want) {
		return nil
	}
	return fmt.Errorf(
		"peer %s does not satisfy required claims (missing %v)",
		pid, closestMissingClaims(c, want))
}

// ReceivedAgentManifests returns the agent manifests held from peers'
// capability announces (post-verification and lifecycle filtering).
func (m *Mesh) ReceivedAgentManifests() []agentmanifest.Manifest {
	m.capsMu.RLock()
	defer m.capsMu.RUnlock()
	var out []agentmanifest.Manifest
	for _, c := range m.caps {
		out = append(out, c.AgentManifests...)
	}
	return out
}

// ReceivedRevocations returns a copy of the ingested revocation tombstones
// keyed "<peer>|<agent>".
func (m *Mesh) ReceivedRevocations() map[string]agentmanifest.Revocation {
	m.manifestLifecycleMu.Lock()
	defer m.manifestLifecycleMu.Unlock()
	out := make(map[string]agentmanifest.Revocation, len(m.agentRevocations))
	for k, v := range m.agentRevocations {
		out[k] = v
	}
	return out
}

// CurrentManifestRevision returns the last committed manifest revision for
// agentID via the installed revision store (0 when none is installed or the
// agent was never issued).
func (m *Mesh) CurrentManifestRevision(agentID string) uint64 {
	m.manifestMu.RLock()
	store := m.manifestRevisionStore
	m.manifestMu.RUnlock()
	if store == nil {
		return 0
	}
	return store.Current(agentID)
}

// SignManifestRevocation signs a tombstone retiring `revision` of agentID
// under this node's identity.
func (m *Mesh) SignManifestRevocation(agentID string, revision uint64) (agentmanifest.Revocation, error) {
	r := agentmanifest.Revocation{AgentID: agentID, Revision: revision}
	if err := r.Sign(m.PeerIDString(), m.id.PrivateKey); err != nil {
		return r, err
	}
	return r, nil
}

// PeerManifestKey resolves a peer id string to the Ed25519 public key used
// to verify that peer's manifest and revocation signatures.
func (m *Mesh) PeerManifestKey(peerID string) (ed25519.PublicKey, bool) {
	pid, err := peer.Decode(peerID)
	if err != nil {
		return nil, false
	}
	pub := m.host.Peerstore().PubKey(pid)
	if pub == nil {
		return nil, false
	}
	raw, err := pub.Raw()
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil, false
	}
	return ed25519.PublicKey(raw), true
}

// peerAllowsUsageReport reports whether the peer's stored capability
// manifest advertises usage metering (allows.usage_report). Callers only
// set want_usage when this is true; absent or stale manifests negotiate off.
func (m *Mesh) peerAllowsUsageReport(pid peer.ID) bool {
	c, ok := m.PeerCapabilities(pid)
	return ok && c.Allows["usage_report"]
}

// peerEconAdvert returns the peer's advertised settlement terms from its
// stored capability manifest, or nil when it doesn't run the economy.
func (m *Mesh) peerEconAdvert(pid peer.ID) *config.EconAdvert {
	c, ok := m.PeerCapabilities(pid)
	if !ok {
		return nil
	}
	return c.Economy
}

// econTermsFor builds the caller-side negotiation for a peer: nil unless
// both sides opted in (local mesh.economy enabled AND the peer's stored
// manifest advertises terms). The unit prefers the caller's own unit when
// the callee accepts it; max_charge is the caller's resolved per-task cap —
// the minimum of the call's MaxCost override and max_cost_per_task.
func (m *Mesh) econTermsFor(pid peer.ID, callMax string) *econ.Terms {
	if !m.cfg.Economy.Enabled {
		return nil
	}
	adv := m.peerEconAdvert(pid)
	if adv == nil || adv.Unit == "" {
		return nil
	}
	unit := adv.Unit
	if econ.AcceptedUnits(&m.cfg.Economy)[unit] {
		// The caller's own unit is acceptable to the callee's sheet.
		accepted := map[string]bool{adv.Unit: true}
		for _, u := range adv.Accepts {
			accepted[u] = true
		}
		if accepted[m.cfg.Economy.Unit] {
			unit = m.cfg.Economy.Unit
		}
	}
	return &econ.Terms{
		Accept:    true,
		Unit:      unit,
		MaxCharge: econ.MinDecimal(callMax, m.cfg.Economy.MaxCostPerTask),
	}
}

// MaxCostFor resolves the spend cap that would bind a request sent to the
// given peer: the minimum of the call's max-cost override and
// mesh.economy.max_cost_per_task. It returns "" when the local economy is
// disabled, the peer advertises no economy terms (unpriced — no cap can
// bind), or no cap is configured at all (uncapped). Callers use it for
// pre-send price filtering; it mirrors what econTermsFor would negotiate.
func (m *Mesh) MaxCostFor(pid peer.ID, callMax string) string {
	if !m.cfg.Economy.Enabled {
		return ""
	}
	adv := m.peerEconAdvert(pid)
	if adv == nil || adv.Unit == "" {
		return ""
	}
	return econ.MinDecimal(callMax, m.cfg.Economy.MaxCostPerTask)
}

// econBills reports whether the callee would bill this caller: economy
// enabled and the peer on mesh.economy.bill_peers.
func (m *Mesh) econBills(from peer.ID) bool {
	return econ.IsBillable(&m.cfg.Economy, from.String())
}

// econCharge computes the signed charge receipt for a negotiated run.
func (m *Mesh) econCharge(terms *econ.Terms, usage *toolshared.RemoteUsage) *econ.Charge {
	if terms == nil {
		return nil
	}
	amount, truncated, err := econ.Compute(
		m.cfg.Economy.PriceSheet, usage, terms.MaxCharge)
	if err != nil {
		return nil
	}
	return &econ.Charge{
		Unit:        terms.Unit,
		Amount:      amount,
		Usage:       usage,
		SheetDigest: econ.SheetDigest(m.cfg.Economy.Advert()),
		Truncated:   truncated,
	}
}

// verifyCharge is the caller-side check on a sync response: an unsolicited
// charge (no negotiated terms) is a mismatch; a negotiated one must pass
// digest + recompute verification against the cached advert.
func (m *Mesh) verifyCharge(pid peer.ID, terms *econ.Terms, charge *econ.Charge) error {
	if charge == nil {
		return nil // callee didn't bill this caller
	}
	if terms == nil {
		return fmt.Errorf("%s unsolicited charge", econ.MismatchCharge)
	}
	adv := m.peerEconAdvert(pid)
	if adv == nil {
		return fmt.Errorf("%s no cached economy advert for peer", econ.MismatchCharge)
	}
	if charge.Unit != terms.Unit {
		return fmt.Errorf(
			"%s charge unit %q != negotiated unit %q",
			econ.MismatchCharge, charge.Unit, terms.Unit)
	}
	return econ.VerifyCharge(adv, charge)
}

// recordEconSent journals the negotiated terms for a submitted task so the
// result-path charge can be verified against what was actually sent. A nil
// terms entry still records the task: a charge arriving for it was never
// negotiated and is treated as unsolicited.
func (m *Mesh) recordEconSent(taskID string, terms *econ.Terms, corrID string) {
	if taskID == "" {
		return
	}
	m.econSentMu.Lock()
	defer m.econSentMu.Unlock()
	if len(m.econSent) >= maxEconSent {
		for k := range m.econSent { // arbitrary eviction — map order is fine
			delete(m.econSent, k)
			break
		}
	}
	m.econSent[taskID] = econSentRecord{terms: terms, corrID: corrID}
}

// popEconSent returns and drops the recorded terms for a task id. The ok
// result distinguishes "task journaled with no negotiated terms" from
// "task never seen through this mesh" (foreign id or evicted record).
func (m *Mesh) popEconSent(taskID string) (econSentRecord, bool) {
	m.econSentMu.Lock()
	defer m.econSentMu.Unlock()
	r, ok := m.econSent[taskID]
	delete(m.econSent, taskID)
	return r, ok
}

// verifyTaskCharge is the result-path check: the charge must bind to the
// peer's cached advert (digest + recompute bound). When the sent terms are
// still on record the charge must also bill in the negotiated unit — and a
// charge for a task we journaled without terms was never negotiated.
func (m *Mesh) verifyTaskCharge(pid peer.ID, taskID string, charge *econ.Charge) (econSentRecord, error) {
	// Pop unconditionally — a terminal task never needs the journal again,
	// and the corrID feeds the payable ledger entry.
	sent, journaled := m.popEconSent(taskID)
	if charge == nil {
		return sent, nil
	}
	if journaled && sent.terms == nil {
		return sent, fmt.Errorf("%s unsolicited charge", econ.MismatchCharge)
	}
	adv := m.peerEconAdvert(pid)
	if adv == nil {
		return sent, fmt.Errorf("%s no cached economy advert for peer", econ.MismatchCharge)
	}
	if sent.terms != nil && charge.Unit != sent.terms.Unit {
		return sent, fmt.Errorf(
			"%s charge unit %q != negotiated unit %q",
			econ.MismatchCharge, charge.Unit, sent.terms.Unit)
	}
	return sent, econ.VerifyCharge(adv, charge)
}

// defaultLedgerPath returns the bilateral ledger location under RHIZOME_HOME.
func defaultLedgerPath() string {
	home := config.GetHome()
	if home == "" {
		return ""
	}
	return filepath.Join(home, econ.LedgerFileName)
}

// recordEconCharge writes one bilateral ledger line for a completed billed
// run — receivable on the callee that emitted the charge, payable on the
// caller that verified it — plus the audit line and runtime event. Advisory
// like the audit trail: a ledger write failure never breaks serving.
func (m *Mesh) recordEconCharge(
	dir econ.Direction,
	peerID, taskID, corrID string,
	charge *econ.Charge,
	result *toolshared.ToolResult,
) {
	if m == nil || charge == nil || m.econLedger == nil || !m.cfg.Economy.Enabled {
		return
	}
	e := econ.Entry{
		PeerID:        peerID,
		Direction:     dir,
		TaskID:        taskID,
		CorrelationID: corrID,
		Unit:          charge.Unit,
		Amount:        charge.Amount,
		Usage:         charge.Usage,
		SheetDigest:   charge.SheetDigest,
		State:         econ.StateAccrued,
	}
	if result != nil {
		if raw, err := json.Marshal(result); err == nil {
			sum := sha256.Sum256(raw)
			e.ResultSHA256 = hex.EncodeToString(sum[:])
		}
	}
	rec, err := m.econLedger.Record(e)
	if err != nil {
		logger.WarnCF("mesh", "economy ledger write failed", map[string]any{
			"peer_id": peerID, "error": err.Error(),
		})
		return
	}
	entry := map[string]any{
		"ts":           time.Now().UTC().Format(time.RFC3339Nano),
		"peer_id":      peerID,
		"op":           "econ.charge",
		"ref":          taskID,
		"status":       string(rec.State),
		"direction":    string(dir),
		"unit":         charge.Unit,
		"amount":       charge.Amount,
		"entry_id":     rec.EntryID,
		"sheet_digest": charge.SheetDigest,
		"outcome":      OutcomeCompleted,
	}
	if corrID != "" {
		entry["correlation_id"] = corrID
	}
	m.publishMeshEvent(runtimeevents.KindMeshEconCharge, entry)
	if m.auditLog != nil {
		m.auditLog.Log(entry)
	}
	// The charge converged — book an econ_charge completion against the
	// peer (counters only; the ledger is the per-charge record) and, on
	// the payable side, check whether the balance just crossed
	// settle_threshold — the advisory "time to settle" edge.
	m.recordEconOp(peerID, OpEconCharge, true, nil)
	if dir == econ.DirectionPayable {
		m.checkSettleDue(peerID, charge)
	}
}

// agentManifestIndex maps agent id to manifest fingerprint for status views.
func agentManifestIndex(c Capability) map[string]string {
	if len(c.AgentManifests) == 0 {
		return nil
	}
	out := make(map[string]string, len(c.AgentManifests))
	for i := range c.AgentManifests {
		out[c.AgentManifests[i].AgentID] = c.AgentManifests[i].Fingerprint()
	}
	return out
}

// TrustPeer adds a peer to the trust set.
func (m *Mesh) TrustPeer(pid peer.ID) {
	m.trustMu.Lock()
	defer m.trustMu.Unlock()
	m.trust[pid] = true
}

// UntrustPeer removes a peer from the trust set.
func (m *Mesh) UntrustPeer(pid peer.ID) {
	m.trustMu.Lock()
	defer m.trustMu.Unlock()
	delete(m.trust, pid)
}

// isTrusted reports whether a peer is in the local trust set.
func (m *Mesh) isTrusted(pid peer.ID) bool {
	return m.IsTrusted(pid)
}

// IsTrusted reports whether a peer is in the local trust set.
func (m *Mesh) IsTrusted(pid peer.ID) bool {
	m.trustMu.RLock()
	defer m.trustMu.RUnlock()
	return m.trust[pid]
}

// Host exposes the underlying libp2p host for transports layered on the
// mesh (module stream bridge, remote ACP serving). Nil-safe like the rest
// of the mesh surface.
func (m *Mesh) Host() host.Host {
	if m == nil || m.node == nil {
		return nil
	}
	return m.node.Host()
}

// IsConnected reports whether the peer currently has an open connection.
func (m *Mesh) IsConnected(pid peer.ID) bool {
	if m == nil || m.node == nil {
		return false
	}
	return m.node.Host().Network().Connectedness(pid) != libnet.NotConnected
}

// Disconnect closes any open connection to the peer.
func (m *Mesh) Disconnect(pid peer.ID) error {
	if m == nil || m.node == nil {
		return nil
	}
	return m.node.Disconnect(pid)
}

// NetworkStatus returns a combined snapshot of the local mesh/DHT state.
// If m is nil, it returns an empty status (callers should decide how to render).
func (m *Mesh) NetworkStatus(identityPath string) NetworkStatus {
	if m == nil {
		return NetworkStatus{}
	}

	out := NetworkStatus{
		Name:      m.name,
		NodeIndex: m.id.NodeIndex,
		PeerID:    m.id.PeerID,
		Identity:  identityPath,
	}
	if m.node != nil {
		out.PeerID = m.node.PeerID()
		out.Reachability = m.node.ReachabilityString()
		out.Addrs = m.node.BootstrapAddrs()
		if relayed := m.node.RelayedAddrs(); len(relayed) > 0 {
			out.RelayedAddrs = relayed
		}
		peers := m.node.ConnectedPeers()
		out.Peers = make([]PeerStatus, 0, len(peers))
		for _, pid := range peers {
			ps := PeerStatus{PeerID: pid.String()}
			for _, a := range m.node.Host().Peerstore().Addrs(pid) {
				ps.Addrs = append(ps.Addrs, a.String())
			}
			ps.Trusted = m.IsTrusted(pid)
			m.fillPeerObservability(&ps, pid)
			if capability, ok := m.PeerCapabilities(pid); ok {
				pc := PeerCapability{}
				if len(capability.Models) > 0 {
					pc.Models = capability.Models
				}
				if len(capability.Skills) > 0 {
					pc.Skills = capability.Skills
				}
				if len(capability.Agents) > 0 {
					pc.Agents = capability.Agents
				}
				if len(capability.ShareableSkills) > 0 {
					pc.ShareableSkills = capability.ShareableSkills
				}
				pc.ActiveTasks = capability.ActiveTasks
				pc.AgentManifests = agentManifestIndex(capability)
				pc.Role = capability.Role
				ps.Capability = pc
			}
			out.Peers = append(out.Peers, ps)
		}
		if totals := m.node.BandwidthTotals(); totals.TotalIn != 0 || totals.TotalOut != 0 {
			out.Bandwidth = &BandwidthView{
				TotalIn:  totals.TotalIn,
				TotalOut: totals.TotalOut,
				RateIn:   totals.RateIn,
				RateOut:  totals.RateOut,
			}
		}
		dht := m.node.DHTStatus()
		if dht.Rendezvous != "" {
			out.DHT = &dht
		}
	}
	return out
}

// fillPeerObservability populates the conns/latency/score/bandwidth fields on
// a PeerStatus. Everything here is best-effort: absent data stays empty.
func (m *Mesh) fillPeerObservability(ps *PeerStatus, pid peer.ID) {
	h := m.node.Host()
	if h == nil {
		return
	}

	for _, conn := range h.Network().ConnsToPeer(pid) {
		info := PeerConnInfo{
			RemoteMultiaddr: conn.RemoteMultiaddr().String(),
			Direction:       strings.ToLower(conn.Stat().Direction.String()),
			Transport:       detectTransport(conn.RemoteMultiaddr().String()),
			StreamCount:     len(conn.GetStreams()),
		}
		if opened := conn.Stat().Opened; !opened.IsZero() {
			info.OpenedAt = opened.UTC().Format(time.RFC3339)
		}
		ps.Conns = append(ps.Conns, info)
	}

	if lat := h.Peerstore().LatencyEWMA(pid); lat > 0 {
		ps.LatencyMs = float64(lat) / float64(time.Millisecond)
	}

	econView := m.peerEconView(pid.String())
	if m.scoreStore != nil {
		if sc, ok := m.scoreStore.Get(pid); ok || econView != nil {
			ps.Score = &PeerScoreView{
				Successes:    sc.Successes,
				Failures:     sc.Failures,
				AvgLatencyMs: float64(sc.AvgLatency) / float64(time.Millisecond),
				LastError:    sc.LastError,
				Score:        sc.Score(),
				Ops:          sc.OpStats,
				Outcomes:     sc.Outcomes,
				Econ:         econView,
			}
			if decay := sc.DecayFactor(); decay < 1 {
				ps.Score.Decay = &decay
			}
			if !sc.LastSeen.IsZero() {
				ps.LastSeen = sc.LastSeen.UTC().Format(time.RFC3339)
			}
		}
	}

	if bw := m.node.BandwidthForPeer(pid); bw.TotalIn != 0 || bw.TotalOut != 0 {
		ps.Bandwidth = &BandwidthView{
			TotalIn:  bw.TotalIn,
			TotalOut: bw.TotalOut,
			RateIn:   bw.RateIn,
			RateOut:  bw.RateOut,
		}
	}
}

// detectTransport infers the transport from a connection's remote multiaddr.
func detectTransport(remoteAddr string) string {
	switch {
	case strings.Contains(remoteAddr, "/p2p-circuit"):
		return "relay"
	case strings.Contains(remoteAddr, "/quic"):
		return "quic"
	case strings.Contains(remoteAddr, "/tcp"):
		return "tcp"
	default:
		return "other"
	}
}

// Role reports the node's mesh participation tier ("full" or "worker").
func (m *Mesh) Role() string {
	if m == nil {
		return config.MeshRoleFull
	}
	return m.cfg.EffectiveRole()
}

// PeerScore returns the recorded quality score for a peer.
func (m *Mesh) PeerScore(pid peer.ID) (PeerScore, bool) {
	if m == nil || m.scoreStore == nil {
		return PeerScore{}, false
	}
	return m.scoreStore.Get(pid)
}

// Bounds on the peer_score bridge action's free-form fields — the hello is
// already capped at 4 KiB; these keep junk out of the persisted ref list.
const (
	maxOutcomeRefLen      = 128
	maxOutcomeValueHashLn = 64
)

// RecordPeerOutcome validates and records a market-session outcome reported
// through the module bridge's peer_score action. op must be a market op
// label; outcome must be a known label; the ref fields are bounded and never
// carry raw amounts (valueHash is a commitment). Errors here are reported
// back to the module over the bridge response.
func (m *Mesh) RecordPeerOutcome(
	pid peer.ID, op, outcome, sessionID, valueHash string,
) error {
	if m == nil || m.scoreStore == nil {
		return fmt.Errorf("mesh not running")
	}
	switch op {
	case OpMarketBuy, OpMarketSell:
	default:
		return fmt.Errorf("peer_score: unknown op %q", op)
	}
	if !ValidMarketOutcome(outcome) {
		return fmt.Errorf("peer_score: unknown outcome %q", outcome)
	}
	if len(sessionID) > maxOutcomeRefLen || len(valueHash) > maxOutcomeValueHashLn {
		return fmt.Errorf("peer_score: field exceeds bounds")
	}
	m.scoreStore.RecordOutcome(pid, op, outcome, sessionID, valueHash)
	return nil
}

// DHTProvide advertises this node on a namespaced rendezvous (the market
// tier). Clean error when the node's DHT is disabled — callers surface it
// as a refusal, never a hang.
func (m *Mesh) DHTProvide(ctx context.Context, ns string) error {
	if m == nil || m.node == nil {
		return fmt.Errorf("mesh not running")
	}
	return m.node.DHTProvide(ctx, ns)
}

// DHTFindProviders queries the DHT for providers of a namespaced
// rendezvous. Returns AddrInfos (peer id + observed addrs); no dialing.
func (m *Mesh) DHTFindProviders(
	ctx context.Context, ns string,
) ([]peer.AddrInfo, error) {
	if m == nil || m.node == nil {
		return nil, fmt.Errorf("mesh not running")
	}
	return m.node.DHTFindProviders(ctx, ns)
}

// TrustedPeers returns the list of trusted peer IDs.
func (m *Mesh) TrustedPeers() []peer.ID {
	m.trustMu.RLock()
	defer m.trustMu.RUnlock()
	out := make([]peer.ID, 0, len(m.trust))
	for pid := range m.trust {
		out = append(out, pid)
	}
	return out
}

// ConnectedTrustedPeers returns trusted peers that are currently connected.
func (m *Mesh) ConnectedTrustedPeers() []peer.ID {
	trusted := make(map[peer.ID]bool)
	for _, pid := range m.TrustedPeers() {
		trusted[pid] = true
	}
	out := make([]peer.ID, 0, len(m.node.ConnectedPeers()))
	for _, pid := range m.node.ConnectedPeers() {
		if trusted[pid] {
			out = append(out, pid)
		}
	}
	return out
}

// Requirements constrains peer selection to manifests advertising the
// required classes. Within one class the match is any-of: a peer satisfies
// the requirement when its manifest advertises at least one listed entry.
// An empty list means "no constraint"; a manifest that omits a class
// entirely never satisfies a requirement for it — peers with
// advertise_models/advertise_skills off are invisible to
// requirement-filtered picks.
type Requirements struct {
	// Models limits picking to peers advertising one of these models.
	Models []string
	// Skills limits picking to peers advertising one of these skills in
	// either skills or shareable_skills.
	Skills []string
	// Claims limits picking to peers whose target-agent manifest claims
	// satisfy every key=value pair (all-of exact-match, no globs). A peer
	// advertising no manifest claims for the agent never satisfies a
	// non-empty Claims requirement.
	Claims map[string]string
}

// Empty reports whether the requirements constrain picking at all.
func (r Requirements) Empty() bool {
	return len(r.Models) == 0 && len(r.Skills) == 0 && len(r.Claims) == 0
}

// String renders the constraint for errors and logs.
func (r Requirements) String() string {
	var parts []string
	if len(r.Models) > 0 {
		parts = append(parts, fmt.Sprintf("models=%v", r.Models))
	}
	if len(r.Skills) > 0 {
		parts = append(parts, fmt.Sprintf("skills=%v", r.Skills))
	}
	if len(r.Claims) > 0 {
		parts = append(parts, fmt.Sprintf("claims=%v", sortedClaims(r.Claims)))
	}
	return strings.Join(parts, ", ")
}

// sortedClaims renders a claims map as sorted key=value pairs for stable
// error/log output.
func sortedClaims(claims map[string]string) []string {
	keys := make([]string, 0, len(claims))
	for k := range claims {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+claims[k])
	}
	return out
}

// claimsSatisfied reports whether the capability's agent manifests include
// one for agentID (or any manifest when agentID is empty/"*") whose claims
// satisfy every wanted key=value pair. Absence never satisfies: a peer
// advertising no claims for the agent fails a non-empty requirement.
func claimsSatisfied(c Capability, agentID string, want map[string]string) bool {
	if len(want) == 0 {
		return true
	}
	for i := range c.AgentManifests {
		mf := &c.AgentManifests[i]
		if agentID != "" && agentID != "*" && mf.AgentID != agentID {
			continue
		}
		if manifestClaimsSatisfy(mf.Claims, want) {
			return true
		}
	}
	return false
}

// manifestClaimsSatisfy is the all-of exact-match predicate shared by
// outbound peer picking and inbound ACL admission.
func manifestClaimsSatisfy(have, want map[string]string) bool {
	for k, v := range want {
		if have[k] != v {
			return false
		}
	}
	return true
}

// missingClaims lists the wanted key=value pairs absent from have — the
// audit/error detail for a claim_mismatch rejection.
func missingClaims(have, want map[string]string) []string {
	var out []string
	for _, kv := range sortedClaims(want) {
		k := strings.SplitN(kv, "=", 2)[0]
		if have[k] != want[k] {
			out = append(out, kv)
		}
	}
	return out
}

// reqSuffix renders a " satisfying requirements (…)" clause for
// no-capable-peer errors, or "" for unconstrained picks.
func reqSuffix(req Requirements) string {
	if req.Empty() {
		return ""
	}
	return fmt.Sprintf(" satisfying requirements (%s)", req)
}

// PickPeer selects a connected, trusted peer able to run agentID for the
// given op ("delegate" or "spawn"). Candidates must have advertised a
// capability manifest listing the agent (or "*") and allowing the op. Peers
// are ranked by connection quality — direct connections beat relayed ones —
// then by fewest advertised active tasks, then by persisted call quality
// scores, with the peer id as a deterministic tiebreak. The returned
// capability is the manifest the decision was based on.
func (m *Mesh) PickPeer(agentID, op string) (peer.ID, Capability, error) {
	return m.PickPeerWith(agentID, op, Requirements{})
}

// PickPeerWith is PickPeer additionally constrained to manifests that
// satisfy req.
func (m *Mesh) PickPeerWith(agentID, op string, req Requirements) (peer.ID, Capability, error) {
	return m.PickPeerWithCost(agentID, op, req, "")
}

// PickPeerWithCost is PickPeerWith additionally constrained by a per-call
// spend cap: candidates whose advertised min_charge exceeds the resolved
// cap (min of maxCost and mesh.economy.max_cost_per_task) are dropped, and
// cheaper advertised sheets get a bounded score bonus. An empty maxCost
// picks exactly like PickPeerWith (config cap alone still applies).
func (m *Mesh) PickPeerWithCost(
	agentID, op string,
	req Requirements,
	maxCost string,
) (peer.ID, Capability, error) {
	candidates := m.rankedCandidates(agentID, op, req, nil, maxCost)
	if len(candidates) == 0 {
		return "", Capability{}, fmt.Errorf(
			"no trusted, connected peer advertises agent %q for op %q%s",
			agentID, op, reqSuffix(req))
	}
	return candidates[0].PID, candidates[0].Cap, nil
}

// PickPeerRanked returns all connected, trusted, capable peers for the given
// agent and op, sorted from best to worst by the same scoring logic used in
// PickPeer. Peers in exclude are omitted.
func (m *Mesh) PickPeerRanked(agentID, op string, exclude map[peer.ID]bool) []RankedPeer {
	return m.rankedCandidates(agentID, op, Requirements{}, exclude, "")
}

// PickPeerRankedWith is PickPeerRanked additionally constrained to manifests
// that satisfy req.
func (m *Mesh) PickPeerRankedWith(
	agentID, op string,
	req Requirements,
	exclude map[peer.ID]bool,
) []RankedPeer {
	return m.rankedCandidates(agentID, op, req, exclude, "")
}

// PickPeerRankedWithCost is PickPeerRankedWith additionally constrained by a
// per-call spend cap — over-priced candidates are filtered before dispatch
// and cheaper advertised sheets earn a bounded ranking bonus.
func (m *Mesh) PickPeerRankedWithCost(
	agentID, op string,
	req Requirements,
	exclude map[peer.ID]bool,
	maxCost string,
) []RankedPeer {
	return m.rankedCandidates(agentID, op, req, exclude, maxCost)
}

// costRankBonusMax bounds the price-aware ranking term. It sits above the
// quality contribution (PeerScore.Score()/10 ≤ ~100) and the typical
// active-task delta, so a cheaper advertised sheet wins among
// score-comparable candidates, but far below the role (1<<19) and
// connectivity (1<<20) terms it can never flip.
const costRankBonusMax = 1 << 8

// rankedCandidates builds the list of connected, trusted peers that can serve
// the given agent/op. It filters by advertised capability, drops candidates
// whose advertised min_charge exceeds the caller's resolved spend cap
// (price_floor:-eligible before a request is ever sent), and sorts by the
// composite routing score plus a bounded cheaper-is-better bonus. Peers
// without an economy advert are treated as cost zero — never filtered and
// never deprioritized.
func (m *Mesh) rankedCandidates(
	agentID, op string,
	req Requirements,
	exclude map[peer.ID]bool,
	maxCost string,
) []RankedPeer {
	maxCap := ""
	if m.cfg.Economy.Enabled {
		maxCap = econ.MinDecimal(maxCost, m.cfg.Economy.MaxCostPerTask)
	}

	var out []RankedPeer
	ests := map[peer.ID]*big.Rat{}
	var minEst *big.Rat
	for _, pid := range m.ConnectedTrustedPeers() {
		if exclude[pid] {
			continue
		}
		c, ok := m.PeerCapabilities(pid)
		if !ok || !capabilityServes(c, agentID, op, req) {
			continue
		}
		if economyBuild {
			if adv := m.peerEconAdvert(pid); adv != nil {
				if maxCap != "" &&
					econ.PriceFloorExceeded(adv.PriceSheet.MinCharge, maxCap) {
					continue
				}
				// est_cost: the zero-usage charge — max(min_charge, per_task).
				if est, _, err := econ.Compute(adv.PriceSheet, nil, ""); err == nil {
					if r, ok := econ.ParseDecimal(est); ok && r.Sign() > 0 {
						ests[pid] = r
						if minEst == nil || r.Cmp(minEst) < 0 {
							minEst = r
						}
					}
				}
			}
		}
		var score int64
		if m.node.Connectedness(pid) == libnet.Connected {
			score += 1 << 20
		}
		// Role bonus sits below the direct-connection term so a down or
		// saturated worker still loses to a healthy full node.
		if m.cfg.Routing.RoleAware {
			score += roleScoreBonus(op, c.Role)
		}
		score -= int64(c.ActiveTasks)
		if m.scoreStore != nil {
			if sc, ok := m.scoreStore.Get(pid); ok {
				// Score() is a positive quality metric. Scale it down so
				// it does not outweigh the connection/active-tasks signals.
				score += int64(sc.Score() / 10)
			}
		}
		out = append(out, RankedPeer{PID: pid, Cap: c, Score: score})
	}
	// Bounded cost term: free/unpriced candidates and the cheapest priced
	// candidate get the full bonus; pricier candidates scale down
	// proportionally (min_est/est). A zero-est priced sheet counts as free.
	for i := range out {
		est, priced := ests[out[i].PID]
		if !priced || est.Sign() == 0 || minEst == nil {
			out[i].Score += costRankBonusMax
			continue
		}
		ratio := new(big.Rat).Quo(minEst, est)
		bonus := new(big.Rat).Mul(big.NewRat(costRankBonusMax, 1), ratio)
		out[i].Score += new(big.Int).Quo(bonus.Num(), bonus.Denom()).Int64()
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].PID.String() < out[j].PID.String()
	})
	return out
}

// roleScoreBonus returns the role-aware ranking bump for a candidate: task
// ops (delegate/spawn) prefer workers, infra ops (sync, …) prefer full
// nodes. The bonus stays below the 1<<20 direct-connection term so it
// breaks ties rather than overriding connectivity.
func roleScoreBonus(op, role string) int64 {
	const bonus = 1 << 19
	taskOp := op == "delegate" || op == "spawn"
	// Manifests omit role for full nodes — normalize to "full".
	if role == "" {
		role = config.MeshRoleFull
	}
	if taskOp == (role == config.MeshRoleWorker) {
		return bonus
	}
	return 0
}

// capabilityServes reports whether a manifest allows the op, lists the
// requested agent, and satisfies req. An empty agentID matches any manifest;
// a manifest that omits a required class (models, skills) never satisfies a
// requirement for it.
func capabilityServes(c Capability, agentID, op string, req Requirements) bool {
	if op != "" {
		if allowed, ok := c.Allows[op]; !ok || !allowed {
			return false
		}
	}
	if len(req.Models) > 0 && !slicesOverlap(req.Models, c.Models) {
		return false
	}
	if len(req.Skills) > 0 &&
		!slicesOverlap(req.Skills, c.Skills) &&
		!slicesOverlap(req.Skills, c.ShareableSkills) {
		return false
	}
	if len(req.Claims) > 0 && !claimsSatisfied(c, agentID, req.Claims) {
		return false
	}
	if agentID == "" {
		return true
	}
	for _, a := range c.Agents {
		if a == agentID || a == "*" {
			return true
		}
	}
	return false
}

// slicesOverlap reports whether required shares at least one entry with
// advertised. Requirement classes are any-of: one matching entry satisfies.
func slicesOverlap(required, advertised []string) bool {
	for _, r := range required {
		if slices.Contains(advertised, r) {
			return true
		}
	}
	return false
}

func (m *Mesh) verifyRequest(from peer.ID, req agentrpc.Request) error {
	if len(req.Signature) == 0 {
		return fmt.Errorf("missing signature")
	}
	sig := req.Signature
	req.Signature = nil
	defer func() { req.Signature = sig }()

	payload, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("encode request: %w", err)
	}

	pub := m.host.Peerstore().PubKey(from)
	if pub == nil {
		return fmt.Errorf("no public key for peer %s", from)
	}
	ok, err := pub.Verify(payload, sig)
	if err != nil {
		return fmt.Errorf("verify request signature: %w", err)
	}
	if !ok {
		return fmt.Errorf("invalid request signature from peer %s", from)
	}
	if m.cfg.RequireInferenceToken {
		if err := m.checkInferenceToken(from, req); err != nil {
			return err
		}
	}
	return nil
}

// MintCallToken issues an InferenceToken grant under this node's identity
// for peers that enforce mesh.require_inference_token. The caller embeds
// the JSON on agentrpc.Request.InferenceToken.
func (m *Mesh) MintCallToken(
	subject, model string, maxTokens int, ttl time.Duration,
) (*InferenceToken, error) {
	return MintInferenceToken(m.id.PrivateKey, m.node.ID(), subject, model, maxTokens, ttl)
}

// checkInferenceToken enforces mesh.require_inference_token: the request
// must carry a signed InferenceToken grant from a trusted issuer covering
// the requested model, with a subject naming this request's agent or the
// calling peer. Token nonces are bounded by expiry — the request's own
// nonce/timestamp replay guard still applies independently.
func (m *Mesh) checkInferenceToken(from peer.ID, req agentrpc.Request) error {
	if len(req.InferenceToken) == 0 {
		return fmt.Errorf("inference_token: request carries no capability token")
	}
	var tok InferenceToken
	if err := json.Unmarshal(req.InferenceToken, &tok); err != nil {
		return fmt.Errorf("inference_token: decode: %v", err)
	}
	issuer, err := peer.Decode(tok.Issuer)
	if err != nil {
		return fmt.Errorf("inference_token: bad issuer %q", tok.Issuer)
	}
	if !m.isTrusted(issuer) {
		return fmt.Errorf("inference_token: untrusted issuer %s", tok.Issuer)
	}
	pub, ok := m.PeerManifestKey(tok.Issuer)
	if !ok {
		return fmt.Errorf("inference_token: no key for issuer %s", tok.Issuer)
	}
	if err := tok.Verify(pub, time.Now()); err != nil {
		return fmt.Errorf("inference_token: %w", err)
	}
	if tok.Subject != "" && tok.Subject != req.TargetAgentID && tok.Subject != from.String() {
		return fmt.Errorf(
			"inference_token: subject %q does not cover agent %q",
			tok.Subject, req.TargetAgentID)
	}
	if !tok.AuthorizeModel(req.Model) {
		return fmt.Errorf(
			"inference_token: model %q not covered by token for %q",
			req.Model, tok.Model)
	}
	return nil
}

func newCorrelationID() string {
	return randomHexToken()
}

// signResponse signs the response payload with the local node key.
func (m *Mesh) signResponse(resp *agentrpc.Response) error {
	// Zero out any existing signature so it is not part of the payload.
	resp.Signature = nil
	payload, err := json.Marshal(resp)
	if err != nil {
		return fmt.Errorf("encode response: %w", err)
	}
	resp.Signature = identity.Sign(m.id.PrivateKey, payload)
	return nil
}

// verifyResponse verifies the response signature with the peer's public key.
func (m *Mesh) verifyResponse(pid peer.ID, resp *agentrpc.Response) error {
	if len(resp.Signature) == 0 {
		return fmt.Errorf("missing response signature")
	}
	sig := resp.Signature
	resp.Signature = nil
	defer func() { resp.Signature = sig }()

	payload, err := json.Marshal(resp)
	if err != nil {
		return fmt.Errorf("encode response: %w", err)
	}

	pub := m.host.Peerstore().PubKey(pid)
	if pub == nil {
		return fmt.Errorf("no public key for peer %s", pid)
	}
	ok, err := pub.Verify(payload, sig)
	if err != nil {
		return fmt.Errorf("verify response signature: %w", err)
	}
	if !ok {
		return fmt.Errorf("invalid response signature from peer %s", pid)
	}
	return nil
}

// CapsTransport handles the capability exchange protocol.
type CapsTransport struct {
	host          host.Host
	handler       func(peer.ID, Capability)
	isTrusted     func(peer.ID) bool
	getCapability func() Capability
	onQueried     func(peer.ID, bool)
}

// NewCapsTransport creates a new capability transport.
func NewCapsTransport(h host.Host, handler func(peer.ID, Capability)) *CapsTransport {
	return NewCapsTransportWithPolicy(h, handler, nil, nil, nil)
}

// NewCapsTransportWithPolicy creates a capability transport with an optional
// trust policy for responding to capability queries. If isTrusted or
// getCapability are nil, the transport will not respond to queries.
func NewCapsTransportWithPolicy(
	h host.Host,
	handler func(peer.ID, Capability),
	isTrusted func(peer.ID) bool,
	getCapability func() Capability,
	onQueried func(peer.ID, bool),
) *CapsTransport {
	return &CapsTransport{
		host:          h,
		handler:       handler,
		isTrusted:     isTrusted,
		getCapability: getCapability,
		onQueried:     onQueried,
	}
}

// Start registers the capability protocol and blocks until the context is done.
func (c *CapsTransport) Start(ctx context.Context) error {
	c.host.SetStreamHandler(CapsProtocolID, c.handleStream)
	<-ctx.Done()
	c.host.RemoveStreamHandler(CapsProtocolID)
	return ctx.Err()
}

// Supported reports whether the peer supports the capability protocol by
// attempting to open a stream. This is more reliable than waiting for the
// peerstore to be updated by an identify push.
func (c *CapsTransport) Supported(ctx context.Context, pid peer.ID, timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	s, err := p2putil.OpenProtocolStream(ctx, c.host, pid, CapsProtocolID, timeout)
	if err != nil {
		return false
	}
	_ = s.Close()
	return true
}

// Send pushes a capability manifest to a peer. OpenProtocolStream performs
// the protocol negotiation and retries while the remote handler is
// registering, so no separate Supported pre-check is needed.
func (c *CapsTransport) Send(ctx context.Context, pid peer.ID, capability Capability) error {
	s, err := p2putil.OpenProtocolStream(ctx, c.host, pid, CapsProtocolID, 15*time.Second)
	if err != nil {
		return fmt.Errorf("open caps stream: %w", err)
	}
	defer func() { _ = s.Close() }()

	w := bufio.NewWriter(s)
	data, err := json.Marshal(capability)
	if err != nil {
		return fmt.Errorf("encode capability: %w", err)
	}
	if err := stream.WriteFrame(w, capFrameAnnounce, data); err != nil {
		return fmt.Errorf("write capability: %w", err)
	}
	return w.Flush()
}

func (c *CapsTransport) handleStream(s libnet.Stream) {
	defer func() { _ = s.Close() }()

	r := bufio.NewReader(s)
	typ, payload, err := stream.ReadFrame(r)
	if err != nil {
		return
	}

	switch typ {
	case capFrameAnnounce:
		var capability Capability
		if err := json.Unmarshal(payload, &capability); err != nil {
			return
		}
		c.handler(s.Conn().RemotePeer(), capability)

	case capFrameQuery:
		c.handleQuery(s, r)

	case capFrameResponse:
		// Response frames are read by the client in Query; the server ignores them.
	}
}

func (c *CapsTransport) handleQuery(s libnet.Stream, r *bufio.Reader) {
	remote := s.Conn().RemotePeer()

	if c.isTrusted != nil && !c.isTrusted(remote) {
		if c.onQueried != nil {
			c.onQueried(remote, false)
		}
		// Untrusted peers get no response. The stream will be closed.
		return
	}

	if c.onQueried != nil {
		c.onQueried(remote, true)
	}

	var capability Capability
	if c.getCapability != nil {
		capability = c.getCapability()
	}

	data, err := json.Marshal(capability)
	if err != nil {
		return
	}

	w := bufio.NewWriter(s)
	if err := stream.WriteFrame(w, capFrameResponse, data); err != nil {
		return
	}
	_ = w.Flush()
}

// Query requests a capability from a peer. It blocks until the peer responds
// or the context is canceled. The trust check is the caller's responsibility.
// OpenProtocolStream performs the protocol negotiation and retries while the
// remote handler is registering, so no separate Supported pre-check is needed.
func (c *CapsTransport) Query(ctx context.Context, pid peer.ID) (Capability, error) {
	s, err := p2putil.OpenProtocolStream(ctx, c.host, pid, CapsProtocolID, 15*time.Second)
	if err != nil {
		return Capability{}, fmt.Errorf("open caps stream: %w", err)
	}
	defer func() { _ = s.Close() }()

	w := bufio.NewWriter(s)
	if err := stream.WriteFrame(w, capFrameQuery, nil); err != nil {
		return Capability{}, fmt.Errorf("write query: %w", err)
	}
	if err := w.Flush(); err != nil {
		return Capability{}, fmt.Errorf("flush query: %w", err)
	}

	r := bufio.NewReader(s)
	typ, payload, err := stream.ReadFrame(r)
	if err != nil {
		return Capability{}, fmt.Errorf("read response: %w", err)
	}
	if typ != capFrameResponse {
		return Capability{}, fmt.Errorf("unexpected caps frame type: %d", typ)
	}

	var capability Capability
	if err := json.Unmarshal(payload, &capability); err != nil {
		return Capability{}, fmt.Errorf("decode capability: %w", err)
	}
	return capability, nil
}
