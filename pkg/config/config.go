package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caarlos0/env/v11"
	"github.com/libp2p/go-libp2p/core/peer"
	"gopkg.in/yaml.v3"

	"github.com/stpinkie/rhizome/pkg"
	"github.com/stpinkie/rhizome/pkg/fileutil"
	"github.com/stpinkie/rhizome/pkg/logger"
	providercommon "github.com/stpinkie/rhizome/pkg/providers/common"
	"github.com/stpinkie/rhizome/pkg/redact"
	"github.com/stpinkie/rhizome/pkg/rhizome/lease"
	"github.com/stpinkie/rhizome/pkg/rhizome/leasegate"
)

// rrCounter is a global counter for round-robin load balancing across models.
var rrCounter atomic.Uint64

// globalConfig holds the config set by the running process. It is safe for
// concurrent reads; writes should happen once during startup.
var globalConfig struct {
	mu  sync.RWMutex
	cfg *Config
}

// SetGlobal sets the process-wide config. Callers such as the daemon and
// gateway should set this once after loading user configuration.
func SetGlobal(cfg *Config) {
	globalConfig.mu.Lock()
	defer globalConfig.mu.Unlock()
	globalConfig.cfg = cfg

	// Register the configured-secrets replacer as an extra masker so the
	// logger and other redact.Mask call sites also cover SecureString values,
	// not just generic secret patterns.
	if cfg != nil {
		redact.SetExtraMasker(cfg.SensitiveDataReplacer().Replace)
	} else {
		redact.SetExtraMasker(nil)
	}
}

// Global returns the process-wide config, or DefaultConfig() if none has been
// set. It lets libraries resolve timeouts without plumbing a *Config through
// every constructor.
func Global() *Config {
	globalConfig.mu.RLock()
	defer globalConfig.mu.RUnlock()
	if globalConfig.cfg == nil {
		return DefaultConfig()
	}
	return globalConfig.cfg
}

// CurrentVersion is the latest config schema version
const CurrentVersion = 3

func init() {
	initChannel()
}

// Config is the current config structure with version support.
type Config struct {
	// Config schema version for migration.
	Version   int             `json:"version"             yaml:"-"`
	Isolation IsolationConfig `json:"isolation,omitempty" yaml:"-"`
	Agents    AgentsConfig    `json:"agents"              yaml:"-"`
	Session   SessionConfig   `json:"session,omitempty"   yaml:"-"`
	Evolution EvolutionConfig `json:"evolution,omitempty" yaml:"-"`
	Channels  ChannelsConfig  `json:"channel_list"        yaml:"channel_list"`
	ModelList SecureModelList `json:"model_list"          yaml:"model_list"` // New model-centric provider configuration
	Gateway   GatewayConfig   `json:"gateway"             yaml:"-"`
	Mesh      MeshConfig      `json:"mesh,omitempty"      yaml:"-"`
	Swarm     SwarmConfig     `json:"swarm,omitempty"     yaml:"-"`
	Modules   ModulesConfig   `json:"modules,omitempty"   yaml:"modules,omitempty"`
	// ModuleIndex configures the optional signed remote module catalog
	// (Track 70). It is a sibling of Modules — a key inside the modules map
	// would decode as a module id.
	ModuleIndex ModuleIndexConfig `json:"module_index,omitempty" yaml:"-"`
	ACP         ACPConfig         `json:"acp,omitempty"          yaml:"-"`
	Events      EventsConfig      `json:"events,omitempty"       yaml:"-"`
	Hooks       HooksConfig       `json:"hooks,omitempty"        yaml:"-"`
	Tools       ToolsConfig       `json:"tools"                  yaml:",inline"`
	Heartbeat   HeartbeatConfig   `json:"heartbeat"              yaml:"-"`
	Devices     DevicesConfig     `json:"devices"                yaml:"-"`
	Voice       VoiceConfig       `json:"voice"                  yaml:"-"`
	Timeouts    TimeoutsConfig    `json:"timeouts,omitempty"     yaml:"-"`
	// BuildInfo contains build-time version information
	BuildInfo BuildInfo `json:"build_info,omitempty" yaml:"-"`

	// cache for sensitive values and compiled regex (computed once)
	sensitiveCache *SensitiveDataCache
}

// MeshConfig controls the decentralized Rhizome agent mesh.
type MeshConfig struct {
	Enabled bool `json:"enabled,omitempty"`
	// Role selects the node's mesh participation tier: "full" (default)
	// runs the complete mesh stack; "worker" forces dht_enabled,
	// relay_service, and nat_service off for a smaller footprint. The role
	// wins over those individual settings — ApplyRoleOverrides reports the
	// contradictions so callers can warn at startup.
	Role            string   `json:"role,omitempty"`
	TrustedPeers    []string `json:"trusted_peers,omitempty"`
	BootstrapPeers  []string `json:"bootstrap_peers,omitempty"`
	AdvertiseModels bool     `json:"advertise_models,omitempty"`
	AdvertiseSkills bool     `json:"advertise_skills,omitempty"`
	// AdvertiseClaims gates the claims map embedded in per-agent identity
	// manifests (posture assertions: tools/sandbox/evolution/policy_digest).
	// Defaults to true — claims are the point of the manifest; the flag
	// exists for minimal-footprint nodes. Not omitempty so an explicit
	// false survives config write-back.
	AdvertiseClaims bool `json:"advertise_claims"`
	// ManifestTTL bounds how long a receiver treats an issued agent
	// manifest as live; manifests re-announce on each capability emit, so
	// the TTL bounds issuer silence rather than liveness. 0 disables
	// expiry (non-expiring manifests). Defaults to 24h.
	ManifestTTL time.Duration `json:"manifest_ttl,omitempty"`
	// AttestMax bounds the attestation receipt trail
	// (agents/attestations/attestations.jsonl): expired receipts evict
	// first, then oldest. 0 means unbounded. Defaults to 512.
	AttestMax            int           `json:"attest_max,omitempty"`
	DHTEnabled           bool          `json:"dht_enabled,omitempty"`
	DHTServer            bool          `json:"dht_server,omitempty"`
	DHTRendezvous        string        `json:"dht_rendezvous,omitempty"`
	DHTBootstrap         []string      `json:"dht_bootstrap,omitempty"`
	DHTReprovideInterval time.Duration `json:"dht_reprovide_interval,omitempty"`
	AllowRemoteSpawn     bool          `json:"allow_remote_spawn,omitempty"`
	AllowRemoteDelegate  bool          `json:"allow_remote_delegate,omitempty"`
	RemoteTimeout        time.Duration `json:"remote_timeout,omitempty"`

	// TaskRetries is the maximum number of times to attempt a remote task
	// call on a single peer before giving up on that peer. If TaskFailover
	// is true, the call may then move to the next capable peer.
	TaskRetries int `json:"task_retries,omitempty"`
	// TaskFailover enables automatic failover to the next-best capable peer
	// after a single peer's TaskRetries are exhausted.
	TaskFailover bool `json:"task_failover,omitempty"`

	// NATTraversal enables the relay client transport, DCUtR hole punching,
	// AutoNATv2 reachability detection, and AutoRelay reservations. It defaults
	// to true; set false to opt out (e.g. constrained embedded builds).
	NATTraversal bool `json:"nat_traversal"`
	// RelayService runs a circuit relay v2 service, but only when the node
	// detects it is publicly reachable. Defaults to true so reachable nodes
	// can relay traffic for NAT'd peers.
	RelayService bool `json:"relay_service"`
	// NATService provides the AutoNAT dial-back service to other peers when
	// publicly reachable. Defaults to true.
	NATService bool `json:"nat_service"`
	// StaticRelays are extra relay multiaddrs (with /p2p/<peer-id>) used as
	// AutoRelay candidates in addition to discovered mesh peers.
	StaticRelays []string `json:"static_relays,omitempty"`
	// ForceReachability overrides reachability detection: "public" or "private".
	ForceReachability string `json:"force_reachability,omitempty"`
	// PublicAddrs are extra multiaddrs advertised to peers (e.g. a static
	// public endpoint behind port-forwarding).
	PublicAddrs []string `json:"public_addrs,omitempty"`

	// RequestMaxSkew is the maximum accepted clock difference between mesh
	// peers for signed request timestamps. Requests outside the window are
	// rejected. Defaults to 2m.
	RequestMaxSkew time.Duration `json:"request_max_skew,omitempty"`
	// ACL holds per-peer authorization rules for remote execution. A peer not
	// listed falls back to AllowRemoteDelegate/AllowRemoteSpawn.
	ACL []MeshACLRule `json:"acl,omitempty"`
	// RateLimitPerPeer caps remote agent requests per peer, in requests per
	// minute. 0 means unlimited. Defaults to 30.
	RateLimitPerPeer float64 `json:"rate_limit_per_peer,omitempty"`
	// RateLimitGlobal caps the total inbound remote agent request rate across
	// all peers, in requests per minute. 0 means unlimited. Defaults to 300.
	RateLimitGlobal float64 `json:"rate_limit_global,omitempty"`
	// MaxConcurrentTasks caps the number of non-terminal remote tasks this
	// node will run at once; submissions beyond the cap are rejected with a
	// "capacity:" class error so callers fail over to another peer. Defaults
	// to 8; 0 means unlimited (the 256-entry store bound stays the backstop).
	MaxConcurrentTasks int `json:"max_concurrent_tasks,omitempty"`
	// AuditLog enables the append-only mesh audit trail at
	// ~/.rhizome/mesh-audit.jsonl. Defaults to true.
	AuditLog bool `json:"audit_log"`
	// ActivityLog persists the mesh/swarm activity feed to
	// ~/.rhizome/mesh-activity.jsonl (size-rotated like the audit trail) so
	// `mesh activity --since` reads back across restarts. Defaults to true.
	ActivityLog bool `json:"activity_log"`

	// Lease configures A2 boot authority (docs/design/lease-resume.md):
	// per-scope leases, fencing epochs, and the signed hash-chained log.
	// Disabled by default; when enabled the daemon campaigns for all
	// scopes and gates workspace/signing/config writes on holding them.
	Lease MeshLeaseConfig `json:"lease,omitempty"`
	// SessionHome configures session-home routing for agent chat sessions
	// (docs/design/lease-resume.md §14). It is meaningful only when the mesh
	// is enabled; Enabled defaults to true so mesh users get single-writer
	// sessions unless they opt out.
	SessionHome MeshSessionHomeConfig `json:"session_home,omitempty"`
	// ScoreHalfLife is the read-time decay window for peer scores: a peer's
	// recorded successes/failures halve in weight per idle half-life since it
	// was last seen. Defaults to 168h (one week); 0 disables decay.
	ScoreHalfLife time.Duration `json:"score_half_life,omitempty"`
	// RequireSignedCaps rejects unsigned capability manifests from peers.
	// Defaults to true; set false to accept unsigned manifests from trusted
	// peers (a mesh.cap.unsigned event is emitted either way). Not omitempty
	// so an explicit false survives config write-back.
	RequireSignedCaps bool `json:"require_signed_caps"`
	// RequireInferenceToken rejects inbound remote agent requests that do
	// not carry a valid signed InferenceToken grant from a trusted issuer
	// (mesh.inference_token enforcement, A3 depth). Default off — opt-in
	// per node.
	RequireInferenceToken bool `json:"require_inference_token,omitempty"`

	// BlobEnabled serves the /rhizome/blob/1.0.0 transfer protocol so remote
	// tasks can carry attachments and return artifacts. Defaults to true when
	// the mesh is enabled; not omitempty so an explicit false survives
	// config write-back.
	BlobEnabled bool `json:"blob_enabled"`
	// BlobMaxBytes bounds a single transferred blob. Defaults to 64 MiB.
	BlobMaxBytes int64 `json:"blob_max_bytes,omitempty"`
	// BlobTTL is how long a stored blob is kept before the reaper removes
	// it. Defaults to 24h; 0 means keep forever.
	BlobTTL time.Duration `json:"blob_ttl,omitempty"`

	// SkillShare is an allowlist of skill names this node will serve to
	// trusted peers over /rhizome/skill/1.0.0. Empty (the default) denies
	// all skill pulls — sharing is opt-in per skill name.
	SkillShare []string `json:"skill_share,omitempty"`
	// SkillPullAllowSuspicious allows pulling skill bundles that the guard
	// scanner flags as suspicious. Defaults to false; suspicious bundles are
	// rejected unless this is true or the caller passes an explicit override.
	SkillPullAllowSuspicious bool `json:"skill_pull_allow_suspicious,omitempty"`

	// Routing tunes peer selection and coordinator election.
	Routing MeshRoutingConfig `json:"routing"`

	// Economy holds the bilateral paired-settlement billing config
	// (v0.17.0). Inert unless enabled — no wire fields, adverts, or
	// ledger writes occur without it.
	Economy MeshEconomyConfig `json:"economy"`
}

// EconPriceSheet is the callee's per-unit rate card. All fields are
// canonical non-negative decimal strings ("2", "0.5", "0.0004") — the
// ledger stores them verbatim and charge math runs in big.Rat.
type EconPriceSheet struct {
	PerTask               string `json:"per_task,omitempty"`
	Per1KPromptTokens     string `json:"per_1k_prompt_tokens,omitempty"`
	Per1KCompletionTokens string `json:"per_1k_completion_tokens,omitempty"`
	PerSecond             string `json:"per_second,omitempty"`
	// MinCharge is the smallest billable amount — callers whose
	// max_cost_per_task is below it get a pre-send `price_floor:` refusal.
	MinCharge string `json:"min_charge,omitempty"`
}

// EconPayout is the settle destination advertised to counterparties:
// which chain/asset the operator accepts close-out transfers in.
type EconPayout struct {
	ChainID string `json:"chain_id,omitempty"`
	Address string `json:"address,omitempty"`
	Asset   string `json:"asset,omitempty"`
}

// MeshEconomyConfig controls paired-settlement billing. A caller is
// billable only when listed in BillPeers — pairing establishes trust,
// billing is a second opt-in on top of it.
type MeshEconomyConfig struct {
	Enabled    bool           `json:"enabled,omitempty"`
	Unit       string         `json:"unit,omitempty"`
	PriceSheet EconPriceSheet `json:"price_sheet,omitempty"`
	// AcceptUnits are the units this node accepts charges in — normally a
	// singleton echo of Unit; extra entries tolerate peers billing in
	// alternate units the operator recognizes.
	AcceptUnits []string `json:"accept_units,omitempty"`
	// BillPeers is the explicit allowlist of peer ids this node charges.
	BillPeers []string `json:"bill_peers,omitempty"`
	// MaxCostPerTask / MaxCostPerDay cap what this node will pay as the
	// caller side (decimal strings in the counterparty's unit).
	MaxCostPerTask string `json:"max_cost_per_task,omitempty"`
	MaxCostPerDay  string `json:"max_cost_per_day,omitempty"`
	// SettleThreshold is the accrued balance at which the operator is
	// expected to close out (decimal string; advisory — no auto-settle).
	SettleThreshold string `json:"settle_threshold,omitempty"`
	// SettleGracePeriod is how long an accrued balance may sit over
	// SettleThreshold before the payee records an econ_settle score failure
	// on the payer (reputation pressure replacing enforcement; no
	// auto-settle). Duration string ("168h"); 0/unset disables the check.
	SettleGracePeriod time.Duration `json:"settle_grace_period,omitempty"`
	// SettleBackend is "ledger" (mutual-credit marker exchange) or "web3"
	// (on-chain transfer to the peer's advertised payout address).
	SettleBackend string `json:"settle_backend,omitempty"`
	// Payout is this node's settle destination, advertised publicly when
	// set; required iff settle_backend is "web3".
	Payout *EconPayout `json:"payout,omitempty"`
	// SettleSigner chooses how web3 close-out transfers get signed:
	// "approval" (default — every transfer lands in the shared
	// pending-approval queue for a human) or "wallet" (signs and
	// broadcasts inline, the market's settlement_signer=wallet posture).
	// Only meaningful with settle_backend "web3".
	SettleSigner string `json:"settle_signer,omitempty"`
	// SettleFrom is the payer-side EVM address close-out transfers are
	// signed with; empty falls back to the web3 wallet default. The peer
	// sees it committed inside the signed settle offer (payment.from).
	// Only meaningful with settle_backend "web3".
	SettleFrom string `json:"settle_from,omitempty"`
}

// MarshalJSON serializes settle_grace_period as a duration string
// ("72h"), matching the codebase's nested-config value-receiver
// convention so even a bare Economy value marshal can't leak the raw
// nanosecond int. Unset stays omitted.
func (e MeshEconomyConfig) MarshalJSON() ([]byte, error) {
	type Alias MeshEconomyConfig
	grace := ""
	if e.SettleGracePeriod != 0 {
		grace = e.SettleGracePeriod.String()
	}
	return json.Marshal(&struct {
		*Alias
		SettleGracePeriod string `json:"settle_grace_period,omitempty"`
	}{
		Alias:             (*Alias)(&e),
		SettleGracePeriod: grace,
	})
}

func (e *MeshEconomyConfig) UnmarshalJSON(data []byte) error {
	type Alias MeshEconomyConfig
	aux := &struct {
		*Alias
		SettleGracePeriod string `json:"settle_grace_period,omitempty"`
	}{
		Alias: (*Alias)(e),
	}
	if err := json.Unmarshal(data, aux); err != nil {
		return err
	}
	if aux.SettleGracePeriod != "" {
		d, err := time.ParseDuration(aux.SettleGracePeriod)
		if err != nil {
			return err
		}
		e.SettleGracePeriod = d
	}
	return nil
}

// Advert builds the public economy advertisement carried in the signed
// capability manifest and the pair bundle — seller-side terms only
// (unit, price sheet, accepts, payout). Buyer-side policy never leaves
// the config. Returns nil when the economy is disabled or has no unit.
func (e *MeshEconomyConfig) Advert() *EconAdvert {
	if e == nil || !e.Enabled || e.Unit == "" {
		return nil
	}
	adv := &EconAdvert{
		Unit:           e.Unit,
		PriceSheet:     e.PriceSheet,
		Accepts:        append([]string(nil), e.AcceptUnits...),
		SettleBackends: []string{"ledger"},
	}
	if e.SettleBackend == "web3" {
		adv.SettleBackends = append(adv.SettleBackends, "web3")
	}
	if e.Payout != nil {
		p := *e.Payout
		adv.Payout = &p
	}
	return adv
}

// EconAdvert is the wire shape of a peer's advertised economy terms —
// carried in Capability.Economy and the pair bundle.
type EconAdvert struct {
	Unit       string         `json:"unit"`
	PriceSheet EconPriceSheet `json:"price_sheet"`
	Payout     *EconPayout    `json:"payout,omitempty"`
	Accepts    []string       `json:"accepts,omitempty"`
	// SettleBackends lists the close-out rails this node completes as
	// payee — "ledger" always; "web3" additionally when configured. The
	// field's absence marks a pre-Track-143 build: a web3 payer refuses
	// rather than let an old payee silently settle without payment.
	SettleBackends []string `json:"settle_backends,omitempty"`
}

// MeshRoutingConfig controls role-aware peer ranking.
type MeshRoutingConfig struct {
	// RoleAware gives worker peers a ranking bonus for task ops
	// (delegate/spawn) and full peers the same bonus for infra ops in
	// Mesh.PickPeer. Defaults to true — not omitempty so an explicit false
	// survives config write-back. (Swarm coordinator election always
	// prefers full members; it is not gated by this flag.)
	RoleAware bool `json:"role_aware"`
}

// MeshACLRule authorizes a single peer for remote execution. Nil/empty fields
// fall back to the global mesh policy.
type MeshACLRule struct {
	PeerID        string `json:"peer_id"`
	AllowDelegate *bool  `json:"allow_delegate,omitempty"`
	AllowSpawn    *bool  `json:"allow_spawn,omitempty"`
	// AllowBlob gates /rhizome/blob/1.0.0 transfers for this peer. Nil means
	// trusted peers may exchange blobs; set false to deny.
	AllowBlob *bool    `json:"allow_blob,omitempty"`
	Agents    []string `json:"agents,omitempty"`
	// RateLimit overrides the per-peer rate limit (requests per minute).
	// 0 means "use the global per-peer default"; negative means unlimited.
	RateLimit float64 `json:"rate_limit,omitempty"`
	// MaxConcurrent caps how many remote tasks this peer may run here at
	// once. 0 means "no per-peer cap" (the global cap still applies);
	// negative exempts the peer from capacity checks entirely.
	MaxConcurrent int `json:"max_concurrent,omitempty"`
	// RequireClaims gates inbound remote calls on the *caller's* advertised
	// posture: every key=value pair must appear in at least one of the
	// calling peer's agent-manifest claims (all-of exact-match, no globs).
	// A peer advertising no satisfying manifest is rejected with the
	// "claim_mismatch:" class so callers fail over. Empty means no claim
	// admission check.
	RequireClaims map[string]string `json:"require_claims,omitempty"`
}

func (m *MeshConfig) MarshalJSON() ([]byte, error) {
	type Alias MeshConfig
	return json.Marshal(&struct {
		*Alias
		RemoteTimeout        string `json:"remote_timeout,omitempty"`
		DHTReprovideInterval string `json:"dht_reprovide_interval,omitempty"`
		RequestMaxSkew       string `json:"request_max_skew,omitempty"`
		BlobTTL              string `json:"blob_ttl,omitempty"`
		ScoreHalfLife        string `json:"score_half_life,omitempty"`
		ManifestTTL          string `json:"manifest_ttl,omitempty"`
	}{
		Alias:                (*Alias)(m),
		RemoteTimeout:        m.RemoteTimeout.String(),
		DHTReprovideInterval: m.DHTReprovideInterval.String(),
		RequestMaxSkew:       m.RequestMaxSkew.String(),
		BlobTTL:              m.BlobTTL.String(),
		ScoreHalfLife:        m.ScoreHalfLife.String(),
		ManifestTTL:          m.ManifestTTL.String(),
	})
}

func (m *MeshConfig) UnmarshalJSON(data []byte) error {
	type Alias MeshConfig
	aux := &struct {
		*Alias
		RemoteTimeout        string `json:"remote_timeout,omitempty"`
		DHTReprovideInterval string `json:"dht_reprovide_interval,omitempty"`
		RequestMaxSkew       string `json:"request_max_skew,omitempty"`
		BlobTTL              string `json:"blob_ttl,omitempty"`
		ScoreHalfLife        string `json:"score_half_life,omitempty"`
		ManifestTTL          string `json:"manifest_ttl,omitempty"`
	}{
		Alias: (*Alias)(m),
	}
	if err := json.Unmarshal(data, aux); err != nil {
		return err
	}
	if aux.RemoteTimeout != "" {
		d, err := time.ParseDuration(aux.RemoteTimeout)
		if err != nil {
			return err
		}
		m.RemoteTimeout = d
	}
	if aux.DHTReprovideInterval != "" {
		d, err := time.ParseDuration(aux.DHTReprovideInterval)
		if err != nil {
			return err
		}
		m.DHTReprovideInterval = d
	}
	if aux.RequestMaxSkew != "" {
		d, err := time.ParseDuration(aux.RequestMaxSkew)
		if err != nil {
			return err
		}
		m.RequestMaxSkew = d
	}
	if aux.BlobTTL != "" {
		d, err := time.ParseDuration(aux.BlobTTL)
		if err != nil {
			return err
		}
		m.BlobTTL = d
	}
	if aux.ScoreHalfLife != "" {
		d, err := time.ParseDuration(aux.ScoreHalfLife)
		if err != nil {
			return err
		}
		m.ScoreHalfLife = d
	}
	if aux.ManifestTTL != "" {
		d, err := time.ParseDuration(aux.ManifestTTL)
		if err != nil {
			return err
		}
		m.ManifestTTL = d
	}
	return nil
}

// MeshLeaseConfig controls A2 lease/fencing behavior (mesh.lease.*).
type MeshLeaseConfig struct {
	// Enabled turns on lease authority: the daemon replicates lease
	// records, campaigns for unheld scopes, and installs write gates.
	Enabled bool `json:"enabled,omitempty"`
	// TTL is lease validity; Heartbeat the renew cadence. Defaults 10s/3s.
	TTL       time.Duration `json:"ttl,omitempty"`
	Heartbeat time.Duration `json:"heartbeat,omitempty"`
	// ChainMaxBytes/ChainKeep bound per-scope hash-chain segment size and
	// retained generations. Defaults 10 MiB / 3.
	ChainMaxBytes int64 `json:"chain_max_bytes,omitempty"`
	ChainKeep     int   `json:"chain_keep,omitempty"`
}

// MeshSessionHomeConfig controls session-home replication for agent chat
// sessions (docs/design/lease-resume.md §14). Enabled defaults true when the
// mesh is enabled; set false to keep sessions device-local.
type MeshSessionHomeConfig struct {
	// Enabled turns on session-home routing/replication for agent sessions.
	Enabled bool `json:"enabled"`
	// MaxSnapshotBytes bounds a session snapshot bundle transferred over the
	// blob protocol. Defaults to 32 MiB.
	MaxSnapshotBytes int64 `json:"max_snapshot_bytes,omitempty"`
	// EventRetention bounds per-session replicated events kept on the home
	// for catch-up. Older ranges require a fresh snapshot. Defaults to 4096.
	EventRetention int `json:"event_retention,omitempty"`
	// FetchTimeout bounds remote snapshot/event catch-up reads. Defaults to
	// 30s; write_timeout bounds home write calls and defaults to 15s.
	FetchTimeout time.Duration `json:"fetch_timeout,omitempty"`
	WriteTimeout time.Duration `json:"write_timeout,omitempty"`
}

// Mesh participation tiers for MeshConfig.Role.
const (
	MeshRoleFull   = "full"
	MeshRoleWorker = "worker"
)

// EffectiveRole normalizes Role: empty defaults to "full"; any other value
// is returned as-is (Validate rejects unknown roles).
func (m *MeshConfig) EffectiveRole() string {
	if m == nil || m.Role == "" {
		return MeshRoleFull
	}
	return m.Role
}

// ApplyRoleOverrides forces infrastructure services off when the node runs
// as a worker: workers join the mesh to serve work, not to route it — no
// public DHT, relay service, or AutoNAT dial-back. The role wins over the
// individual settings; the returned names are the fields that were explicitly
// contradicted, so callers can emit a startup warning.
func (m *MeshConfig) ApplyRoleOverrides() []string {
	if m.EffectiveRole() != MeshRoleWorker {
		return nil
	}
	var overridden []string
	if m.DHTEnabled {
		m.DHTEnabled = false
		overridden = append(overridden, "dht_enabled")
	}
	if m.RelayService {
		m.RelayService = false
		overridden = append(overridden, "relay_service")
	}
	if m.NATService {
		m.NATService = false
		overridden = append(overridden, "nat_service")
	}
	return overridden
}

// Validate checks the mesh configuration for common errors.
func (m *MeshConfig) Validate() error {
	switch m.Role {
	case "", MeshRoleFull, MeshRoleWorker:
	default:
		return fmt.Errorf("mesh.role must be %q or %q", MeshRoleFull, MeshRoleWorker)
	}
	if m.TaskRetries < 0 {
		return fmt.Errorf("mesh.task_retries must not be negative")
	}
	if m.RemoteTimeout < 0 {
		return fmt.Errorf("mesh.remote_timeout must not be negative")
	}
	if m.DHTReprovideInterval < 0 {
		return fmt.Errorf("mesh.dht_reprovide_interval must not be negative")
	}
	if m.DHTRendezvous == "" && m.DHTEnabled {
		return fmt.Errorf("mesh.dht_rendezvous is required when mesh.dht_enabled is true")
	}
	for i, p := range m.TrustedPeers {
		if p == "" {
			return fmt.Errorf("mesh.trusted_peers[%d] is empty", i)
		}
	}
	for i, p := range m.BootstrapPeers {
		if p == "" {
			return fmt.Errorf("mesh.bootstrap_peers[%d] is empty", i)
		}
		if !strings.Contains(p, "/p2p/") {
			return fmt.Errorf("mesh.bootstrap_peers[%d] must include a /p2p/<peer-id> suffix", i)
		}
	}
	for i, r := range m.StaticRelays {
		if r == "" {
			return fmt.Errorf("mesh.static_relays[%d] is empty", i)
		}
		if !strings.Contains(r, "/p2p/") {
			return fmt.Errorf("mesh.static_relays[%d] must include a /p2p/<peer-id> suffix", i)
		}
	}
	for i, a := range m.PublicAddrs {
		if strings.TrimSpace(a) == "" {
			return fmt.Errorf("mesh.public_addrs[%d] is empty", i)
		}
	}
	switch m.ForceReachability {
	case "", "public", "private":
	default:
		return fmt.Errorf("mesh.force_reachability must be \"public\", \"private\", or empty")
	}
	if m.RequestMaxSkew < 0 {
		return fmt.Errorf("mesh.request_max_skew must be non-negative")
	}
	if m.BlobMaxBytes < 0 {
		return fmt.Errorf("mesh.blob_max_bytes must be non-negative")
	}
	if m.BlobTTL < 0 {
		return fmt.Errorf("mesh.blob_ttl must be non-negative")
	}
	if m.ScoreHalfLife < 0 {
		return fmt.Errorf("mesh.score_half_life must be non-negative")
	}
	if m.RateLimitPerPeer < 0 {
		return fmt.Errorf("mesh.rate_limit_per_peer must be non-negative")
	}
	if m.RateLimitGlobal < 0 {
		return fmt.Errorf("mesh.rate_limit_global must be non-negative")
	}
	if m.MaxConcurrentTasks < 0 {
		return fmt.Errorf("mesh.max_concurrent_tasks must be non-negative")
	}
	for i, rule := range m.ACL {
		if strings.TrimSpace(rule.PeerID) == "" {
			return fmt.Errorf("mesh.acl[%d].peer_id is empty", i)
		}
		for j, a := range rule.Agents {
			if strings.TrimSpace(a) == "" {
				return fmt.Errorf("mesh.acl[%d].agents[%d] is empty", i, j)
			}
		}
	}
	if m.SessionHome.MaxSnapshotBytes < 0 {
		return fmt.Errorf("mesh.session_home.max_snapshot_bytes must be non-negative")
	}
	if m.SessionHome.EventRetention < 0 {
		return fmt.Errorf("mesh.session_home.event_retention must be non-negative")
	}
	if m.SessionHome.FetchTimeout < 0 {
		return fmt.Errorf("mesh.session_home.fetch_timeout must be non-negative")
	}
	if m.SessionHome.WriteTimeout < 0 {
		return fmt.Errorf("mesh.session_home.write_timeout must be non-negative")
	}
	if err := m.Economy.Validate(); err != nil {
		return err
	}
	return nil
}

// Validate checks the economy config: unit required when enabled;
// bill_peers decode as peer ids; decimal fields parse as non-negative
// canonical decimals; payout required iff settle_backend is "web3".
func (e *MeshEconomyConfig) Validate() error {
	if e == nil {
		return nil
	}
	switch e.SettleBackend {
	case "", "ledger", "web3":
	default:
		return fmt.Errorf("mesh.economy.settle_backend must be %q or %q", "ledger", "web3")
	}
	if e.Enabled && strings.TrimSpace(e.Unit) == "" {
		return fmt.Errorf("mesh.economy.unit is required when mesh.economy.enabled is true")
	}
	for i, u := range e.AcceptUnits {
		if strings.TrimSpace(u) == "" {
			return fmt.Errorf("mesh.economy.accept_units[%d] is empty", i)
		}
	}
	for i, p := range e.BillPeers {
		if _, err := peer.Decode(strings.TrimSpace(p)); err != nil {
			return fmt.Errorf("mesh.economy.bill_peers[%d] is not a peer id: %w", i, err)
		}
	}
	decimals := []struct {
		name, val string
	}{
		{"price_sheet.per_task", e.PriceSheet.PerTask},
		{"price_sheet.per_1k_prompt_tokens", e.PriceSheet.Per1KPromptTokens},
		{"price_sheet.per_1k_completion_tokens", e.PriceSheet.Per1KCompletionTokens},
		{"price_sheet.per_second", e.PriceSheet.PerSecond},
		{"price_sheet.min_charge", e.PriceSheet.MinCharge},
		{"max_cost_per_task", e.MaxCostPerTask},
		{"max_cost_per_day", e.MaxCostPerDay},
		{"settle_threshold", e.SettleThreshold},
	}
	for _, d := range decimals {
		if err := validateEconDecimal(d.val); err != nil {
			return fmt.Errorf("mesh.economy.%s: %w", d.name, err)
		}
	}
	if e.SettleGracePeriod < 0 {
		return fmt.Errorf("mesh.economy.settle_grace_period must not be negative")
	}
	if e.SettleGracePeriod != 0 {
		thr, ok := new(big.Rat).SetString(e.SettleThreshold)
		if !ok || thr.Sign() <= 0 {
			return fmt.Errorf("mesh.economy.settle_grace_period requires a positive settle_threshold")
		}
	}
	switch e.SettleSigner {
	case "", "approval", "wallet":
	default:
		return fmt.Errorf("mesh.economy.settle_signer must be %q or %q", "approval", "wallet")
	}
	if e.SettleSigner != "" && e.SettleBackend != "web3" {
		return fmt.Errorf("mesh.economy.settle_signer is only meaningful with settle_backend web3")
	}
	if e.SettleFrom != "" {
		if !isEvmAddress(e.SettleFrom) {
			return fmt.Errorf("mesh.economy.settle_from is not a valid 0x address")
		}
		if e.SettleBackend != "web3" {
			return fmt.Errorf("mesh.economy.settle_from is only meaningful with settle_backend web3")
		}
	}
	if e.SettleBackend == "web3" {
		if e.Payout == nil || e.Payout.Address == "" || e.Payout.ChainID == "" || e.Payout.Asset == "" {
			return fmt.Errorf("mesh.economy.payout {chain_id,address,asset} is required when settle_backend is web3")
		}
		if !isEvmAddress(e.Payout.Address) {
			return fmt.Errorf("mesh.economy.payout.address is not a valid 0x address")
		}
		if !isDecimalDigits(e.Payout.ChainID) {
			return fmt.Errorf("mesh.economy.payout.chain_id must be a decimal chain id")
		}
		if e.Payout.Asset != "native" && !isEvmAddress(e.Payout.Asset) {
			return fmt.Errorf("mesh.economy.payout.asset must be %q or an ERC-20 contract address", "native")
		}
	}
	if e.Payout != nil && e.SettleBackend != "web3" {
		return fmt.Errorf("mesh.economy.payout is only meaningful with settle_backend web3")
	}
	return nil
}

// isEvmAddress reports whether s is a 0x-prefixed 20-byte hex address —
// the same shape web3.IsAddress enforces, duplicated here because
// pkg/web3 imports this package (a back-edge would cycle).
func isEvmAddress(s string) bool {
	if len(s) != 42 || !strings.HasPrefix(s, "0x") {
		return false
	}
	for _, c := range s[2:] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

// isDecimalDigits reports whether s is a non-empty decimal integer string.
func isDecimalDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// validateEconDecimal accepts a canonical non-negative decimal string
// ("0", "12", "0.0004") or an empty field. Only digits and a single '.'
// are allowed — no sign, exponent, or fraction forms, so the string
// round-trips through big.Rat verbatim.
func validateEconDecimal(v string) error {
	if v == "" {
		return nil
	}
	digits, seenDot := 0, false
	for _, c := range v {
		switch {
		case c >= '0' && c <= '9':
			digits++
		case c == '.' && !seenDot:
			seenDot = true
		default:
			return fmt.Errorf("must be a decimal string, got %q", v)
		}
	}
	if digits == 0 {
		return fmt.Errorf("must be a decimal string, got %q", v)
	}
	return nil
}

func (m *MeshConfig) IsPeerTrusted(pid string) bool {
	for _, p := range m.TrustedPeers {
		if p == pid {
			return true
		}
	}
	return false
}

type EvolutionConfig struct {
	Enabled         bool     `json:"enabled,omitempty"`
	Mode            string   `json:"mode,omitempty"`
	StateDir        string   `json:"state_dir,omitempty"`
	MinTaskCount    int      `json:"min_task_count,omitempty"`
	MinSuccessRatio float64  `json:"min_success_ratio,omitempty"`
	ColdPathTrigger string   `json:"cold_path_trigger,omitempty"`
	ColdPathTimes   []string `json:"cold_path_times,omitempty"`
	// ReviewAutoQuarantine controls whether scanner findings (guard:/secret:)
	// quarantine a draft during review. Defaults to true; set false to keep
	// findings visible on the draft while it stays a candidate for manual
	// review — combine with care in apply mode, where candidates can be
	// applied directly. Structural and over-size findings are unaffected.
	// Not omitempty so an explicit false survives config write-back.
	ReviewAutoQuarantine bool `json:"review_auto_quarantine"`
	// ApplyRequireReview gates apply mode behind manual review: when true
	// (the default) apply-mode drafts park as candidates and only apply via
	// `draft accept`; false restores direct auto-apply. Not omitempty so an
	// explicit false survives config write-back.
	ApplyRequireReview bool `json:"apply_require_review"`
	// ApplyMaxPerDay bounds auto-applies in a rolling 24h window per
	// workspace; drafts beyond the cap park as candidates until the window
	// clears. Defaults to 3; values <= 0 resolve to the default.
	ApplyMaxPerDay int `json:"apply_max_per_day,omitempty"`
	// ProtectedSkills names skills the cold path never auto-applies over —
	// exact name match. Drafts targeting them always park for manual
	// `draft accept`.
	ProtectedSkills []string `json:"protected_skills,omitempty"`
	// MaxDraftBytes bounds an accepted draft's body_or_patch in bytes;
	// over-size drafts quarantine regardless of review_auto_quarantine.
	// Defaults to 64 KiB; values <= 0 resolve to the default.
	MaxDraftBytes int `json:"max_draft_bytes,omitempty"`
	// BackupKeep bounds per-skill backups (pre-apply snapshots and
	// per-version snapshots) — the oldest beyond the bound are pruned at
	// apply/rollback time. Defaults to 5; values <= 0 resolve to the
	// default.
	BackupKeep int `json:"backup_keep,omitempty"`
	// RetentionTaskRecordsDays bounds how long unclustered task-stream
	// learning records are kept; records older than the window are pruned
	// during lifecycle maintenance and by `evolution prune`. Clustered
	// records (the history patterns cite) are never pruned. Defaults to 90
	// days; values <= 0 resolve to the default.
	RetentionTaskRecordsDays int `json:"retention_task_records_days,omitempty"`
	// RetentionDraftsDays bounds how long rejected drafts are kept;
	// rejected drafts older than the window are pruned by the same sweep.
	// Unsettled (candidate/quarantined) and accepted drafts are never
	// pruned. Defaults to 30 days; values <= 0 resolve to the default.
	RetentionDraftsDays int `json:"retention_drafts_days,omitempty"`
	// Deprecated: use MinTaskCount.
	MinCaseCount int `json:"min_case_count,omitempty"`
	// Deprecated: use MinSuccessRatio.
	MinSuccessRate float64 `json:"min_success_rate,omitempty"`
}

func (c EvolutionConfig) MarshalJSON() ([]byte, error) {
	out := struct {
		Enabled         bool     `json:"enabled,omitempty"`
		Mode            string   `json:"mode,omitempty"`
		StateDir        string   `json:"state_dir,omitempty"`
		MinTaskCount    int      `json:"min_task_count,omitempty"`
		MinSuccessRatio float64  `json:"min_success_ratio,omitempty"`
		ColdPathTrigger string   `json:"cold_path_trigger,omitempty"`
		ColdPathTimes   []string `json:"cold_path_times,omitempty"`
		// ReviewAutoQuarantine + MaxDraftBytes + the apply-policy fields ride
		// the struct so explicit values survive write-back even while
		// evolution is disabled.
		ReviewAutoQuarantine     bool     `json:"review_auto_quarantine"`
		ApplyRequireReview       bool     `json:"apply_require_review"`
		MaxDraftBytes            int      `json:"max_draft_bytes,omitempty"`
		BackupKeep               int      `json:"backup_keep,omitempty"`
		ApplyMaxPerDay           int      `json:"apply_max_per_day,omitempty"`
		ProtectedSkills          []string `json:"protected_skills,omitempty"`
		RetentionTaskRecordsDays int      `json:"retention_task_records_days,omitempty"`
		RetentionDraftsDays      int      `json:"retention_drafts_days,omitempty"`
	}{
		Enabled:                  c.Enabled,
		Mode:                     c.Mode,
		StateDir:                 c.StateDir,
		MinTaskCount:             c.EffectiveMinTaskCount(),
		MinSuccessRatio:          c.EffectiveMinSuccessRatio(),
		ColdPathTrigger:          strings.TrimSpace(c.ColdPathTrigger),
		ColdPathTimes:            c.EffectiveColdPathTimes(),
		ReviewAutoQuarantine:     c.ReviewAutoQuarantine,
		ApplyRequireReview:       c.ApplyRequireReview,
		MaxDraftBytes:            c.EffectiveMaxDraftBytes(),
		BackupKeep:               c.EffectiveBackupKeep(),
		ApplyMaxPerDay:           c.EffectiveApplyMaxPerDay(),
		ProtectedSkills:          c.EffectiveProtectedSkills(),
		RetentionTaskRecordsDays: c.EffectiveRetentionTaskRecordsDays(),
		RetentionDraftsDays:      c.EffectiveRetentionDraftsDays(),
	}
	if !out.Enabled {
		out.Mode = ""
		out.ColdPathTrigger = ""
		out.ColdPathTimes = nil
	}
	return json.Marshal(out)
}

func (c EvolutionConfig) EffectiveMode() string {
	if !c.Enabled {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(c.Mode)) {
	case "draft":
		return "draft"
	case "apply":
		return "apply"
	case "", "observe":
		return "observe"
	default:
		return "observe"
	}
}

func (c EvolutionConfig) RunsColdPathAutomatically() bool {
	return c.RunsColdPathAfterTurn() || c.RunsColdPathScheduled()
}

func (c EvolutionConfig) ColdPathTriggerMode() string {
	if c.EffectiveMode() != "draft" && c.EffectiveMode() != "apply" {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(c.ColdPathTrigger)) {
	case "", "after_turn":
		return "after_turn"
	case "scheduled":
		return "scheduled"
	case "manual", "none", "off":
		return "manual"
	default:
		return "after_turn"
	}
}

func (c EvolutionConfig) RunsColdPathAfterTurn() bool {
	return c.ColdPathTriggerMode() == "after_turn"
}

func (c EvolutionConfig) RunsColdPathScheduled() bool {
	return c.ColdPathTriggerMode() == "scheduled"
}

func (c EvolutionConfig) EffectiveMinTaskCount() int {
	if c.MinTaskCount > 0 {
		return c.MinTaskCount
	}
	if c.MinCaseCount > 0 {
		return c.MinCaseCount
	}
	return 2
}

func (c EvolutionConfig) EffectiveMinSuccessRatio() float64 {
	if c.MinSuccessRatio > 0 {
		return c.MinSuccessRatio
	}
	if c.MinSuccessRate > 0 {
		return c.MinSuccessRate
	}
	return 0.7
}

func (c EvolutionConfig) EffectiveColdPathTimes() []string {
	out := make([]string, 0, len(c.ColdPathTimes))
	for _, value := range c.ColdPathTimes {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		out = append(out, value)
	}
	return out
}

// AutoAppliesDrafts reports whether the cold path applies candidate drafts
// without a manual accept — apply mode minus the review gate.
func (c EvolutionConfig) AutoAppliesDrafts() bool {
	return c.EffectiveMode() == "apply" && !c.ApplyRequireReview
}

// DefaultMaxDraftBytes is the body_or_patch bound used when max_draft_bytes
// is unset or non-positive.
const DefaultMaxDraftBytes = 64 << 10

func (c EvolutionConfig) EffectiveMaxDraftBytes() int {
	if c.MaxDraftBytes > 0 {
		return c.MaxDraftBytes
	}
	return DefaultMaxDraftBytes
}

// DefaultBackupKeep is the per-skill backup bound used when backup_keep is
// unset or non-positive.
const DefaultBackupKeep = 5

func (c EvolutionConfig) EffectiveBackupKeep() int {
	if c.BackupKeep > 0 {
		return c.BackupKeep
	}
	return DefaultBackupKeep
}

// DefaultRetentionTaskRecordsDays is the task-record retention window used
// when retention_task_records_days is unset or non-positive.
const DefaultRetentionTaskRecordsDays = 90

func (c EvolutionConfig) EffectiveRetentionTaskRecordsDays() int {
	if c.RetentionTaskRecordsDays > 0 {
		return c.RetentionTaskRecordsDays
	}
	return DefaultRetentionTaskRecordsDays
}

// DefaultRetentionDraftsDays is the rejected-draft retention window used
// when retention_drafts_days is unset or non-positive.
const DefaultRetentionDraftsDays = 30

func (c EvolutionConfig) EffectiveRetentionDraftsDays() int {
	if c.RetentionDraftsDays > 0 {
		return c.RetentionDraftsDays
	}
	return DefaultRetentionDraftsDays
}

// DefaultApplyMaxPerDay is the rolling-24h auto-apply bound used when
// apply_max_per_day is unset or non-positive.
const DefaultApplyMaxPerDay = 3

func (c EvolutionConfig) EffectiveApplyMaxPerDay() int {
	if c.ApplyMaxPerDay > 0 {
		return c.ApplyMaxPerDay
	}
	return DefaultApplyMaxPerDay
}

// EffectiveProtectedSkills normalizes the protected-skill list for
// write-back — trimmed, deduplicated case-insensitively, empties dropped.
func (c EvolutionConfig) EffectiveProtectedSkills() []string {
	out := make([]string, 0, len(c.ProtectedSkills))
	seen := make(map[string]struct{}, len(c.ProtectedSkills))
	for _, name := range c.ProtectedSkills {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, name)
	}
	return out
}

// IsProtectedSkill reports whether name is on the protected_skills list —
// exact match, case-insensitive (skill names normalize lowercase; the fold
// only hardens against hand-written config casing).
func (c EvolutionConfig) IsProtectedSkill(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	for _, protected := range c.ProtectedSkills {
		if strings.EqualFold(strings.TrimSpace(protected), name) {
			return true
		}
	}
	return false
}

// IsolationConfig controls subprocess isolation for commands started by Rhizome.
// It is applied by the isolation package rather than by sandboxing the main process.
type IsolationConfig struct {
	Enabled     bool         `json:"enabled,omitempty"`
	Backend     string       `json:"backend,omitempty"` // sandbox backend: auto, sandbox-exec, none
	ExposePaths []ExposePath `json:"expose_paths,omitempty"`
}

// ExposePath describes a host path that should remain visible inside the isolated
// child-process environment. This is currently implemented on Linux only.
type ExposePath struct {
	Source string `json:"source"`
	Target string `json:"target,omitempty"`
	Mode   string `json:"mode"`
}

// FilterSensitiveData filters sensitive values from content before sending to LLM.
// This prevents the LLM from seeing its own credentials.
// Uses strings.Replacer for O(n+m) performance (computed once per SecurityConfig).
// Short content (below FilterMinLength) is returned unchanged for performance.
func (c *Config) FilterSensitiveData(content string) string {
	if c == nil {
		return content
	}
	// Check if filtering is enabled (default: true)
	if !c.Tools.IsFilterSensitiveDataEnabled() {
		return content
	}
	// Fast path: skip filtering for short content
	if len(content) < c.Tools.GetFilterMinLength() {
		return content
	}
	// Replace configured secrets and apply generic secret-pattern masking
	// (Bearer tokens, api_key=..., sk-* prefixes, ...) so unconfigured
	// credentials appearing in tool output are also filtered before the LLM.
	// MaskWith takes the replacer explicitly so it is not applied a second
	// time via the global extra masker registered by SetGlobal.
	return redact.MaskWith(content, c.SensitiveDataReplacer().Replace)
}

type HooksConfig struct {
	Enabled   bool                         `json:"enabled"`
	Defaults  HookDefaultsConfig           `json:"defaults,omitempty"`
	Builtins  map[string]BuiltinHookConfig `json:"builtins,omitempty"`
	Processes map[string]ProcessHookConfig `json:"processes,omitempty"`
}

type HookDefaultsConfig struct {
	ObserverTimeoutMS    int `json:"observer_timeout_ms,omitempty"`
	InterceptorTimeoutMS int `json:"interceptor_timeout_ms,omitempty"`
	ApprovalTimeoutMS    int `json:"approval_timeout_ms,omitempty"`
}

type BuiltinHookConfig struct {
	Enabled  bool            `json:"enabled"`
	Priority int             `json:"priority,omitempty"`
	Config   json.RawMessage `json:"config,omitempty"`
}

type ProcessHookConfig struct {
	Enabled   bool              `json:"enabled"`
	Priority  int               `json:"priority,omitempty"`
	Transport string            `json:"transport,omitempty"`
	Command   []string          `json:"command,omitempty"`
	Dir       string            `json:"dir,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Observe   []string          `json:"observe,omitempty"`
	Intercept []string          `json:"intercept,omitempty"`
}

// BuildInfo contains build-time version information
type BuildInfo struct {
	Version   string `json:"version"`
	GitCommit string `json:"git_commit"`
	BuildTime string `json:"build_time"`
	GoVersion string `json:"go_version"`
}

// MarshalJSON implements custom JSON marshaling for Config
// to omit providers section when empty and session when empty.
func (c *Config) MarshalJSON() ([]byte, error) {
	type Alias Config
	aux := &struct {
		Session *SessionConfig `json:"session,omitempty"`
		*Alias
	}{
		Alias: (*Alias)(c),
	}

	if len(c.Session.Dimensions) > 0 || len(c.Session.IdentityLinks) > 0 || c.Session.DmScope != "" {
		sessionCfg := c.Session
		aux.Session = &sessionCfg
	}

	return json.Marshal(aux)
}

type AgentsConfig struct {
	Defaults AgentDefaults   `json:"defaults"`
	List     []AgentConfig   `json:"list,omitempty"`
	Dispatch *DispatchConfig `json:"dispatch,omitempty"`
}

// AgentModelConfig supports both string and structured model config.
// String format: "gpt-4" (just primary, no fallbacks)
// Object format: {"primary": "gpt-4", "fallbacks": ["claude-haiku"]}
type AgentModelConfig struct {
	Primary   string   `json:"primary,omitempty"`
	Fallbacks []string `json:"fallbacks,omitempty"`
}

func (m *AgentModelConfig) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		m.Primary = s
		m.Fallbacks = nil
		return nil
	}
	type raw struct {
		Primary   string   `json:"primary"`
		Fallbacks []string `json:"fallbacks"`
	}
	var r raw
	if err := json.Unmarshal(data, &r); err != nil {
		return err
	}
	m.Primary = r.Primary
	m.Fallbacks = r.Fallbacks
	return nil
}

func (m AgentModelConfig) MarshalJSON() ([]byte, error) {
	if len(m.Fallbacks) == 0 && m.Primary != "" {
		return json.Marshal(m.Primary)
	}
	type raw struct {
		Primary   string   `json:"primary,omitempty"`
		Fallbacks []string `json:"fallbacks,omitempty"`
	}
	return json.Marshal(raw(m))
}

type AgentConfig struct {
	ID        string            `json:"id"`
	Default   bool              `json:"default,omitempty"`
	Name      string            `json:"name,omitempty"`
	Workspace string            `json:"workspace,omitempty"`
	Model     *AgentModelConfig `json:"model,omitempty"`
	Skills    []string          `json:"skills,omitempty"`
	Subagents *SubagentsConfig  `json:"subagents,omitempty"`
	ACP       *ACPAgentConfig   `json:"acp,omitempty"`
	// GeneratedBy marks entries materialized from a module's
	// provides.acp_agent declaration (v0.20.0 Track 174). The owning module
	// refreshes the entry on enable/reconcile and removes it on
	// disable/uninstall; hand-edited entries never carry this marker.
	GeneratedBy string `json:"generated_by,omitempty"`
}

// ACPAgentConfig binds an agent id to an external Agent Client Protocol
// process instead of the local pipeline. The process is spawned lazily on
// first use and reused across delegations.
type ACPAgentConfig struct {
	Command string            `json:"command"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Cwd     string            `json:"cwd,omitempty"`
	// AuthMethod pins which advertised auth method to use when the agent
	// requires authentication; empty picks the first satisfiable method.
	AuthMethod string `json:"auth_method,omitempty"`
	// SessionMode selects session lifetime: "oneshot" (default) creates and
	// closes a session per delegation; "persistent" reuses one session per
	// agent id so the external agent accumulates context.
	SessionMode string `json:"session_mode,omitempty"`
	// PermissionPolicy overrides acp.client.permission_policy for this
	// binding ("allow", "allow-read-only", or "deny"); empty inherits the
	// global.
	PermissionPolicy string `json:"permission_policy,omitempty"`
	// TerminalPolicy overrides acp.client.terminal_policy for this binding
	// ("allow" or "deny"); empty inherits the global.
	TerminalPolicy string `json:"terminal_policy,omitempty"`
	// Mode requests session/set_mode with this id after session creation
	// when the agent advertises it; unadvertised ids warn and continue.
	Mode string `json:"mode,omitempty"`
	// EnvSecrets maps env var names to secret references resolved at spawn
	// time — "module:<module-id>:<field-key>" reads the module's stored
	// secret (v0.20.0 Track 174 generated bindings). Values never persist
	// in config.json; an unresolvable reference fails the spawn.
	EnvSecrets map[string]string `json:"env_secrets,omitempty"`
	// Remote binds this agent to an ACP server on a trusted mesh peer
	// (peer ID or full multiaddr) over /rhizome/acp/1.0.0 instead of a
	// local command. Command/Args/Env/Cwd are ignored when set.
	Remote string `json:"remote,omitempty"`
	// Runtime overrides acp.client.runtime for this binding: "exec"
	// (default), "sandbox", or "container". Ignored for remote bindings.
	Runtime string `json:"runtime,omitempty"`
}

type SubagentsConfig struct {
	AllowAgents []string          `json:"allow_agents,omitempty"`
	Model       *AgentModelConfig `json:"model,omitempty"`
}

type DispatchConfig struct {
	Rules []DispatchRule `json:"rules,omitempty"`
}

type DispatchRule struct {
	Name              string           `json:"name,omitempty"`
	Agent             string           `json:"agent"`
	When              DispatchSelector `json:"when"`
	SessionDimensions []string         `json:"session_dimensions,omitempty"`
}

type DispatchSelector struct {
	Channel   string `json:"channel,omitempty"`
	Account   string `json:"account,omitempty"`
	Space     string `json:"space,omitempty"`
	Chat      string `json:"chat,omitempty"`
	Topic     string `json:"topic,omitempty"`
	Sender    string `json:"sender,omitempty"`
	Mentioned *bool  `json:"mentioned,omitempty"`
}

type SessionConfig struct {
	Dimensions    []string            `json:"dimensions,omitempty"`
	IdentityLinks map[string][]string `json:"identity_links,omitempty"`
	DmScope       string              `json:"dm_scope,omitempty"`
}

// ApplyDmScope translates the user-facing dm_scope value into the internal
// dimensions array that the routing layer consumes. It is a no-op when
// DmScope is empty or when Dimensions is already set (explicit Dimensions
// take precedence over the derived value).
func (s *SessionConfig) ApplyDmScope() {
	if s.DmScope == "" || len(s.Dimensions) > 0 {
		return
	}
	switch s.DmScope {
	case "per-channel-peer":
		s.Dimensions = []string{"chat", "sender"}
	case "per-channel":
		s.Dimensions = []string{"chat"}
	case "per-peer":
		s.Dimensions = []string{"sender"}
	case "global":
		s.Dimensions = nil
	}
}

// DeriveDmScope sets DmScope based on Dimensions when DmScope is empty.
// This handles legacy/fresh configs that only have explicit Dimensions
// without a corresponding DmScope value, ensuring the API response always
// includes a dm_scope that matches the actual runtime dimensions.
func (s *SessionConfig) DeriveDmScope() {
	if s.DmScope != "" || len(s.Dimensions) == 0 {
		return
	}
	switch {
	case slices.Equal(s.Dimensions, []string{"chat", "sender"}):
		s.DmScope = "per-channel-peer"
	case slices.Equal(s.Dimensions, []string{"chat"}):
		s.DmScope = "per-channel"
	case slices.Equal(s.Dimensions, []string{"sender"}):
		s.DmScope = "per-peer"
	}
	// Dimensions not matching any known scope mapping (custom array)
	// is fine — DmScope stays empty and the UI can handle it.
}

// RoutingConfig controls the intelligent model routing feature.
// When enabled, each incoming message is scored against structural features
// (message length, code blocks, tool call history, conversation depth, attachments).
// Messages scoring below Threshold are sent to LightModel; all others use the
// agent's primary model. This reduces cost and latency for simple tasks without
// requiring any keyword matching — all scoring is language-agnostic.
type RoutingConfig struct {
	Enabled    bool    `json:"enabled"`
	LightModel string  `json:"light_model"` // model_name from model_list to use for simple tasks
	Threshold  float64 `json:"threshold"`   // complexity score in [0,1]; score >= threshold → primary model
}

// SubTurnConfig configures the SubTurn execution system.
type SubTurnConfig struct {
	MaxDepth              int `json:"max_depth"               env:"RHIZOME_AGENTS_DEFAULTS_SUBTURN_MAX_DEPTH"`
	MaxConcurrent         int `json:"max_concurrent"          env:"RHIZOME_AGENTS_DEFAULTS_SUBTURN_MAX_CONCURRENT"`
	DefaultTimeoutMinutes int `json:"default_timeout_minutes" env:"RHIZOME_AGENTS_DEFAULTS_SUBTURN_DEFAULT_TIMEOUT_MINUTES"`
	DefaultTokenBudget    int `json:"default_token_budget"    env:"RHIZOME_AGENTS_DEFAULTS_SUBTURN_DEFAULT_TOKEN_BUDGET"`
	ConcurrencyTimeoutSec int `json:"concurrency_timeout_sec" env:"RHIZOME_AGENTS_DEFAULTS_SUBTURN_CONCURRENCY_TIMEOUT_SEC"`
}

type ToolFeedbackConfig struct {
	Enabled          bool `json:"enabled"           env:"RHIZOME_AGENTS_DEFAULTS_TOOL_FEEDBACK_ENABLED"`
	MaxArgsLength    int  `json:"max_args_length"   env:"RHIZOME_AGENTS_DEFAULTS_TOOL_FEEDBACK_MAX_ARGS_LENGTH"`
	SeparateMessages bool `json:"separate_messages" env:"RHIZOME_AGENTS_DEFAULTS_TOOL_FEEDBACK_SEPARATE_MESSAGES"`
}

// SteeringMode controls how queued steering messages are dequeued.
type SteeringMode string

const (
	// SteeringOneAtATime dequeues only the first queued message per poll.
	SteeringOneAtATime SteeringMode = "one-at-a-time"
	// SteeringAll drains the entire queue in a single poll.
	SteeringAll SteeringMode = "all"
)

type AgentDefaults struct {
	Workspace                 string             `json:"workspace"                        env:"RHIZOME_AGENTS_DEFAULTS_WORKSPACE"`
	RestrictToWorkspace       bool               `json:"restrict_to_workspace"            env:"RHIZOME_AGENTS_DEFAULTS_RESTRICT_TO_WORKSPACE"`
	AllowReadOutsideWorkspace bool               `json:"allow_read_outside_workspace"     env:"RHIZOME_AGENTS_DEFAULTS_ALLOW_READ_OUTSIDE_WORKSPACE"`
	Provider                  string             `json:"provider"                         env:"RHIZOME_AGENTS_DEFAULTS_PROVIDER"`
	ModelName                 string             `json:"model_name"                       env:"RHIZOME_AGENTS_DEFAULTS_MODEL_NAME"`
	ModelFallbacks            []string           `json:"model_fallbacks,omitempty"`
	ImageModel                string             `json:"image_model,omitempty"            env:"RHIZOME_AGENTS_DEFAULTS_IMAGE_MODEL"`
	ImageModelFallbacks       []string           `json:"image_model_fallbacks,omitempty"`
	MaxTokens                 int                `json:"max_tokens"                       env:"RHIZOME_AGENTS_DEFAULTS_MAX_TOKENS"`
	ContextWindow             int                `json:"context_window,omitempty"         env:"RHIZOME_AGENTS_DEFAULTS_CONTEXT_WINDOW"`
	Temperature               *float64           `json:"temperature,omitempty"            env:"RHIZOME_AGENTS_DEFAULTS_TEMPERATURE"`
	MaxToolIterations         int                `json:"max_tool_iterations"              env:"RHIZOME_AGENTS_DEFAULTS_MAX_TOOL_ITERATIONS"`
	SummarizeMessageThreshold int                `json:"summarize_message_threshold"      env:"RHIZOME_AGENTS_DEFAULTS_SUMMARIZE_MESSAGE_THRESHOLD"`
	SummarizeTokenPercent     int                `json:"summarize_token_percent"          env:"RHIZOME_AGENTS_DEFAULTS_SUMMARIZE_TOKEN_PERCENT"`
	MaxMediaSize              int                `json:"max_media_size,omitempty"         env:"RHIZOME_AGENTS_DEFAULTS_MAX_MEDIA_SIZE"`
	Routing                   *RoutingConfig     `json:"routing,omitempty"`
	SteeringMode              SteeringMode       `json:"steering_mode,omitempty"          env:"RHIZOME_AGENTS_DEFAULTS_STEERING_MODE"`      // "one-at-a-time" (default) or "all"
	MaxParallelTurns          int                `json:"max_parallel_turns,omitempty"     env:"RHIZOME_AGENTS_DEFAULTS_MAX_PARALLEL_TURNS"` // Max concurrent turns (0 or 1 = sequential)
	SubTurn                   SubTurnConfig      `json:"subturn"                                                                                     envPrefix:"RHIZOME_AGENTS_DEFAULTS_SUBTURN_"`
	ToolFeedback              ToolFeedbackConfig `json:"tool_feedback,omitempty"`
	SplitOnMarker             bool               `json:"split_on_marker"                  env:"RHIZOME_AGENTS_DEFAULTS_SPLIT_ON_MARKER"` // split messages on <|[SPLIT]|> marker
	ContextManager            string             `json:"context_manager,omitempty"        env:"RHIZOME_AGENTS_DEFAULTS_CONTEXT_MANAGER"`
	ContextManagerConfig      json.RawMessage    `json:"context_manager_config,omitempty" env:"RHIZOME_AGENTS_DEFAULTS_CONTEXT_MANAGER_CONFIG"`
	TurnProfile               TurnProfileConfig  `json:"turn_profile,omitempty"`
	MaxLLMRetries             int                `json:"max_llm_retries,omitempty"        env:"RHIZOME_AGENTS_DEFAULTS_MAX_LLM_RETRIES"`
	LLMRetryBackoffSecs       int                `json:"llm_retry_backoff_secs,omitempty" env:"RHIZOME_AGENTS_DEFAULTS_LLM_RETRY_BACKOFF_SECS"`
}

const DefaultMaxMediaSize = 20 * 1024 * 1024 // 20 MB

func (d *AgentDefaults) GetMaxMediaSize() int {
	if d.MaxMediaSize > 0 {
		return d.MaxMediaSize
	}
	return DefaultMaxMediaSize
}

// GetToolFeedbackMaxArgsLength returns the max visible text length for tool argument previews.
func (d *AgentDefaults) GetToolFeedbackMaxArgsLength() int {
	if d.ToolFeedback.MaxArgsLength > 0 {
		return d.ToolFeedback.MaxArgsLength
	}
	return 300
}

// IsToolFeedbackEnabled returns true when tool feedback messages should be sent to the chat.
func (d *AgentDefaults) IsToolFeedbackEnabled() bool {
	return d.ToolFeedback.Enabled
}

// IsToolFeedbackSeparateMessagesEnabled returns true when each tool feedback
// update should be sent as its own chat message instead of editing a single
// in-place progress message.
func (d *AgentDefaults) IsToolFeedbackSeparateMessagesEnabled() bool {
	return d.ToolFeedback.SeparateMessages
}

// GetModelName returns the effective model name for the agent defaults.
// It prefers the new "model_name" field but falls back to "model" for backward compatibility.
func (d *AgentDefaults) GetModelName() string {
	return d.ModelName
}

// GroupTriggerConfig controls when the bot responds in group chats.
type GroupTriggerConfig struct {
	MentionOnly bool     `json:"mention_only,omitempty"`
	Prefixes    []string `json:"prefixes,omitempty"`
}

// TypingConfig controls typing indicator behavior (Phase 10).
type TypingConfig struct {
	Enabled bool `json:"enabled,omitempty"`
}

// PlaceholderConfig controls placeholder message behavior (Phase 10).
type PlaceholderConfig struct {
	Enabled bool                `json:"enabled"`
	Text    FlexibleStringSlice `json:"text,omitempty"`
}

// GetRandomText returns a random placeholder text, or default if none set.
func (p *PlaceholderConfig) GetRandomText() string {
	if len(p.Text) == 0 {
		return "Thinking..."
	}
	if len(p.Text) == 1 {
		return p.Text[0]
	}
	idx := rand.Intn(len(p.Text))
	return p.Text[idx]
}

type StreamingConfig struct {
	Enabled         bool `json:"enabled,omitempty"`
	ThrottleSeconds int  `json:"throttle_seconds,omitempty"`
	MinGrowthChars  int  `json:"min_growth_chars,omitempty"`
}

// ACPConfig configures the Agent Client Protocol bridge. The server policy
// governs tool-permission prompts served by `rhizome acp`; the client policy
// governs how Rhizome answers permission requests from external ACP agents
// it spawns (Track 62).
type ACPConfig struct {
	Server ACPPolicyConfig `json:"server,omitempty"`
	Client ACPPolicyConfig `json:"client,omitempty"`
}

// ACPPolicyConfig holds a tool-permission policy: "prompt" (default),
// "allow", or "deny".
type ACPPolicyConfig struct {
	PermissionPolicy string `json:"permission_policy,omitempty"`
	// TerminalPolicy (client side only) gates the terminal/* ACP capability:
	// "deny" (default) refuses all terminal methods; "allow" serves them via
	// the guarded exec-tool shell path. Ignored under acp.server.
	TerminalPolicy string `json:"terminal_policy,omitempty"`
	// Remote (server side only) serves ACP over /rhizome/acp/1.0.0 to
	// trusted mesh peers in addition to `rhizome acp` stdio. Ignored under
	// acp.client.
	Remote bool `json:"remote,omitempty"`
	// Runtime (client side only) selects how external ACP agent processes
	// run: "exec" (default) spawns a plain child process, "sandbox" wraps
	// the process in pkg/isolation with a per-agent scratch root, and
	// "container" runs the agent via `docker|podman run -i --rm` (see
	// Container). agents.list[].acp.runtime overrides this per binding.
	// Ignored under acp.server and for agents.list[].acp.remote bindings.
	Runtime string `json:"runtime,omitempty"`
	// Container (client side only) configures runtime="container" agents.
	Container *ACPContainerConfig `json:"container,omitempty"`
	// Sandbox (client side only) configures runtime="sandbox" agents.
	Sandbox *ACPSandboxConfig `json:"sandbox,omitempty"`
}

// ACPContainerConfig configures runtime="container" ACP agents: the agent
// binary runs inside an operator-supplied image, spawned with
// `docker|podman run -i --rm` so ACP still travels over stdin/stdout.
type ACPContainerConfig struct {
	// Engine selects the container engine: "auto" (default; resolves
	// docker, then podman, then a named error), "docker", or "podman".
	Engine string `json:"engine,omitempty"`
	// Image is the container image the agent runs in; required when
	// acp.client.runtime="container".
	Image string `json:"image,omitempty"`
	// Network selects container networking: "none", "bridge" (default),
	// or "allowlist" (accepted by the schema; spawn fails with an explicit
	// error until egress allowlisting lands).
	Network string `json:"network,omitempty"`
	// MemMB caps container memory (--memory, in MiB); 0 leaves the engine
	// default.
	MemMB int `json:"mem_mb,omitempty"`
	// Cpus caps container CPU (--cpus); 0 leaves the engine default.
	Cpus float64 `json:"cpus,omitempty"`
	// Pull selects the image pull policy: "missing" (default; pull when
	// the image is absent locally) or "never" (error when absent).
	Pull string `json:"pull,omitempty"`
}

// ACPSandboxConfig configures runtime="sandbox" ACP agents: the process is
// wrapped in pkg/isolation with a per-agent scratch root under
// <RHIZOME_HOME>/acp-sandbox/.
type ACPSandboxConfig struct {
	// Network selects sandbox networking: "inherit" (default) or "none"
	// (platform-enforced isolation — errors rather than silently running
	// unsandboxed on platforms without support).
	Network string `json:"network,omitempty"`
}

// Validate checks the ACP bridge configuration: the client runtime enum and
// the container/sandbox sub-blocks. Per-binding agents.list[].acp.runtime is
// resolved with warn-and-inherit semantics at spawn time instead.
func (a ACPConfig) Validate() error {
	mode := a.Client.Runtime
	switch mode {
	case "", "exec", "sandbox", "container":
	default:
		return fmt.Errorf(
			"acp.client.runtime must be \"exec\", \"sandbox\", or \"container\", got %q",
			mode,
		)
	}
	if c := a.Client.Container; c != nil {
		switch c.Engine {
		case "", "auto", "docker", "podman":
		default:
			return fmt.Errorf(
				"acp.client.container.engine must be \"auto\", \"docker\", or \"podman\", got %q",
				c.Engine,
			)
		}
		switch c.Network {
		case "", "none", "bridge", "allowlist":
		default:
			return fmt.Errorf(
				"acp.client.container.network must be \"none\", \"bridge\", or \"allowlist\", got %q",
				c.Network,
			)
		}
		switch c.Pull {
		case "", "missing", "never":
		default:
			return fmt.Errorf(
				"acp.client.container.pull must be \"missing\" or \"never\", got %q",
				c.Pull,
			)
		}
		if c.MemMB < 0 {
			return fmt.Errorf("acp.client.container.mem_mb must be >= 0, got %d", c.MemMB)
		}
		if c.Cpus < 0 {
			return fmt.Errorf("acp.client.container.cpus must be >= 0, got %v", c.Cpus)
		}
	}
	if s := a.Client.Sandbox; s != nil {
		switch s.Network {
		case "", "inherit", "none":
		default:
			return fmt.Errorf(
				"acp.client.sandbox.network must be \"inherit\" or \"none\", got %q",
				s.Network,
			)
		}
	}
	if mode == "container" &&
		(a.Client.Container == nil || a.Client.Container.Image == "") {
		return fmt.Errorf(
			"acp.client.container.image is required when acp.client.runtime = \"container\"",
		)
	}
	return nil
}

func (c StreamingConfig) IsZero() bool {
	return !c.Enabled && c.ThrottleSeconds == 0 && c.MinGrowthChars == 0
}

func (c StreamingConfig) WithDefaults(throttleSeconds, minGrowthChars int) StreamingConfig {
	if c.Enabled {
		if c.ThrottleSeconds == 0 {
			c.ThrottleSeconds = throttleSeconds
		}
		if c.MinGrowthChars == 0 {
			c.MinGrowthChars = minGrowthChars
		}
	}
	return c
}

type WhatsAppSettings struct {
	BridgeURL        string `json:"bridge_url"         yaml:"-" env:"RHIZOME_CHANNELS_WHATSAPP_BRIDGE_URL"`
	UseNative        bool   `json:"use_native"         yaml:"-" env:"RHIZOME_CHANNELS_WHATSAPP_USE_NATIVE"`
	SessionStorePath string `json:"session_store_path" yaml:"-" env:"RHIZOME_CHANNELS_WHATSAPP_SESSION_STORE_PATH"`
}

type TelegramSettings struct {
	Token             SecureString    `json:"token,omitzero"       yaml:"token,omitempty" env:"RHIZOME_CHANNELS_TELEGRAM_TOKEN"`
	BaseURL           string          `json:"base_url"             yaml:"-"               env:"RHIZOME_CHANNELS_TELEGRAM_BASE_URL"`
	Proxy             string          `json:"proxy"                yaml:"-"               env:"RHIZOME_CHANNELS_TELEGRAM_PROXY"`
	Streaming         StreamingConfig `json:"streaming,omitzero"   yaml:"-"`
	UseMarkdownV2     bool            `json:"use_markdown_v2"      yaml:"-"               env:"RHIZOME_CHANNELS_TELEGRAM_USE_MARKDOWN_V2"`
	MediaGroupDelayMS int             `json:"media_group_delay_ms" yaml:"-"               env:"RHIZOME_CHANNELS_TELEGRAM_MEDIA_GROUP_DELAY_MS"`
}

type FeishuSettings struct {
	AppID               string              `json:"app_id"                      yaml:"-"                            env:"RHIZOME_CHANNELS_FEISHU_APP_ID"`
	AppSecret           SecureString        `json:"app_secret,omitzero"         yaml:"app_secret,omitempty"         env:"RHIZOME_CHANNELS_FEISHU_APP_SECRET"`
	EncryptKey          SecureString        `json:"encrypt_key,omitzero"        yaml:"encrypt_key,omitempty"        env:"RHIZOME_CHANNELS_FEISHU_ENCRYPT_KEY"`
	VerificationToken   SecureString        `json:"verification_token,omitzero" yaml:"verification_token,omitempty" env:"RHIZOME_CHANNELS_FEISHU_VERIFICATION_TOKEN"`
	RandomReactionEmoji FlexibleStringSlice `json:"random_reaction_emoji"       yaml:"-"                            env:"RHIZOME_CHANNELS_FEISHU_RANDOM_REACTION_EMOJI"`
	IsLark              bool                `json:"is_lark"                     yaml:"-"                            env:"RHIZOME_CHANNELS_FEISHU_IS_LARK"`
}

type DiscordSettings struct {
	Token       SecureString `json:"token,omitzero" yaml:"token,omitempty" env:"RHIZOME_CHANNELS_DISCORD_TOKEN"`
	Proxy       string       `json:"proxy"          yaml:"-"               env:"RHIZOME_CHANNELS_DISCORD_PROXY"`
	MentionOnly bool         `json:"mention_only"   yaml:"-"               env:"RHIZOME_CHANNELS_DISCORD_MENTION_ONLY"`
}

type MaixCamSettings struct {
	Host string `json:"host" yaml:"-" env:"RHIZOME_CHANNELS_MAIXCAM_HOST"`
	Port int    `json:"port" yaml:"-" env:"RHIZOME_CHANNELS_MAIXCAM_PORT"`
}

type QQSettings struct {
	AppID                string       `json:"app_id"                   yaml:"-"                    env:"RHIZOME_CHANNELS_QQ_APP_ID"`
	AppSecret            SecureString `json:"app_secret,omitzero"      yaml:"app_secret,omitempty" env:"RHIZOME_CHANNELS_QQ_APP_SECRET"`
	MaxMessageLength     int          `json:"max_message_length"       yaml:"-"                    env:"RHIZOME_CHANNELS_QQ_MAX_MESSAGE_LENGTH"`
	MaxBase64FileSizeMiB int64        `json:"max_base64_file_size_mib" yaml:"-"                    env:"RHIZOME_CHANNELS_QQ_MAX_BASE64_FILE_SIZE_MIB"`
	SendMarkdown         bool         `json:"send_markdown"            yaml:"-"                    env:"RHIZOME_CHANNELS_QQ_SEND_MARKDOWN"`
}

type DingTalkSettings struct {
	ClientID     string       `json:"client_id"              yaml:"-"                       env:"RHIZOME_CHANNELS_DINGTALK_CLIENT_ID"`
	ClientSecret SecureString `json:"client_secret,omitzero" yaml:"client_secret,omitempty" env:"RHIZOME_CHANNELS_DINGTALK_CLIENT_SECRET"`
}

type SlackSettings struct {
	BotToken SecureString `json:"bot_token,omitzero" yaml:"bot_token,omitempty" env:"RHIZOME_CHANNELS_SLACK_BOT_TOKEN"`
	AppToken SecureString `json:"app_token,omitzero" yaml:"app_token,omitempty" env:"RHIZOME_CHANNELS_SLACK_APP_TOKEN"`
}

type MatrixSettings struct {
	Homeserver         string       `json:"homeserver"                     yaml:"-"                      env:"RHIZOME_CHANNELS_MATRIX_HOMESERVER"`
	UserID             string       `json:"user_id"                        yaml:"-"                      env:"RHIZOME_CHANNELS_MATRIX_USER_ID"`
	AccessToken        SecureString `json:"access_token,omitzero"          yaml:"access_token,omitempty" env:"RHIZOME_CHANNELS_MATRIX_ACCESS_TOKEN"`
	DeviceID           string       `json:"device_id,omitempty"            yaml:"-"`
	JoinOnInvite       bool         `json:"join_on_invite"                 yaml:"-"`
	MessageFormat      string       `json:"message_format,omitempty"       yaml:"-"`
	CryptoDatabasePath string       `json:"crypto_database_path,omitempty" yaml:"-"`
	CryptoPassphrase   string       `json:"crypto_passphrase,omitempty"    yaml:"-"`
}

// DeltaChatSettings configures the Delta Chat channel. Delta Chat is an
// email-based, end-to-end encrypted messenger; Rhizome talks to a local
// `deltachat-rpc-server` process over JSON-RPC (stdio).
//
// Email is the only required setting. A full address selects an already
// configured account in DataDir; a first-run marker such as "@nine.testrun.org"
// creates a chatmail account and tells the user which full email to save.
// Mailbox credentials stay in the Delta Chat account store. DisplayName and
// AvatarImage are optional profile settings applied on startup. Password remains
// only for legacy Rhizome-managed email configuration.
type DeltaChatSettings struct {
	Email          string       `json:"email"                     yaml:"-"                  env:"RHIZOME_CHANNELS_DELTACHAT_EMAIL"`
	Password       SecureString `json:"password,omitzero"         yaml:"password,omitempty" env:"RHIZOME_CHANNELS_DELTACHAT_PASSWORD"`
	DisplayName    string       `json:"display_name,omitempty"    yaml:"-"                  env:"RHIZOME_CHANNELS_DELTACHAT_DISPLAY_NAME"`
	AvatarImage    string       `json:"avatar_image,omitempty"    yaml:"-"                  env:"RHIZOME_CHANNELS_DELTACHAT_AVATAR_IMAGE"`
	DataDir        string       `json:"data_dir,omitempty"        yaml:"-"                  env:"RHIZOME_CHANNELS_DELTACHAT_DATA_DIR"`
	RPCServerPath  string       `json:"rpc_server_path,omitempty" yaml:"-"                  env:"RHIZOME_CHANNELS_DELTACHAT_RPC_SERVER_PATH"`
	InviteLink     string       `json:"invite_link,omitempty"     yaml:"-"                  env:"RHIZOME_CHANNELS_DELTACHAT_INVITE_LINK"`
	AllowCrosspost bool         `json:"allow_crosspost,omitempty" yaml:"-"                  env:"RHIZOME_CHANNELS_DELTACHAT_ALLOW_CROSSPOST"`
	IMAPServer     string       `json:"imap_server,omitempty"     yaml:"-"`
	IMAPPort       int          `json:"imap_port,omitempty"       yaml:"-"`
	SMTPServer     string       `json:"smtp_server,omitempty"     yaml:"-"`
	SMTPPort       int          `json:"smtp_port,omitempty"       yaml:"-"`
}

type LINESettings struct {
	ChannelSecret      SecureString `json:"channel_secret,omitzero"       yaml:"channel_secret,omitempty"       env:"RHIZOME_CHANNELS_LINE_CHANNEL_SECRET"`
	ChannelAccessToken SecureString `json:"channel_access_token,omitzero" yaml:"channel_access_token,omitempty" env:"RHIZOME_CHANNELS_LINE_CHANNEL_ACCESS_TOKEN"`
	WebhookHost        string       `json:"webhook_host"                  yaml:"-"                              env:"RHIZOME_CHANNELS_LINE_WEBHOOK_HOST"`
	WebhookPort        int          `json:"webhook_port"                  yaml:"-"                              env:"RHIZOME_CHANNELS_LINE_WEBHOOK_PORT"`
	WebhookPath        string       `json:"webhook_path"                  yaml:"-"                              env:"RHIZOME_CHANNELS_LINE_WEBHOOK_PATH"`
}

type OneBotSettings struct {
	WSUrl              string       `json:"ws_url"                yaml:"-"                      env:"RHIZOME_CHANNELS_ONEBOT_WS_URL"`
	AccessToken        SecureString `json:"access_token,omitzero" yaml:"access_token,omitempty" env:"RHIZOME_CHANNELS_ONEBOT_ACCESS_TOKEN"`
	ReconnectInterval  int          `json:"reconnect_interval"    yaml:"-"                      env:"RHIZOME_CHANNELS_ONEBOT_RECONNECT_INTERVAL"`
	GroupTriggerPrefix []string     `json:"group_trigger_prefix"  yaml:"-"                      env:"RHIZOME_CHANNELS_ONEBOT_GROUP_TRIGGER_PREFIX"`
}

type WeComGroupConfig struct {
	AllowFrom FlexibleStringSlice `json:"allow_from,omitempty"`
}

type WeComSettings struct {
	BotID               string          `json:"bot_id"                  yaml:"-"                env:"BOT_ID"`
	Secret              SecureString    `json:"secret,omitzero"         yaml:"secret,omitempty" env:"SECRET"`
	WebSocketURL        string          `json:"websocket_url,omitempty" yaml:"-"                env:"WEBSOCKET_URL"`
	SendThinkingMessage bool            `json:"send_thinking_message"   yaml:"-"                env:"SEND_THINKING_MESSAGE"`
	Streaming           StreamingConfig `json:"streaming,omitzero"      yaml:"-"`
}

func (c *WeComSettings) SetSecret(secret string) {
	c.Secret = *NewSecureString(secret)
}

type WeixinSettings struct {
	Token      SecureString `json:"token,omitzero"       yaml:"token,omitempty" env:"RHIZOME_CHANNELS_WEIXIN_TOKEN"`
	AccountID  string       `json:"account_id,omitempty" yaml:"-"               env:"RHIZOME_CHANNELS_WEIXIN_ACCOUNT_ID"`
	BaseURL    string       `json:"base_url"             yaml:"-"               env:"RHIZOME_CHANNELS_WEIXIN_BASE_URL"`
	CDNBaseURL string       `json:"cdn_base_url"         yaml:"-"               env:"RHIZOME_CHANNELS_WEIXIN_CDN_BASE_URL"`
	Proxy      string       `json:"proxy"                yaml:"-"               env:"RHIZOME_CHANNELS_WEIXIN_PROXY"`
}

// SetToken sets the Weixin token and marks it as dirty for security saving
func (c *WeixinSettings) SetToken(token string) {
	c.Token = *NewSecureString(token)
}

type PicoSettings struct {
	Token           SecureString    `json:"token,omitzero"              yaml:"token,omitempty" env:"RHIZOME_CHANNELS_PICO_TOKEN"`
	AllowTokenQuery bool            `json:"allow_token_query,omitempty" yaml:"-"`
	AllowOrigins    []string        `json:"allow_origins,omitempty"     yaml:"-"`
	Streaming       StreamingConfig `json:"streaming,omitzero"          yaml:"-"`
	PingInterval    int             `json:"ping_interval,omitempty"     yaml:"-"`
	ReadTimeout     int             `json:"read_timeout,omitempty"      yaml:"-"`
	WriteTimeout    int             `json:"write_timeout,omitempty"     yaml:"-"`
	MaxConnections  int             `json:"max_connections,omitempty"   yaml:"-"`
}

// SetToken sets the Pico token and marks it as dirty for security saving
func (c *PicoSettings) SetToken(token string) {
	c.Token = *NewSecureString(token)
}

type PicoClientSettings struct {
	URL          string       `json:"url"                     yaml:"-"               env:"RHIZOME_CHANNELS_PICO_CLIENT_URL"`
	Token        SecureString `json:"token,omitzero"          yaml:"token,omitempty" env:"RHIZOME_CHANNELS_PICO_CLIENT_TOKEN"`
	SessionID    string       `json:"session_id,omitempty"    yaml:"-"`
	PingInterval int          `json:"ping_interval,omitempty" yaml:"-"`
	ReadTimeout  int          `json:"read_timeout,omitempty"  yaml:"-"`
}

type IRCSettings struct {
	Server           string              `json:"server"                     yaml:"-"                           env:"RHIZOME_CHANNELS_IRC_SERVER"`
	TLS              bool                `json:"tls"                        yaml:"-"                           env:"RHIZOME_CHANNELS_IRC_TLS"`
	Nick             string              `json:"nick"                       yaml:"-"                           env:"RHIZOME_CHANNELS_IRC_NICK"`
	User             string              `json:"user,omitempty"             yaml:"-"                           env:"RHIZOME_CHANNELS_IRC_USER"`
	RealName         string              `json:"real_name,omitempty"        yaml:"-"`
	Password         SecureString        `json:"password,omitzero"          yaml:"password,omitempty"          env:"RHIZOME_CHANNELS_IRC_PASSWORD"`
	NickServPassword SecureString        `json:"nickserv_password,omitzero" yaml:"nickserv_password,omitempty" env:"RHIZOME_CHANNELS_IRC_NICKSERV_PASSWORD"`
	SASLUser         string              `json:"sasl_user"                  yaml:"-"                           env:"RHIZOME_CHANNELS_IRC_SASL_USER"`
	SASLPassword     SecureString        `json:"sasl_password,omitzero"     yaml:"sasl_password,omitempty"     env:"RHIZOME_CHANNELS_IRC_SASL_PASSWORD"`
	Channels         FlexibleStringSlice `json:"channels"                   yaml:"-"                           env:"RHIZOME_CHANNELS_IRC_CHANNELS"`
	RequestCaps      FlexibleStringSlice `json:"request_caps,omitempty"     yaml:"-"`
}

type VKSettings struct {
	Token   SecureString `json:"token,omitzero" yaml:"token,omitempty" env:"RHIZOME_CHANNELS_VK_TOKEN"`
	GroupID int          `json:"group_id"       yaml:"-"               env:"RHIZOME_CHANNELS_VK_GROUP_ID"`
}

func (c *VKSettings) SetToken(token string) {
	c.Token = *NewSecureString(token)
}

// TeamsWebhookSettings configures the output-only Microsoft Teams webhook channel.
// Multiple webhook targets can be configured and selected via ChatID at send time.
type TeamsWebhookSettings struct {
	Webhooks map[string]TeamsWebhookTarget `json:"webhooks" yaml:"webhooks,omitempty"`
}

// TeamsWebhookTarget represents a single Teams webhook destination.
type TeamsWebhookTarget struct {
	WebhookURL SecureString `json:"webhook_url,omitzero" yaml:"webhook_url,omitempty"`
	Title      string       `json:"title,omitempty"      yaml:"-"`
}

type MQTTSettings struct {
	Broker      string       `json:"broker"                 yaml:"-"                  env:"RHIZOME_CHANNELS_MQTT_BROKER"`
	AgentID     string       `json:"agent_id"               yaml:"-"                  env:"RHIZOME_CHANNELS_MQTT_AGENT_ID"`
	TopicPrefix string       `json:"topic_prefix,omitempty" yaml:"-"                  env:"RHIZOME_CHANNELS_MQTT_TOPIC_PREFIX"`
	Username    SecureString `json:"username,omitzero"      yaml:"username,omitempty" env:"RHIZOME_CHANNELS_MQTT_USERNAME"`
	Password    SecureString `json:"password,omitzero"      yaml:"password,omitempty" env:"RHIZOME_CHANNELS_MQTT_PASSWORD"`
	ClientID    string       `json:"client_id,omitempty"    yaml:"-"                  env:"RHIZOME_CHANNELS_MQTT_CLIENT_ID"`
	KeepAlive   int          `json:"keep_alive,omitempty"   yaml:"-"                  env:"RHIZOME_CHANNELS_MQTT_KEEP_ALIVE"`
	QoS         int          `json:"qos,omitempty"          yaml:"-"                  env:"RHIZOME_CHANNELS_MQTT_QOS"`
}

// SlackWebhookSettings configures the output-only Slack webhook channel.
type SlackWebhookSettings struct {
	Webhooks map[string]SlackWebhookTarget `json:"webhooks" yaml:"webhooks,omitempty"`
}

// SlackWebhookTarget represents a single Slack Incoming Webhook destination.
type SlackWebhookTarget struct {
	WebhookURL SecureString `json:"webhook_url,omitzero" yaml:"webhook_url,omitempty"`
	Username   string       `json:"username,omitempty"   yaml:"-"`
	IconEmoji  string       `json:"icon_emoji,omitempty" yaml:"-"`
}

type HeartbeatConfig struct {
	Enabled  bool `json:"enabled"  env:"RHIZOME_HEARTBEAT_ENABLED"`
	Interval int  `json:"interval" env:"RHIZOME_HEARTBEAT_INTERVAL"` // minutes, min 5
}

type DevicesConfig struct {
	Enabled    bool `json:"enabled"     env:"RHIZOME_DEVICES_ENABLED"`
	MonitorUSB bool `json:"monitor_usb" env:"RHIZOME_DEVICES_MONITOR_USB"`
}

type VoiceConfig struct {
	ModelName         string `json:"model_name,omitempty"         env:"RHIZOME_VOICE_MODEL_NAME"`
	TTSModelName      string `json:"tts_model_name,omitempty"     env:"RHIZOME_VOICE_TTS_MODEL_NAME"`
	EchoTranscription bool   `json:"echo_transcription"           env:"RHIZOME_VOICE_ECHO_TRANSCRIPTION"`
	ElevenLabsAPIKey  string `json:"elevenlabs_api_key,omitempty" env:"RHIZOME_VOICE_ELEVENLABS_API_KEY"`
}

type ModelStreamingConfig struct {
	Enabled bool `json:"enabled,omitempty"`
}

func (c ModelStreamingConfig) IsZero() bool {
	return !c.Enabled
}

// ModelConfig represents a model-centric provider configuration.
// It allows adding new providers (especially OpenAI-compatible ones) via configuration only.
// The Model field may be either a plain model identifier or a provider-prefixed
// identifier such as "openai/gpt-5.4" or "nvidia/z-ai/glm-5.1".
// Supported providers include openai, anthropic, antigravity, claude-cli,
// codex-cli, github-copilot, and named OpenAI-compatible protocols such as
// groq, deepseek, modelscope, and novita.
type ModelConfig struct {
	// Required fields
	ModelName string `json:"model_name"` // User-facing alias for the model
	Provider  string `json:"provider"`   // Provider name for routing and selection. When empty, provider resolution infers it from Model.
	Model     string `json:"model"`      // Model identifier, optionally provider-prefixed.

	// HTTP-based providers
	APIBase   string   `json:"api_base,omitempty"`  // API endpoint URL
	Proxy     string   `json:"proxy,omitempty"`     // HTTP proxy URL
	Fallbacks []string `json:"fallbacks,omitempty"` // Fallback model names for failover

	// Special providers (CLI-based, OAuth, etc.)
	AuthMethod  string `json:"auth_method,omitempty"`  // Authentication method: oauth, token
	ConnectMode string `json:"connect_mode,omitempty"` // Connection mode: stdio, grpc
	Workspace   string `json:"workspace,omitempty"`    // Workspace path for CLI-based providers

	// Optional optimizations
	RPM                 int                  `json:"rpm,omitempty"`              // Requests per minute limit
	MaxTokensField      string               `json:"max_tokens_field,omitempty"` // Field name for max tokens (e.g., "max_completion_tokens")
	RequestTimeout      int                  `json:"request_timeout,omitempty"`
	ThinkingLevel       string               `json:"thinking_level,omitempty"`        // Extended thinking: off|low|medium|high|xhigh|adaptive
	ToolSchemaTransform string               `json:"tool_schema_transform,omitempty"` // Optional tool schema compatibility transform (e.g. "simple")
	Streaming           ModelStreamingConfig `json:"streaming,omitzero"`              // Opt-in for provider streaming on this model entry
	ExtraBody           map[string]any       `json:"extra_body,omitempty"`            // Additional fields to inject into request body
	CustomHeaders       map[string]string    `json:"custom_headers,omitempty"`        // Additional headers to inject into every HTTP request
	// SessionHeader names an HTTP header that carries the turn's session key
	// on every request (e.g. "x-opencode-session" for OpenCode Go).
	SessionHeader string `json:"session_header,omitempty"`
	// ModuleAutostart opts a module:// api_base binding into starting an
	// ondemand module on first use. Default off — fetching multi-GB weights
	// because an agent call resolved a provider is an operator decision.
	ModuleAutostart bool `json:"module_autostart,omitempty"`

	APIKeys SecureStrings `json:"api_keys,omitzero" yaml:"api_keys,omitempty"` // API authentication keys (multiple keys for failover)

	// Enabled indicates whether this model entry is active. When omitted in
	// existing configs, the field is inferred during load: models with API keys
	// or the reserved "local-model" name are auto-enabled.
	Enabled bool `json:"enabled,omitempty" yaml:"enabled,omitempty"`
	// UserAgent is the user agent string to use for HTTP requests.
	UserAgent string `json:"user_agent,omitempty" yaml:"-"`

	// isVirtual marks this model as a virtual model generated from multi-key expansion.
	// Virtual models should not be persisted to config files.
	isVirtual bool
}

// APIKey returns the first API key from apiKeys
func (c *ModelConfig) APIKey() string {
	if len(c.APIKeys) > 0 {
		return c.APIKeys[0].String()
	}
	return ""
}

// IsVirtual returns true if this model was generated from multi-key expansion.
func (c *ModelConfig) IsVirtual() bool {
	return c.isVirtual
}

// Validate checks if the ModelConfig has all required fields.
func (c *ModelConfig) Validate() error {
	if c.ModelName == "" {
		return fmt.Errorf("model_name is required")
	}
	if c.Model == "" {
		return fmt.Errorf("model is required")
	}
	if _, err := providercommon.NormalizeToolSchemaTransform(c.ToolSchemaTransform); err != nil {
		return err
	}

	// Reject whitespace in model identifier
	if strings.ContainsAny(c.Model, " \t\n\r") {
		return fmt.Errorf("model identifier contains whitespace")
	}

	// Reject leading slash
	if strings.HasPrefix(c.Model, "/") {
		return fmt.Errorf("model identifier must not start with /")
	}

	// Reject consecutive slashes
	if strings.Contains(c.Model, "//") {
		return fmt.Errorf("model identifier must not contain //")
	}
	return nil
}

func (c *ModelConfig) SetAPIKey(value string) {
	if len(c.APIKeys) > 0 {
		c.APIKeys[0].Set(value)
	} else {
		c.APIKeys = append(c.APIKeys, NewSecureString(value))
	}
}

type ToolDiscoveryConfig struct {
	Enabled          bool `json:"enabled"            env:"RHIZOME_TOOLS_DISCOVERY_ENABLED"`
	TTL              int  `json:"ttl"                env:"RHIZOME_TOOLS_DISCOVERY_TTL"`
	MaxSearchResults int  `json:"max_search_results" env:"RHIZOME_MAX_SEARCH_RESULTS"`
	UseBM25          bool `json:"use_bm25"           env:"RHIZOME_TOOLS_DISCOVERY_USE_BM25"`
	UseRegex         bool `json:"use_regex"          env:"RHIZOME_TOOLS_DISCOVERY_USE_REGEX"`
}

type ToolConfig struct {
	Enabled bool `json:"enabled" yaml:"-" env:"ENABLED"`
}

type MessageToolsConfig struct {
	ToolConfig `yaml:"-" envPrefix:"RHIZOME_TOOLS_MESSAGE_"`

	MediaEnabled bool `json:"media_enabled" yaml:"-" env:"RHIZOME_TOOLS_MESSAGE_MEDIA_ENABLED"`
}

type BraveConfig struct {
	Enabled    bool          `json:"enabled"           yaml:"-"                  env:"RHIZOME_TOOLS_WEB_BRAVE_ENABLED"`
	APIKeys    SecureStrings `json:"api_keys,omitzero" yaml:"api_keys,omitempty" env:"RHIZOME_TOOLS_WEB_BRAVE_API_KEYS"`
	MaxResults int           `json:"max_results"       yaml:"-"                  env:"RHIZOME_TOOLS_WEB_BRAVE_MAX_RESULTS"`
}

// APIKey returns the Brave API key
func (c *BraveConfig) APIKey() string {
	if len(c.APIKeys) == 0 {
		return ""
	}
	return c.APIKeys[0].String()
}

// SetAPIKey sets the Brave API key
func (c *BraveConfig) SetAPIKey(key string) {
	c.APIKeys = SimpleSecureStrings(key)
}

func (c *BraveConfig) SetAPIKeys(keys []string) {
	c.APIKeys = SimpleSecureStrings(keys...)
}

type TavilyConfig struct {
	Enabled    bool          `json:"enabled"           yaml:"-"                  env:"RHIZOME_TOOLS_WEB_TAVILY_ENABLED"`
	APIKeys    SecureStrings `json:"api_keys,omitzero" yaml:"api_keys,omitempty" env:"RHIZOME_TOOLS_WEB_TAVILY_API_KEYS"`
	BaseURL    string        `json:"base_url"          yaml:"-"                  env:"RHIZOME_TOOLS_WEB_TAVILY_BASE_URL"`
	MaxResults int           `json:"max_results"       yaml:"-"                  env:"RHIZOME_TOOLS_WEB_TAVILY_MAX_RESULTS"`
}

// APIKey returns the Tavily API key
func (c *TavilyConfig) APIKey() string {
	if len(c.APIKeys) == 0 {
		return ""
	}
	return c.APIKeys[0].String()
}

// SetAPIKey sets the Tavily API key
func (c *TavilyConfig) SetAPIKey(key string) {
	c.APIKeys = SimpleSecureStrings(key)
}

// SetAPIKeys sets the Tavily API keys
func (c *TavilyConfig) SetAPIKeys(keys []string) {
	c.APIKeys = make(SecureStrings, len(keys))
	for i, k := range keys {
		c.APIKeys[i] = NewSecureString(k)
	}
}

type KagiConfig struct {
	Enabled    bool          `json:"enabled"           yaml:"-"                  env:"RHIZOME_TOOLS_WEB_KAGI_ENABLED"`
	APIKeys    SecureStrings `json:"api_keys,omitzero" yaml:"api_keys,omitempty" env:"RHIZOME_TOOLS_WEB_KAGI_API_KEYS"`
	BaseURL    string        `json:"base_url"          yaml:"-"                  env:"RHIZOME_TOOLS_WEB_KAGI_BASE_URL"`
	MaxResults int           `json:"max_results"       yaml:"-"                  env:"RHIZOME_TOOLS_WEB_KAGI_MAX_RESULTS"`
}

// APIKey returns the Kagi API key
func (c *KagiConfig) APIKey() string {
	if len(c.APIKeys) == 0 {
		return ""
	}
	return c.APIKeys[0].String()
}

// SetAPIKey sets the Kagi API key
func (c *KagiConfig) SetAPIKey(key string) {
	c.APIKeys = SimpleSecureStrings(key)
}

// SetAPIKeys sets the Kagi API keys
func (c *KagiConfig) SetAPIKeys(keys []string) {
	c.APIKeys = SimpleSecureStrings(keys...)
}

type DuckDuckGoConfig struct {
	Enabled    bool `json:"enabled"     env:"RHIZOME_TOOLS_WEB_DUCKDUCKGO_ENABLED"`
	MaxResults int  `json:"max_results" env:"RHIZOME_TOOLS_WEB_DUCKDUCKGO_MAX_RESULTS"`
}

type SogouConfig struct {
	Enabled    bool `json:"enabled"     env:"RHIZOME_TOOLS_WEB_SOGOU_ENABLED"`
	MaxResults int  `json:"max_results" env:"RHIZOME_TOOLS_WEB_SOGOU_MAX_RESULTS"`
}

type GeminiSearchConfig struct {
	Enabled    bool         `json:"enabled"          yaml:"-"                 env:"RHIZOME_TOOLS_WEB_GEMINI_ENABLED"`
	APIKey     SecureString `json:"api_key,omitzero" yaml:"api_key,omitempty" env:"RHIZOME_TOOLS_WEB_GEMINI_API_KEY"`
	Model      string       `json:"model"            yaml:"-"                 env:"RHIZOME_TOOLS_WEB_GEMINI_MODEL"`
	MaxResults int          `json:"max_results"      yaml:"-"                 env:"RHIZOME_TOOLS_WEB_GEMINI_MAX_RESULTS"`
}

type PerplexityConfig struct {
	Enabled    bool          `json:"enabled"           yaml:"-"                  env:"RHIZOME_TOOLS_WEB_PERPLEXITY_ENABLED"`
	APIKeys    SecureStrings `json:"api_keys,omitzero" yaml:"api_keys,omitempty" env:"RHIZOME_TOOLS_WEB_PERPLEXITY_API_KEYS"`
	MaxResults int           `json:"max_results"       yaml:"-"                  env:"RHIZOME_TOOLS_WEB_PERPLEXITY_MAX_RESULTS"`
}

// APIKey returns the Perplexity API key
func (c *PerplexityConfig) APIKey() string {
	if len(c.APIKeys) == 0 {
		return ""
	}
	return c.APIKeys[0].String()
}

// SetAPIKey sets the Perplexity API key
func (c *PerplexityConfig) SetAPIKey(key string) {
	c.APIKeys = SimpleSecureStrings(key)
}

type SearXNGConfig struct {
	Enabled    bool   `json:"enabled"     env:"RHIZOME_TOOLS_WEB_SEARXNG_ENABLED"`
	BaseURL    string `json:"base_url"    env:"RHIZOME_TOOLS_WEB_SEARXNG_BASE_URL"`
	MaxResults int    `json:"max_results" env:"RHIZOME_TOOLS_WEB_SEARXNG_MAX_RESULTS"`
}

type GLMSearchConfig struct {
	Enabled bool         `json:"enabled"          yaml:"-"                 env:"RHIZOME_TOOLS_WEB_GLM_ENABLED"`
	APIKey  SecureString `json:"api_key,omitzero" yaml:"api_key,omitempty" env:"RHIZOME_TOOLS_WEB_GLM_API_KEY"`
	BaseURL string       `json:"base_url"         yaml:"-"                 env:"RHIZOME_TOOLS_WEB_GLM_BASE_URL"`
	// SearchEngine specifies the search backend: "search_std" (default),
	// "search_pro", "search_pro_sogou", or "search_pro_quark".
	SearchEngine string `json:"search_engine" yaml:"-" env:"RHIZOME_TOOLS_WEB_GLM_SEARCH_ENGINE"`
	MaxResults   int    `json:"max_results"   yaml:"-" env:"RHIZOME_TOOLS_WEB_GLM_MAX_RESULTS"`
}

type BaiduSearchConfig struct {
	Enabled    bool         `json:"enabled"          yaml:"-"                 env:"RHIZOME_TOOLS_WEB_BAIDU_ENABLED"`
	APIKey     SecureString `json:"api_key,omitzero" yaml:"api_key,omitempty" env:"RHIZOME_TOOLS_WEB_BAIDU_API_KEY"`
	BaseURL    string       `json:"base_url"         yaml:"-"                 env:"RHIZOME_TOOLS_WEB_BAIDU_BASE_URL"`
	MaxResults int          `json:"max_results"      yaml:"-"                 env:"RHIZOME_TOOLS_WEB_BAIDU_MAX_RESULTS"`
}

type WebToolsConfig struct {
	ToolConfig  `                   yaml:"-"                      envPrefix:"RHIZOME_TOOLS_WEB_"`
	Brave       BraveConfig        `yaml:"brave,omitempty"                                       json:"brave"`
	Tavily      TavilyConfig       `yaml:"tavily,omitempty"                                      json:"tavily"`
	Kagi        KagiConfig         `yaml:"kagi,omitempty"                                        json:"kagi"`
	Sogou       SogouConfig        `yaml:"-"                                                     json:"sogou"`
	DuckDuckGo  DuckDuckGoConfig   `yaml:"-"                                                     json:"duckduckgo"`
	Gemini      GeminiSearchConfig `yaml:"gemini,omitempty"                                      json:"gemini"`
	Perplexity  PerplexityConfig   `yaml:"perplexity,omitempty"                                  json:"perplexity"`
	SearXNG     SearXNGConfig      `yaml:"-"                                                     json:"searxng"`
	GLMSearch   GLMSearchConfig    `yaml:"glm_search,omitempty"                                  json:"glm_search"`
	BaiduSearch BaiduSearchConfig  `yaml:"baidu_search,omitempty"                                json:"baidu_search"`
	Provider    string             `yaml:"-"                                                     json:"provider,omitempty" env:"RHIZOME_TOOLS_WEB_PROVIDER"`
	// PreferNative controls whether to use provider-native web search when
	// the active LLM supports it (e.g. OpenAI web_search_preview). When true,
	// the client-side web_search tool is hidden to avoid duplicate search surfaces,
	// and the provider's built-in search is used instead. Falls back to client-side
	// search when the provider does not support native search.
	PreferNative bool `yaml:"-" json:"prefer_native" env:"RHIZOME_TOOLS_WEB_PREFER_NATIVE"`
	// Proxy is an optional proxy URL for web tools (http/https/socks5/socks5h).
	// For authenticated proxies, prefer HTTP_PROXY/HTTPS_PROXY env vars instead of embedding credentials in config.
	Proxy                string              `yaml:"-" json:"proxy,omitempty"                  env:"RHIZOME_TOOLS_WEB_PROXY"`
	FetchLimitBytes      int64               `yaml:"-" json:"fetch_limit_bytes,omitempty"      env:"RHIZOME_TOOLS_WEB_FETCH_LIMIT_BYTES"`
	Format               string              `yaml:"-" json:"format,omitempty"                 env:"RHIZOME_TOOLS_WEB_FORMAT"`
	PrivateHostWhitelist FlexibleStringSlice `yaml:"-" json:"private_host_whitelist,omitempty" env:"RHIZOME_TOOLS_WEB_PRIVATE_HOST_WHITELIST"`
}

type CronToolsConfig struct {
	ToolConfig `envPrefix:"RHIZOME_TOOLS_CRON_"`
	// 0 means no timeout.
	ExecTimeoutMinutes    int      `json:"exec_timeout_minutes"    env:"RHIZOME_TOOLS_CRON_EXEC_TIMEOUT_MINUTES"`
	AllowCommand          bool     `json:"allow_command"           env:"RHIZOME_TOOLS_CRON_ALLOW_COMMAND"`
	CommandAllowedRemotes []string `json:"command_allowed_remotes" env:"RHIZOME_TOOLS_CRON_COMMAND_ALLOWED_REMOTES"`
}

type ExecConfig struct {
	ToolConfig          `         envPrefix:"RHIZOME_TOOLS_EXEC_"`
	EnableDenyPatterns  bool     `                                json:"enable_deny_patterns"  env:"RHIZOME_TOOLS_EXEC_ENABLE_DENY_PATTERNS"`
	AllowRemote         bool     `                                json:"allow_remote"          env:"RHIZOME_TOOLS_EXEC_ALLOW_REMOTE"`
	CustomDenyPatterns  []string `                                json:"custom_deny_patterns"  env:"RHIZOME_TOOLS_EXEC_CUSTOM_DENY_PATTERNS"`
	CustomAllowPatterns []string `                                json:"custom_allow_patterns" env:"RHIZOME_TOOLS_EXEC_CUSTOM_ALLOW_PATTERNS"`
	TimeoutSeconds      int      `                                json:"timeout_seconds"       env:"RHIZOME_TOOLS_EXEC_TIMEOUT_SECONDS"` // 0 means use default (60s)
}

type SkillsToolsConfig struct {
	ToolConfig `                       yaml:"-"                    envPrefix:"RHIZOME_TOOLS_SKILLS_"`
	Registries SkillsRegistriesConfig `yaml:"registries,omitempty"                                   json:"registries"`
	// Deprecated: use registries.github instead.
	Github                SkillsGithubConfig `yaml:"github,omitempty" json:"github"`
	MaxConcurrentSearches int                `yaml:"-"                json:"max_concurrent_searches" env:"RHIZOME_TOOLS_SKILLS_MAX_CONCURRENT_SEARCHES"`
	SearchCache           SearchCacheConfig  `yaml:"-"                json:"search_cache"`
}

type MediaCleanupConfig struct {
	ToolConfig `    envPrefix:"RHIZOME_MEDIA_CLEANUP_"`
	MaxAge     int `                                   json:"max_age_minutes"  env:"RHIZOME_MEDIA_CLEANUP_MAX_AGE"`
	Interval   int `                                   json:"interval_minutes" env:"RHIZOME_MEDIA_CLEANUP_INTERVAL"`
}

type ReadFileToolConfig struct {
	Enabled         bool   `json:"enabled"`
	Mode            string `json:"mode"`
	MaxReadFileSize int    `json:"max_read_file_size"`
}

// BrowserBackendConfig holds per-backend settings for browser automation.
// APIKey is a SecureString so values migrate to .security.yml automatically;
// non-secret fields stay out of .security.yml via yaml:"-" (matching the
// pattern used by the web-search backend configs).
type BrowserBackendConfig struct {
	APIKey         SecureString      `json:"api_key,omitempty"         yaml:"api_key,omitempty"`
	AccountID      string            `json:"account_id,omitempty"      yaml:"-"`
	ProjectID      string            `json:"project_id,omitempty"      yaml:"-"`
	BaseURL        string            `json:"base_url,omitempty"        yaml:"-"`
	EndpointURL    string            `json:"endpoint_url,omitempty"    yaml:"-"`
	ExecutablePath string            `json:"executable_path,omitempty" yaml:"-"`
	SessionName    string            `json:"session_name,omitempty"    yaml:"-"`
	Provider       string            `json:"provider,omitempty"        yaml:"-"`
	Env            map[string]string `json:"env,omitempty"             yaml:"-"`
}

// BrowserBackendsConfig maps browser backend ids to their settings.
// UnmarshalYAML merges .security.yml secrets into the entries already loaded
// from config.json instead of replacing them — a plain map unmarshal would
// replace each entry wholesale, wiping the non-secret fields that live only
// in config.json.
type BrowserBackendsConfig map[string]BrowserBackendConfig

// UnmarshalYAML overlays secrets from .security.yml onto the existing
// entries. Entries absent from config.json are ignored: a secret-only entry
// is unconfigurable and usually means the user removed the backend.
func (m *BrowserBackendsConfig) UnmarshalYAML(value *yaml.Node) error {
	var incoming map[string]BrowserBackendConfig
	if err := value.Decode(&incoming); err != nil {
		return err
	}
	if *m == nil {
		*m = BrowserBackendsConfig{}
	}
	// Entries absent from config.json are ignored regardless of the current
	// map size: a secret-only entry is unconfigurable (all non-secret fields
	// are yaml:"-") and usually means the user removed the backend.
	for id, bc := range incoming {
		old, ok := (*m)[id]
		if !ok {
			continue
		}
		if bc.APIKey.String() != "" {
			old.APIKey = bc.APIKey
		}
		(*m)[id] = old
	}
	return nil
}

// MarshalYAML writes only backends that carry a secret; everything else lives
// in config.json, so .security.yml stays a secrets-only overlay.
func (m BrowserBackendsConfig) MarshalYAML() (any, error) {
	out := make(map[string]BrowserBackendConfig, len(m))
	for id, bc := range m {
		if bc.APIKey.String() != "" {
			out[id] = bc
		}
	}
	return out, nil
}

// BrowserToolsConfig configures the browser automation tools. The browser
// backend is selected by DefaultBackend; per-backend credentials and options
// live in Backends keyed by catalog backend id.
type BrowserToolsConfig struct {
	ToolConfig           `                      yaml:"-"                  envPrefix:"RHIZOME_TOOLS_BROWSER_"`
	DefaultBackend       string                `yaml:"-"                                                     json:"default_backend"                  env:"RHIZOME_TOOLS_BROWSER_DEFAULT_BACKEND"`
	SessionTimeout       string                `yaml:"-"                                                     json:"session_timeout"                  env:"RHIZOME_TOOLS_BROWSER_SESSION_TIMEOUT"`
	PrivateHostWhitelist FlexibleStringSlice   `yaml:"-"                                                     json:"private_host_whitelist,omitempty" env:"RHIZOME_TOOLS_BROWSER_PRIVATE_HOST_WHITELIST"`
	Backends             BrowserBackendsConfig `yaml:"backends,omitempty"                                    json:"backends,omitempty"`
}

// GetSessionTimeout returns the parsed session timeout (default 10m).
func (c *BrowserToolsConfig) GetSessionTimeout() time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(c.SessionTimeout)); err == nil && d > 0 {
		return d
	}
	return 10 * time.Minute
}

// IsZero lets yaml omitempty drop the `browser:` section from .security.yml
// when no backend holds a secret — Backends is the only yaml-visible field.
func (c BrowserToolsConfig) IsZero() bool {
	for _, bc := range c.Backends {
		if bc.APIKey.String() != "" {
			return false
		}
	}
	return true
}

// Web3ToolsConfig configures the read-only Ethereum JSON-RPC tools
// (web3_*). Endpoints are operator-configured only — tools never accept
// URLs at call time. APIKey is a SecureString so it migrates to
// .security.yml and joins the SensitiveDataReplacer automatically.
type Web3ToolsConfig struct {
	ToolConfig `yaml:"-" envPrefix:"RHIZOME_TOOLS_WEB3_"`
	// Endpoint overrides resolution entirely (e.g. "http://127.0.0.1:8545").
	// Empty means resolve from module configuration.
	Endpoint string `json:"endpoint,omitempty" yaml:"-" env:"RHIZOME_TOOLS_WEB3_ENDPOINT"`
	// APIKey is sent as a Bearer token to the resolved endpoint.
	APIKey SecureString `json:"api_key,omitzero" yaml:"api_key,omitempty" env:"RHIZOME_TOOLS_WEB3_API_KEY"`
	// ChainIDs restricts which networks tools will query (decimal IDs).
	// Empty = any chain. Checked against eth_chainId at resolution.
	ChainIDs []uint64 `json:"chain_ids,omitempty" yaml:"-"`
	// MaxLogRange caps the web3_logs block-range width (0 → default 10000).
	MaxLogRange uint64 `json:"max_log_range,omitempty" yaml:"-"`
	// TimeoutSeconds bounds each JSON-RPC call (0 → default 30s).
	TimeoutSeconds int `json:"timeout_seconds,omitempty" yaml:"-"`
	// AllowPrivateEndpoints permits loopback/private-IP endpoints — the
	// nimbus-verified-proxy default listen is http://127.0.0.1:8545. Setting
	// false wires the safe-dial SSRF guard (private/restricted IPs and
	// DNS-rebinding are blocked at dial time).
	AllowPrivateEndpoints bool `json:"allow_private_endpoints" yaml:"-"`
	// Signing gates the write path (web3_send/web3_sign/web3_approve) behind
	// a second flag plus policy allowlists. Default-off; requires Enabled too.
	Signing Web3SigningConfig `json:"signing,omitempty" yaml:"-"`
	// Watches are daemon-polled eth_getLogs subscriptions → web3.event
	// runtime events (the nimbus proxy has no subscription support, so
	// polling is the only option). Bounded at 8 watches.
	Watches []Web3WatchConfig `json:"watches,omitempty" yaml:"-"`
	// WatchConfirmations delays watch emission until a log is this many
	// blocks deep (reorg protection). 0 = emit at head. Capped at 64.
	WatchConfirmations uint64 `json:"watch_confirmations,omitempty" yaml:"-"`
	// ApprovalChannels allows `/web3 pending|approve|reject` channel
	// commands from these scopes: "channel" or "channel:chat_id". Empty =
	// channel approvals disabled (the safe default).
	ApprovalChannels []string `json:"approval_channels,omitempty" yaml:"-"`
}

// Web3WatchConfig is one polled log watch. Contract accepts a 0x address,
// an ABI-registry label, or an ENS name (resolved at daemon start).
type Web3WatchConfig struct {
	// Name identifies the watch (used in state and events).
	Name string `json:"name"`
	// Contract is the address/label/ENS to filter logs by.
	Contract string `json:"contract"`
	// Topics optionally narrows the eth_getLogs filter (0x32-byte values;
	// null entries can't be expressed — omit a position instead).
	Topics []string `json:"topics,omitempty"`
	// IntervalSeconds is the poll cadence (0 → default 60s; floor 30s).
	IntervalSeconds int `json:"interval_seconds,omitempty"`
}

// GetInterval returns the watch's poll cadence with the floor applied.
func (w *Web3WatchConfig) GetInterval() time.Duration {
	if w.IntervalSeconds <= 0 {
		return 60 * time.Second
	}
	if w.IntervalSeconds < 30 {
		return 30 * time.Second
	}
	return time.Duration(w.IntervalSeconds) * time.Second
}

// Web3SigningConfig gates signing/send tools. Disabled by default — when
// enabled, every operation still requires a durable human approval from the
// pending queue; this config is a policy pre-filter, not an authorization.
type Web3SigningConfig struct {
	// Enabled permits the signing tools to queue approvals.
	Enabled bool `json:"enabled,omitempty" yaml:"-"`
	// FromAddresses restricts which wallet addresses may sign. Empty denies
	// all signing — an explicit signer list is mandatory.
	FromAddresses []string `json:"from_addresses,omitempty" yaml:"-"`
	// AllowContracts restricts the `to` address of value/data-bearing sends.
	// Empty = any contract.
	AllowContracts []string `json:"allow_contracts,omitempty" yaml:"-"`
	// AllowMethods restricts calldata 4-byte selectors ("0xa9059cbb").
	// Empty = any method.
	AllowMethods []string `json:"allow_methods,omitempty" yaml:"-"`
	// MaxValueWeiPerTx caps value per transaction (decimal wei string —
	// uint256 does not fit int64).
	MaxValueWeiPerTx string `json:"max_value_wei_per_tx,omitempty" yaml:"-"`
	// MaxValueWeiPerDay caps aggregate value per UTC day (decimal wei).
	MaxValueWeiPerDay string `json:"max_value_wei_per_day,omitempty" yaml:"-"`
	// ChainIDs restricts signing to these chains. Empty = any chain.
	ChainIDs []uint64 `json:"chain_ids,omitempty" yaml:"-"`
	// ApprovalTimeoutSeconds bounds pending approvals (0 → default 15m).
	ApprovalTimeoutSeconds int `json:"approval_timeout_seconds,omitempty" yaml:"-"`
	// VerifyStateProofs makes web3_send_status additionally fetch an
	// eth_getProof account proof for the send's `to` address at the
	// receipt block and verify it against that block's stateRoot — an
	// opt-in self-consistency check on the RPC's claimed state (not
	// canonicality without a light client). Default off.
	VerifyStateProofs bool `json:"verify_state_proofs,omitempty" yaml:"-"`
}

// GetApprovalTimeout returns the configured approval TTL or the default.
func (c *Web3SigningConfig) GetApprovalTimeout() time.Duration {
	if c.ApprovalTimeoutSeconds > 0 {
		return time.Duration(c.ApprovalTimeoutSeconds) * time.Second
	}
	return 15 * time.Minute
}

// GetMaxLogRange returns the configured log range cap or the default.
func (c *Web3ToolsConfig) GetMaxLogRange() uint64 {
	if c.MaxLogRange > 0 {
		return c.MaxLogRange
	}
	return 10000
}

// GetTimeout returns the configured per-call timeout or the default.
func (c *Web3ToolsConfig) GetTimeout() time.Duration {
	if c.TimeoutSeconds > 0 {
		return time.Duration(c.TimeoutSeconds) * time.Second
	}
	return 30 * time.Second
}

// IsZero lets yaml omitempty drop the `web3:` section from .security.yml
// when no API key is set — api_key is the only yaml-visible field.
func (c Web3ToolsConfig) IsZero() bool {
	return c.APIKey.String() == ""
}

// ModuleConfig holds per-module settings keyed by catalog module id.
// Non-secret fields live in Fields (config.json); secret fields live in
// Secrets and migrate to .security.yml via the SecureString pattern —
// Secrets has no json tag so it can never be written to config.json.
type ModuleConfig struct {
	Enabled bool                    `json:"enabled,omitempty" yaml:"-"`
	Fields  map[string]string       `json:"fields,omitempty"  yaml:"-"`
	Secrets map[string]SecureString `json:"-"                 yaml:"secrets,omitempty"`
}

// ModulesConfig maps companion-module ids to their settings. It follows the
// BrowserBackendsConfig overlay pattern: UnmarshalYAML merges secrets from
// .security.yml onto entries already loaded from config.json instead of
// replacing them, and MarshalYAML writes only modules that carry secrets.
type ModulesConfig map[string]ModuleConfig

// ModuleIndexConfig controls the optional curated remote module catalog.
// When enabled, pkg/modules fetches <url>/catalog.json + catalog.json.sig,
// verifies the Ed25519 signature against the baked-in release key, caches
// the verified catalog under <RHIZOME_HOME>/catalog-cache/, and merges it
// with the embedded catalog (embedded entries always win id collisions).
// Unsigned or badly-signed catalogs are refused outright.
type ModuleIndexConfig struct {
	Enabled bool   `json:"enabled,omitempty"`
	URL     string `json:"url,omitempty"` // HTTPS base URL serving catalog.json{,.sig}
	// Indexes federates additional signed catalogs (v0.20.0 Track 176).
	// When set it replaces the singular URL form — URL alone maps to a
	// single first-party index for backward compatibility. Each entry's
	// Pubkey is an inline base64 Ed25519 key; empty means the baked-in
	// release key (first-party only — third-party indexes must pin their
	// own key inline).
	Indexes []ModuleIndexEntry `json:"indexes,omitempty"`
}

// ModuleIndexEntry is one federated module catalog source.
type ModuleIndexEntry struct {
	Name   string `json:"name"`
	URL    string `json:"url"`    // HTTPS base URL serving catalog.json{,.sig}
	Pubkey string `json:"pubkey"` // base64 Ed25519; empty = baked-in release key
}

// EffectiveIndexes returns the configured index list: Indexes when set,
// else the singular URL as one unnamed (first-party) entry. Disabled
// config returns nil.
func (c ModuleIndexConfig) EffectiveIndexes() []ModuleIndexEntry {
	if !c.Enabled {
		return nil
	}
	if len(c.Indexes) > 0 {
		return c.Indexes
	}
	if strings.TrimSpace(c.URL) == "" {
		return nil
	}
	return []ModuleIndexEntry{{Name: "default", URL: c.URL}}
}

// UnmarshalYAML overlays secrets from .security.yml onto existing entries.
// Entries absent from config.json are ignored: a secret-only entry is
// unconfigurable and usually means the user removed the module.
func (m *ModulesConfig) UnmarshalYAML(value *yaml.Node) error {
	var incoming map[string]ModuleConfig
	if err := value.Decode(&incoming); err != nil {
		return err
	}
	if *m == nil {
		*m = ModulesConfig{}
	}
	for id, mc := range incoming {
		old, ok := (*m)[id]
		if !ok {
			continue
		}
		for k, v := range mc.Secrets {
			if v.String() == "" {
				continue
			}
			if old.Secrets == nil {
				old.Secrets = map[string]SecureString{}
			}
			old.Secrets[k] = v
		}
		(*m)[id] = old
	}
	return nil
}

// MarshalYAML writes only modules that carry a secret; everything else lives
// in config.json, so .security.yml stays a secrets-only overlay.
func (m ModulesConfig) MarshalYAML() (any, error) {
	out := make(map[string]ModuleConfig, len(m))
	for id, mc := range m {
		for _, s := range mc.Secrets {
			if s.String() != "" {
				out[id] = mc
				break
			}
		}
	}
	return out, nil
}

// IsZero lets yaml omitempty drop the `modules:` section from .security.yml
// when no module holds a secret.
func (m ModulesConfig) IsZero() bool {
	for _, mc := range m {
		for _, s := range mc.Secrets {
			if s.String() != "" {
				return false
			}
		}
	}
	return true
}

const (
	ReadFileModeBytes = "bytes"
	ReadFileModeLines = "lines"
)

func (c ReadFileToolConfig) EffectiveMode() string {
	switch strings.ToLower(strings.TrimSpace(c.Mode)) {
	case ReadFileModeLines:
		return ReadFileModeLines
	case "", ReadFileModeBytes:
		return ReadFileModeBytes
	default:
		return ReadFileModeBytes
	}
}

type ToolsConfig struct {
	AllowReadPaths  []string `json:"allow_read_paths"  yaml:"-" env:"RHIZOME_TOOLS_ALLOW_READ_PATHS"`
	AllowWritePaths []string `json:"allow_write_paths" yaml:"-" env:"RHIZOME_TOOLS_ALLOW_WRITE_PATHS"`
	// FilterSensitiveData controls whether to filter sensitive values (API keys,
	// tokens, secrets) from tool results before sending to the LLM.
	// Default: true (enabled)
	FilterSensitiveData bool `json:"filter_sensitive_data" yaml:"-" env:"RHIZOME_TOOLS_FILTER_SENSITIVE_DATA"`
	// FilterMinLength is the minimum content length required for filtering.
	// Content shorter than this will be returned unchanged for performance.
	// Default: 8
	FilterMinLength int                `json:"filter_min_length" yaml:"-"                 env:"RHIZOME_TOOLS_FILTER_MIN_LENGTH"`
	Web             WebToolsConfig     `json:"web"               yaml:"web,omitempty"`
	Browser         BrowserToolsConfig `json:"browser"           yaml:"browser,omitempty"`
	Cron            CronToolsConfig    `json:"cron"              yaml:"-"`
	Exec            ExecConfig         `json:"exec"              yaml:"-"`
	Skills          SkillsToolsConfig  `json:"skills"            yaml:"skills,omitempty"`
	Media           MediaToolsConfig   `json:"media"             yaml:"media,omitempty"`
	MediaCleanup    MediaCleanupConfig `json:"media_cleanup"     yaml:"-"`
	MCP             MCPConfig          `json:"mcp"               yaml:"mcp,omitempty"`
	// MCPServer gates `rhizome mcp serve` — Rhizome acting as an MCP
	// *server* over stdio, exposing allowlisted local tools to any MCP
	// client. Disabled and deny-all by default; agent-loop-dependent
	// tools (delegate, acp_run, swarm verbs) are absent from the serve
	// registry, so the allowlist can only ever name standalone tools.
	MCPServer       MCPServeConfig     `json:"mcp_server"       yaml:"-"`
	AppendFile      ToolConfig         `json:"append_file"      yaml:"-"              envPrefix:"RHIZOME_TOOLS_APPEND_FILE_"`
	EditFile        ToolConfig         `json:"edit_file"        yaml:"-"              envPrefix:"RHIZOME_TOOLS_EDIT_FILE_"`
	FindSkills      ToolConfig         `json:"find_skills"      yaml:"-"              envPrefix:"RHIZOME_TOOLS_FIND_SKILLS_"`
	I2C             ToolConfig         `json:"i2c"              yaml:"-"              envPrefix:"RHIZOME_TOOLS_I2C_"`
	InstallSkill    ToolConfig         `json:"install_skill"    yaml:"-"              envPrefix:"RHIZOME_TOOLS_INSTALL_SKILL_"`
	ListDir         ToolConfig         `json:"list_dir"         yaml:"-"              envPrefix:"RHIZOME_TOOLS_LIST_DIR_"`
	LoadImage       ToolConfig         `json:"load_image"       yaml:"-"              envPrefix:"RHIZOME_TOOLS_LOAD_IMAGE_"`
	LoadVideo       ToolConfig         `json:"load_video"       yaml:"-"              envPrefix:"RHIZOME_TOOLS_LOAD_VIDEO_"`
	Message         MessageToolsConfig `json:"message"          yaml:"-"`
	ReadFile        ReadFileToolConfig `json:"read_file"        yaml:"-"              envPrefix:"RHIZOME_TOOLS_READ_FILE_"`
	Serial          ToolConfig         `json:"serial"           yaml:"-"              envPrefix:"RHIZOME_TOOLS_SERIAL_"`
	SendFile        ToolConfig         `json:"send_file"        yaml:"-"              envPrefix:"RHIZOME_TOOLS_SEND_FILE_"`
	SendTTS         ToolConfig         `json:"send_tts"         yaml:"-"              envPrefix:"RHIZOME_TOOLS_SEND_TTS_"`
	Spawn           ToolConfig         `json:"spawn"            yaml:"-"              envPrefix:"RHIZOME_TOOLS_SPAWN_"`
	SpawnStatus     ToolConfig         `json:"spawn_status"     yaml:"-"              envPrefix:"RHIZOME_TOOLS_SPAWN_STATUS_"`
	SPI             ToolConfig         `json:"spi"              yaml:"-"              envPrefix:"RHIZOME_TOOLS_SPI_"`
	Subagent        ToolConfig         `json:"subagent"         yaml:"-"              envPrefix:"RHIZOME_TOOLS_SUBAGENT_"`
	TranscribeAudio ToolConfig         `json:"transcribe_audio" yaml:"-"              envPrefix:"RHIZOME_TOOLS_TRANSCRIBE_AUDIO_"`
	WebFetch        ToolConfig         `json:"web_fetch"        yaml:"-"              envPrefix:"RHIZOME_TOOLS_WEB_FETCH_"`
	Web3            Web3ToolsConfig    `json:"web3"             yaml:"web3,omitempty"`
	WriteFile       ToolConfig         `json:"write_file"       yaml:"-"              envPrefix:"RHIZOME_TOOLS_WRITE_FILE_"`
}

// IsFilterSensitiveDataEnabled returns true if sensitive data filtering is enabled
func (c *ToolsConfig) IsFilterSensitiveDataEnabled() bool {
	return c.FilterSensitiveData
}

// GetFilterMinLength returns the minimum content length for filtering (default: 8)
func (c *ToolsConfig) GetFilterMinLength() int {
	if c.FilterMinLength <= 0 {
		return 8
	}
	return c.FilterMinLength
}

// Media vision modes for tools.media.vision_mode.
const (
	// VisionModeAuto attaches user-sent images inline to the provider request
	// whenever the active model is vision-capable (or an image_model fallback
	// is configured); otherwise only tool-result images are inlined.
	VisionModeAuto = "auto"
	// VisionModeTool inlines only tool-result images; user images stay as
	// path tags and require the load_image tool.
	VisionModeTool = "tool"
	// VisionModeOff disables inline images entirely; all media becomes path
	// tags only.
	VisionModeOff = "off"
)

// MediaToolsConfig configures media attachment handling for agent turns.
type MediaToolsConfig struct {
	// VisionMode controls how image media reaches the provider:
	// "auto" (default), "tool", or "off".
	VisionMode string `json:"vision_mode,omitempty" yaml:"vision_mode,omitempty" env:"RHIZOME_TOOLS_MEDIA_VISION_MODE"`
	// MaxVideoFrames bounds the keyframes extracted by load_video.
	MaxVideoFrames int `json:"max_video_frames,omitempty" yaml:"max_video_frames,omitempty" env:"RHIZOME_TOOLS_MEDIA_MAX_VIDEO_FRAMES"`
	// FFmpegPath overrides the ffmpeg binary used for video frame
	// extraction; empty means "ffmpeg" resolved from PATH.
	FFmpegPath string `json:"ffmpeg_path,omitempty" yaml:"ffmpeg_path,omitempty" env:"RHIZOME_TOOLS_MEDIA_FFMPEG_PATH"`
}

// GetVisionMode returns the normalized media vision mode.
func (c *MediaToolsConfig) GetVisionMode() string {
	switch strings.ToLower(strings.TrimSpace(c.VisionMode)) {
	case VisionModeTool:
		return VisionModeTool
	case VisionModeOff:
		return VisionModeOff
	default:
		return VisionModeAuto
	}
}

// DefaultMaxVideoFrames is the default upper bound for load_video keyframes.
const DefaultMaxVideoFrames = 8

// GetMaxVideoFrames returns the configured cap or the default.
func (c *MediaToolsConfig) GetMaxVideoFrames() int {
	if c.MaxVideoFrames > 0 {
		return c.MaxVideoFrames
	}
	return DefaultMaxVideoFrames
}

type SearchCacheConfig struct {
	MaxSize    int `json:"max_size"    env:"RHIZOME_SKILLS_SEARCH_CACHE_MAX_SIZE"`
	TTLSeconds int `json:"ttl_seconds" env:"RHIZOME_SKILLS_SEARCH_CACHE_TTL_SECONDS"`
}

type SkillsRegistriesConfig []*SkillRegistryConfig

func (c *SkillsRegistriesConfig) Get(name string) (SkillRegistryConfig, bool) {
	if c == nil {
		return SkillRegistryConfig{}, false
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return SkillRegistryConfig{}, false
	}
	for _, registry := range *c {
		if registry == nil || registry.Name != name {
			continue
		}
		return *registry, true
	}
	return SkillRegistryConfig{}, false
}

func (c *SkillsRegistriesConfig) Set(name string, cfg SkillRegistryConfig) {
	if c == nil {
		return
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return
	}
	cfg.Name = name
	for i, registry := range *c {
		if registry == nil || registry.Name != name {
			continue
		}
		(*c)[i] = &cfg
		return
	}
	*c = append(*c, &cfg)
}

type SkillsGithubConfig struct {
	BaseURL string       `json:"base_url,omitempty" yaml:"-"               env:"RHIZOME_TOOLS_SKILLS_GITHUB_BASE_URL"`
	Token   SecureString `json:"token,omitzero"     yaml:"token,omitempty" env:"RHIZOME_TOOLS_SKILLS_GITHUB_TOKEN"`
	Proxy   string       `json:"proxy,omitempty"    yaml:"-"               env:"RHIZOME_TOOLS_SKILLS_GITHUB_PROXY"`
}

type SkillRegistryConfig struct {
	Name      string         `json:"name,omitempty"      yaml:"-"                    env:"-"`
	Enabled   bool           `json:"enabled"             yaml:"-"                    env:"-"`
	BaseURL   string         `json:"base_url"            yaml:"-"                    env:"-"`
	AuthToken SecureString   `json:"auth_token,omitzero" yaml:"auth_token,omitempty" env:"-"`
	Param     map[string]any `json:"-"                   yaml:"-"                    env:"-"`
}

const (
	envSkillsClawHubEnabled         = "RHIZOME_SKILLS_REGISTRIES_CLAWHUB_ENABLED"
	envSkillsClawHubBaseURL         = "RHIZOME_SKILLS_REGISTRIES_CLAWHUB_BASE_URL"
	envSkillsClawHubAuthToken       = "RHIZOME_SKILLS_REGISTRIES_CLAWHUB_AUTH_TOKEN"
	envSkillsClawHubSearchPath      = "RHIZOME_SKILLS_REGISTRIES_CLAWHUB_SEARCH_PATH"
	envSkillsClawHubSkillsPath      = "RHIZOME_SKILLS_REGISTRIES_CLAWHUB_SKILLS_PATH"
	envSkillsClawHubDownloadPath    = "RHIZOME_SKILLS_REGISTRIES_CLAWHUB_DOWNLOAD_PATH"
	envSkillsClawHubTimeout         = "RHIZOME_SKILLS_REGISTRIES_CLAWHUB_TIMEOUT"
	envSkillsClawHubMaxZipSize      = "RHIZOME_SKILLS_REGISTRIES_CLAWHUB_MAX_ZIP_SIZE"
	envSkillsClawHubMaxResponseSize = "RHIZOME_SKILLS_REGISTRIES_CLAWHUB_MAX_RESPONSE_SIZE"
	envSkillsGitHubEnabled          = "RHIZOME_SKILLS_REGISTRIES_GITHUB_ENABLED"
	envSkillsGitHubBaseURL          = "RHIZOME_SKILLS_REGISTRIES_GITHUB_BASE_URL"
	envSkillsGitHubAuthToken        = "RHIZOME_SKILLS_REGISTRIES_GITHUB_AUTH_TOKEN"
	envSkillsGitHubProxy            = "RHIZOME_SKILLS_REGISTRIES_GITHUB_PROXY"
)

func (c *SkillRegistryConfig) DecodeParam(target any) error {
	if c == nil {
		return nil
	}
	if len(c.Param) == 0 {
		return nil
	}
	data, err := json.Marshal(c.Param)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, target)
}

// MCPServerConfig defines configuration for a single MCP server
type MCPServerConfig struct {
	// Enabled indicates whether this MCP server is active
	Enabled bool `json:"enabled"`
	// Deferred controls whether this server's tools are registered as hidden (deferred/discovery mode).
	// When nil, the global Discovery.Enabled setting applies.
	// When explicitly set to true or false, it overrides the global setting for this server only.
	Deferred *bool `json:"deferred,omitempty"`
	// Command is the executable to run (e.g., "npx", "python", "/path/to/server")
	Command string `json:"command"`
	// Args are the arguments to pass to the command
	Args []string `json:"args,omitempty"`
	// Env are environment variables to set for the server process (stdio only)
	Env map[string]string `json:"env,omitempty"`
	// EnvFile is the path to a file containing environment variables (stdio only)
	EnvFile string `json:"env_file,omitempty"`
	// Type is "stdio", "sse", "http", or "streamable-http".
	// "http" and "streamable-http" both select streamable HTTP request-response
	// mode, while "sse" keeps the standalone SSE listener enabled for
	// server-initiated notifications. Defaults: stdio if command is set, sse if
	// url is set.
	Type string `json:"type,omitempty"`
	// URL is used for SSE/HTTP transport
	URL string `json:"url,omitempty"`
	// Headers are HTTP headers to send with requests (sse/http only)
	Headers map[string]string `json:"headers,omitempty"`
	// EnvSecrets maps env var names to secret references resolved at spawn
	// time — "module:<module-id>:<field-key>" reads the module's stored
	// secret (v0.20.0 Track 175 generated servers). Values never persist
	// in config.json; an unresolvable reference fails the spawn.
	EnvSecrets map[string]string `json:"env_secrets,omitempty"`
	// EnvOnly restricts the child process to the declared env (plus a minimal
	// system base) instead of inheriting the daemon's full environment. Used
	// for ACP session-declared servers; operator-configured servers keep the
	// inherited environment.
	EnvOnly bool `json:"env_only,omitempty"`
	// GeneratedBy marks entries materialized from a module's
	// provides.mcp_server declaration (v0.20.0 Track 175). The owning
	// module refreshes the entry on enable/reconcile and removes it on
	// disable/uninstall; hand-edited entries never carry this marker.
	GeneratedBy string `json:"generated_by,omitempty"`
}

// MCPServeConfig configures `rhizome mcp serve` (Rhizome as MCP server).
// Allow names registry tools exposed to clients; an empty list exposes
// nothing even when Enabled — allow-all is intentionally not expressible.
type MCPServeConfig struct {
	Enabled bool     `json:"enabled"`
	Allow   []string `json:"allow,omitempty"`
}

// MCPConfig defines configuration for all MCP servers
type MCPConfig struct {
	ToolConfig `                    envPrefix:"RHIZOME_TOOLS_MCP_" yaml:"-"`
	Discovery  ToolDiscoveryConfig `                               yaml:"-" json:"discovery"`
	// MaxInlineTextChars controls how much MCP text stays inline before it is saved as an artifact.
	MaxInlineTextChars int `json:"max_inline_text_chars,omitempty" env:"RHIZOME_TOOLS_MCP_MAX_INLINE_TEXT_CHARS" yaml:"-"`
	// Servers is a map of server name to server configuration
	Servers map[string]MCPServerConfig `json:"servers,omitempty" yaml:"-"`
	// Presets configures first-class hosted presets (currently "context7").
	// Preset entries expand into effective servers via EffectiveServers; an
	// explicit servers entry of the same name always wins. api_key persists
	// via config.security.yml.
	Presets map[string]MCPPresetConfig `json:"presets,omitempty" yaml:"presets,omitempty"`
}

const DefaultMCPMaxInlineTextChars = 16 * 1024

func (c *MCPConfig) GetMaxInlineTextChars() int {
	if c.MaxInlineTextChars > 0 {
		return c.MaxInlineTextChars
	}
	return DefaultMCPMaxInlineTextChars
}

func LoadConfig(path string) (*Config, error) {
	updateResolver(filepath.Dir(path))

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			logger.WarnF(
				"config file not found, using default config",
				map[string]any{"path": path},
			)
			return DefaultConfig(), nil
		}
		return nil, err
	}

	// First, try to detect config version by reading the version field
	var versionInfo struct {
		Version int `json:"version"`
	}
	if e := json.Unmarshal(data, &versionInfo); e != nil {
		e = wrapJSONError(data, e, "config.json")
		logger.ErrorCF("config", formatDiagnosticLogMessage("Malformed config file", e), map[string]any{"path": path})
		return nil, e
	}
	if len(data) <= 10 {
		logger.Warn(fmt.Sprintf("content is [%s]", string(data)))
		return DefaultConfig(), nil
	}

	// Load config based on detected version
	var cfg *Config
	switch versionInfo.Version {
	case 0:
		logger.InfoF(
			"config migrate start",
			map[string]any{"from": versionInfo.Version, "to": CurrentVersion},
		)
		if err = validateLegacyConfigDiagnostics(data); err != nil {
			logger.ErrorCF(
				"config",
				formatDiagnosticLogMessage("Failed to load config", err),
				map[string]any{"path": path},
			)
			return nil, err
		}

		var m map[string]any
		m, err = loadConfigMap(path)
		if err != nil {
			logger.ErrorCF(
				"config",
				formatDiagnosticLogMessage("Failed to load config", err),
				map[string]any{"path": path},
			)
			return nil, err
		}

		migrateErr := migrateV0ToV1(m)
		if migrateErr != nil {
			return nil, fmt.Errorf("V0→V1 migration failed: %w", migrateErr)
		}
		migrateErr = migrateV1ToV2(m)
		if migrateErr != nil {
			return nil, fmt.Errorf("V1→V2 migration failed: %w", migrateErr)
		}
		migrateErr = migrateV2ToV3(m)
		if migrateErr != nil {
			return nil, fmt.Errorf("V2→V3 migration failed: %w", migrateErr)
		}

		var migrated []byte
		migrated, err = json.Marshal(m)
		if err != nil {
			return nil, err
		}

		cfg, err = loadConfig(migrated)
		if err != nil {
			return nil, err
		}

		err = MakeBackup(path)
		if err != nil {
			return nil, err
		}

		defer func(cfg *Config) {
			_ = SaveConfig(path, cfg)
		}(cfg)
	case 1:
		// V1→V3 migration: rename channels→channel_list, infer Enabled, migrate channel configs
		logger.InfoF(
			"config migrate start",
			map[string]any{"from": versionInfo.Version, "to": CurrentVersion},
		)
		if err = validateLegacyConfigDiagnostics(data); err != nil {
			logger.ErrorCF(
				"config",
				formatDiagnosticLogMessage("Failed to load config", err),
				map[string]any{"path": path},
			)
			return nil, err
		}

		var m map[string]any
		m, err = loadConfigMap(path)
		if err != nil {
			logger.ErrorCF(
				"config",
				formatDiagnosticLogMessage("Failed to load config", err),
				map[string]any{"path": path},
			)
			return nil, err
		}

		migrateErr := migrateV1ToV2(m)
		if migrateErr != nil {
			return nil, fmt.Errorf("V1→V2 migration failed: %w", migrateErr)
		}
		migrateErr = migrateV2ToV3(m)
		if migrateErr != nil {
			return nil, fmt.Errorf("V2→V3 migration failed: %w", migrateErr)
		}

		var migrated []byte
		migrated, err = json.Marshal(m)
		if err != nil {
			return nil, err
		}

		cfg, err = loadConfig(migrated)
		if err != nil {
			return nil, err
		}

		err = MakeBackup(path)
		if err != nil {
			return nil, err
		}

		defer func(cfg *Config) {
			_ = SaveConfig(path, cfg)
		}(cfg)
		logger.InfoF(
			"config migrate success",
			map[string]any{"from": versionInfo.Version, "to": CurrentVersion},
		)
	case 2:
		// V2→V3 migration: rename channels→channel_list, convert flat→nested
		logger.InfoF(
			"config migrate start",
			map[string]any{"from": versionInfo.Version, "to": CurrentVersion},
		)
		if err = validateLegacyConfigDiagnostics(data); err != nil {
			logger.ErrorCF(
				"config",
				formatDiagnosticLogMessage("Failed to load config", err),
				map[string]any{"path": path},
			)
			return nil, err
		}
		var m map[string]any
		m, err = loadConfigMap(path)
		if err != nil {
			logger.ErrorCF(
				"config",
				formatDiagnosticLogMessage("Failed to load config", err),
				map[string]any{"path": path},
			)
			return nil, err
		}
		migrateErr := migrateV2ToV3(m)
		if migrateErr != nil {
			return nil, fmt.Errorf("V2→V3 migration failed: %w", migrateErr)
		}

		var migrated []byte
		migrated, err = json.Marshal(m)
		if err != nil {
			return nil, err
		}

		cfg, err = loadConfig(migrated)
		if err != nil {
			return nil, err
		}

		err = MakeBackup(path)
		if err != nil {
			return nil, err
		}

		defer func(cfg *Config) {
			_ = SaveConfig(path, cfg)
		}(cfg)
		logger.InfoF(
			"config migrate success",
			map[string]any{"from": versionInfo.Version, "to": CurrentVersion},
		)
	case CurrentVersion:
		// Current version
		cfg, err = loadConfig(data)
		if err != nil {
			logger.ErrorCF(
				"config",
				formatDiagnosticLogMessage("Failed to load config", err),
				map[string]any{"path": path},
			)
			return nil, err
		}
		// Load security configuration
		secPath := securityPath(path)
		err = loadSecurityConfig(cfg, secPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("failed to load security config: %w", err)
		}

	default:
		return nil, fmt.Errorf("unsupported config version: %d", versionInfo.Version)
	}

	applyLegacyBindingsMigration(data, cfg)

	gatewayHostBeforeEnv := cfg.Gateway.Host

	if err = env.Parse(cfg); err != nil {
		return nil, err
	}
	applySkillsRegistryEnvCompat(cfg)

	if err = InitChannelList(cfg.Channels); err != nil {
		return nil, err
	}
	if err = cfg.ValidateTurnProfile(); err != nil {
		return nil, err
	}
	cfg.Gateway.Host, err = resolveGatewayHostFromEnv(gatewayHostBeforeEnv)
	if err != nil {
		return nil, fmt.Errorf("invalid gateway host: %w", err)
	}

	// Expand multi-key configs into separate entries for key-level failover
	cfg.ModelList = expandMultiKeyModels(cfg.ModelList)

	// Validate model_list for uniqueness and required fields
	if err = cfg.ValidateModelList(); err != nil {
		return nil, err
	}

	// Validate mesh/DHT configuration
	if err = cfg.Mesh.Validate(); err != nil {
		return nil, err
	}

	// Validate ACP runtime/container configuration
	if err = cfg.ACP.Validate(); err != nil {
		return nil, err
	}

	// Ensure Workspace has a default if not set
	if cfg.Agents.Defaults.Workspace == "" {
		homePath := GetHome()
		cfg.Agents.Defaults.Workspace = filepath.Join(homePath, pkg.WorkspaceName)
	}

	cfg.Session.ApplyDmScope()
	cfg.Session.DeriveDmScope()

	return cfg, nil
}

func applySkillsRegistryEnvCompat(cfg *Config) {
	if cfg == nil {
		return
	}

	registryCfg, foundClawHub := cfg.Tools.Skills.Registries.Get("clawhub")
	if !foundClawHub {
		registryCfg = SkillRegistryConfig{
			Name:  "clawhub",
			Param: map[string]any{},
		}
	}
	if registryCfg.Param == nil {
		registryCfg.Param = map[string]any{}
	}

	if raw, envSet := os.LookupEnv(envSkillsClawHubEnabled); envSet {
		if value, err := strconv.ParseBool(strings.TrimSpace(raw)); err == nil {
			registryCfg.Enabled = value
		}
	}
	if value, envSet := os.LookupEnv(envSkillsClawHubBaseURL); envSet {
		registryCfg.BaseURL = value
	}
	if value, envSet := os.LookupEnv(envSkillsClawHubAuthToken); envSet {
		registryCfg.AuthToken = *NewSecureString(value)
	}
	if value, envSet := os.LookupEnv(envSkillsClawHubSearchPath); envSet {
		registryCfg.Param["search_path"] = value
	}
	if value, envSet := os.LookupEnv(envSkillsClawHubSkillsPath); envSet {
		registryCfg.Param["skills_path"] = value
	}
	if value, envSet := os.LookupEnv(envSkillsClawHubDownloadPath); envSet {
		registryCfg.Param["download_path"] = value
	}
	if raw, envSet := os.LookupEnv(envSkillsClawHubTimeout); envSet {
		if value, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil {
			registryCfg.Param["timeout"] = value
		}
	}
	if raw, envSet := os.LookupEnv(envSkillsClawHubMaxZipSize); envSet {
		if value, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil {
			registryCfg.Param["max_zip_size"] = value
		}
	}
	if raw, envSet := os.LookupEnv(envSkillsClawHubMaxResponseSize); envSet {
		if value, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil {
			registryCfg.Param["max_response_size"] = value
		}
	}

	cfg.Tools.Skills.Registries.Set("clawhub", registryCfg)

	githubCfg, foundGitHub := cfg.Tools.Skills.Registries.Get("github")
	if !foundGitHub {
		githubCfg = SkillRegistryConfig{
			Name:  "github",
			Param: map[string]any{},
		}
	}
	if githubCfg.Param == nil {
		githubCfg.Param = map[string]any{}
	}

	if raw, envSet := os.LookupEnv(envSkillsGitHubEnabled); envSet {
		if value, err := strconv.ParseBool(strings.TrimSpace(raw)); err == nil {
			githubCfg.Enabled = value
		}
	}
	if value, envSet := os.LookupEnv(envSkillsGitHubBaseURL); envSet {
		githubCfg.BaseURL = value
	}
	if value, envSet := os.LookupEnv(envSkillsGitHubAuthToken); envSet {
		githubCfg.AuthToken = *NewSecureString(value)
	}
	if value, envSet := os.LookupEnv(envSkillsGitHubProxy); envSet {
		githubCfg.Param["proxy"] = value
	}

	cfg.Tools.Skills.Registries.Set("github", githubCfg)
}

func MakeBackup(path string) error {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil
	}
	dateSuffix := time.Now().Format(".20060102.bak")
	// Backup config file
	bakPath := path + dateSuffix
	if err := fileutil.CopyFile(path, bakPath, 0o600); err != nil {
		logger.ErrorF("failed to create config backup", map[string]any{"error": err})
		return fmt.Errorf("failed to create config backup: %w", err)
	}
	// Backup security config file
	secPath := securityPath(path)
	if _, err := os.Stat(secPath); err == nil {
		secBakPath := secPath + dateSuffix
		if secErr := fileutil.CopyFile(secPath, secBakPath, 0o600); secErr != nil {
			logger.ErrorF("failed to create security backup", map[string]any{"error": secErr})
			return fmt.Errorf("failed to create security backup: %w", secErr)
		}
	}
	return nil
}

func toNameIndex(list []*ModelConfig) []string {
	nameList := make([]string, 0, len(list))
	countMap := make(map[string]int)
	for _, model := range list {
		name := model.ModelName
		index := countMap[name]
		nameList = append(nameList, fmt.Sprintf("%s:%d", name, index))
		countMap[name]++
	}
	return nameList
}

func SaveConfig(path string, cfg *Config) error {
	if cfg.Version < CurrentVersion {
		cfg.Version = CurrentVersion
	}
	// Collapse multi-key expansions (created at load time by
	// expandMultiKeyModels) back into their primary entries before
	// serializing — persisting the expanded form would drop every api_key
	// after the first and leave dangling "__key_i" fallback references.
	collapsedModels := collapseMultiKeyModels(cfg.ModelList)
	// Temporarily replace ModelList with collapsed version for serialization
	originalModelList := cfg.ModelList
	defer func() {
		// Restore original ModelList after serialization
		cfg.ModelList = originalModelList
	}()
	cfg.ModelList = collapsedModels

	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	// A2 fencing gate (docs/design/lease-resume.md): config writes are a
	// fenced scope. No-op unless the daemon installed a lease gate.
	if _, err := leasegate.Check(
		lease.ScopeConfig, "config_save",
		append([]byte(path+"\x00"), data...),
	); err != nil {
		return err
	}

	if err := saveSecurityConfig(securityPath(path), cfg); err != nil {
		logger.ErrorCF("config", "cannot save .security.yml", map[string]any{"error": err})
		return err
	}

	return fileutil.WriteFileAtomic(path, data, 0o600)
}

func (c *Config) WorkspacePath() string {
	return expandHome(c.Agents.Defaults.Workspace)
}

func expandHome(path string) string {
	if path == "" {
		return path
	}
	if path[0] == '~' {
		home, _ := os.UserHomeDir()
		if len(path) > 1 && path[1] == '/' {
			return home + path[1:]
		}
		return home
	}
	return path
}

// GetModelConfig returns the ModelConfig for the given model name.
// If multiple configs exist with the same model_name, it uses round-robin
// selection for load balancing. Returns an error if the model is not found.
func (c *Config) GetModelConfig(modelName string) (*ModelConfig, error) {
	matches := c.findMatches(modelName)
	if len(matches) == 0 {
		return nil, fmt.Errorf("model %q not found in model_list or providers", modelName)
	}
	if len(matches) == 1 {
		return matches[0], nil
	}

	// Multiple configs - use round-robin for load balancing
	idx := (rrCounter.Add(1) - 1) % uint64(len(matches))
	return matches[idx], nil
}

// findMatches finds all ModelConfig entries with the given model_name.
func (c *Config) findMatches(modelName string) []*ModelConfig {
	var matches []*ModelConfig
	for i := range c.ModelList {
		if c.ModelList[i].ModelName == modelName {
			matches = append(matches, c.ModelList[i])
		}
	}
	return matches
}

// ValidateModelList validates all ModelConfig entries in the model_list.
// It checks that each model config is valid.
// Note: Multiple entries with the same model_name are allowed for load balancing.
func (c *Config) ValidateModelList() error {
	for i := range c.ModelList {
		if err := c.ModelList[i].Validate(); err != nil {
			return fmt.Errorf("model_list[%d]: %w", i, err)
		}
	}
	return nil
}

func (c *Config) SecurityCopyFrom(path string) error {
	return loadSecurityConfig(c, securityPath(path))
}

// ResetToDefaults backs up the current config, creates a default config,
// preserves security credentials from the existing config, and saves it.
func ResetToDefaults(configPath string) error {
	if err := MakeBackup(configPath); err != nil {
		return fmt.Errorf("backup before reset: %w", err)
	}
	cfg := DefaultConfig()
	cfg.Session.ApplyDmScope()
	cfg.Session.DeriveDmScope()
	if err := cfg.SecurityCopyFrom(configPath); err != nil {
		logger.WarnF("could not preserve security config", map[string]any{"error": err})
	}
	return SaveConfig(configPath, cfg)
}

func expandMultiKeyModels(models []*ModelConfig) []*ModelConfig {
	var expanded []*ModelConfig

	for _, m := range models {
		keys := m.APIKeys.Values()

		// Single key or no keys: keep as-is
		if len(keys) <= 1 {
			expanded = append(expanded, m)
			continue
		}

		// Multiple keys: expand
		originalName := m.ModelName

		// Create entries for additional keys (key_1, key_2, ...)
		var fallbackNames []string
		for i := 1; i < len(keys); i++ {
			suffix := fmt.Sprintf("__key_%d", i)
			expandedName := originalName + suffix

			// Create a copy for the additional key
			additionalEntry := &ModelConfig{
				ModelName:           expandedName,
				Provider:            m.Provider,
				Model:               m.Model,
				APIBase:             m.APIBase,
				APIKeys:             SimpleSecureStrings(keys[i]),
				Proxy:               m.Proxy,
				AuthMethod:          m.AuthMethod,
				ConnectMode:         m.ConnectMode,
				Workspace:           m.Workspace,
				RPM:                 m.RPM,
				MaxTokensField:      m.MaxTokensField,
				RequestTimeout:      m.RequestTimeout,
				ThinkingLevel:       m.ThinkingLevel,
				ToolSchemaTransform: m.ToolSchemaTransform,
				Streaming:           m.Streaming,
				ExtraBody:           m.ExtraBody,
				CustomHeaders:       m.CustomHeaders,
				UserAgent:           m.UserAgent,
				isVirtual:           true,
			}
			expanded = append(expanded, additionalEntry)
			fallbackNames = append(fallbackNames, expandedName)
		}

		// Create the primary entry with first key and fallbacks
		primaryEntry := &ModelConfig{
			ModelName:           originalName,
			Provider:            m.Provider,
			Model:               m.Model,
			APIBase:             m.APIBase,
			Proxy:               m.Proxy,
			AuthMethod:          m.AuthMethod,
			ConnectMode:         m.ConnectMode,
			Workspace:           m.Workspace,
			RPM:                 m.RPM,
			MaxTokensField:      m.MaxTokensField,
			RequestTimeout:      m.RequestTimeout,
			ThinkingLevel:       m.ThinkingLevel,
			ToolSchemaTransform: m.ToolSchemaTransform,
			Streaming:           m.Streaming,
			ExtraBody:           m.ExtraBody,
			CustomHeaders:       m.CustomHeaders,
			UserAgent:           m.UserAgent,
			APIKeys:             SimpleSecureStrings(keys[0]),
		}

		// Prepend new fallbacks to existing ones
		if len(fallbackNames) > 0 {
			primaryEntry.Fallbacks = append(fallbackNames, m.Fallbacks...)
		} else if len(m.Fallbacks) > 0 {
			primaryEntry.Fallbacks = m.Fallbacks
		}

		expanded = append(expanded, primaryEntry)
	}

	return expanded
}

// multiKeyBaseName returns the primary model name for an expanded
// "<name>__key_<i>" entry, or false when the name has no such suffix.
func multiKeyBaseName(name string) (string, bool) {
	idx := strings.LastIndex(name, "__key_")
	if idx <= 0 {
		return "", false
	}
	suffix := name[idx+len("__key_"):]
	if suffix == "" {
		return "", false
	}
	for _, r := range suffix {
		if r < '0' || r > '9' {
			return "", false
		}
	}
	return name[:idx], true
}

// collapseMultiKeyModels is the inverse of expandMultiKeyModels: virtual
// per-key entries are folded back into their primary so a LoadConfig→
// SaveConfig round trip preserves every api_key and never persists dangling
// "<name>__key_i" fallback references. The primary entries are copied rather
// than mutated so the in-memory expansion stays intact. Virtual entries whose
// primary no longer exists are demoted to regular entries so no credential
// is silently dropped.
func collapseMultiKeyModels(models []*ModelConfig) []*ModelConfig {
	primaries := make(map[string]bool, len(models))
	virtuals := make(map[string][]*ModelConfig)
	for _, m := range models {
		if m == nil {
			continue
		}
		if !m.isVirtual {
			primaries[m.ModelName] = true
			continue
		}
		base, ok := multiKeyBaseName(m.ModelName)
		if !ok {
			continue
		}
		virtuals[base] = append(virtuals[base], m)
	}

	out := make([]*ModelConfig, 0, len(models))
	for _, m := range models {
		if m == nil {
			continue
		}
		if m.isVirtual {
			base, _ := multiKeyBaseName(m.ModelName)
			if primaries[base] {
				// Folded into the primary below.
				continue
			}
			// Orphaned virtual entry — keep it as a real model so its key
			// isn't dropped.
			m.isVirtual = false
			out = append(out, m)
			continue
		}
		vs := virtuals[m.ModelName]
		if len(vs) == 0 {
			out = append(out, m)
			continue
		}
		collapsed := *m
		collapsed.APIKeys = mergeAPIKeyEntries(m.APIKeys, vs)
		collapsed.Fallbacks = stripVirtualFallbacks(m.Fallbacks, vs)
		out = append(out, &collapsed)
	}
	return out
}

// mergeAPIKeyEntries concatenates the primary's APIKeys with each virtual
// entry's single key, deduplicating by resolved value while preserving each
// SecureString's raw form (enc://, enc2://, file://, or plaintext).
func mergeAPIKeyEntries(primary SecureStrings, virtuals []*ModelConfig) SecureStrings {
	merged := make(SecureStrings, 0, len(primary)+len(virtuals))
	seen := make(map[string]struct{}, len(primary)+len(virtuals))
	appendKey := func(ss *SecureString) {
		if ss == nil {
			return
		}
		v := ss.String()
		if _, ok := seen[v]; ok {
			return
		}
		seen[v] = struct{}{}
		merged = append(merged, ss)
	}
	for _, ss := range primary {
		appendKey(ss)
	}
	for _, vm := range virtuals {
		for _, ss := range vm.APIKeys {
			appendKey(ss)
		}
	}
	return merged
}

// stripVirtualFallbacks removes "<name>__key_i" references introduced by
// expandMultiKeyModels while keeping the user's own fallbacks.
func stripVirtualFallbacks(fallbacks []string, virtuals []*ModelConfig) []string {
	names := make(map[string]struct{}, len(virtuals))
	for _, v := range virtuals {
		names[v.ModelName] = struct{}{}
	}
	var out []string
	for _, f := range fallbacks {
		if _, ok := names[f]; !ok {
			out = append(out, f)
		}
	}
	return out
}

func (t *ToolsConfig) IsToolEnabled(name string) bool {
	switch name {
	case "web":
		return t.Web.Enabled
	case "cron":
		return t.Cron.Enabled
	case "exec":
		return t.Exec.Enabled
	case "skills":
		return t.Skills.Enabled
	case "media_cleanup":
		return t.MediaCleanup.Enabled
	case "append_file":
		return t.AppendFile.Enabled
	case "edit_file":
		return t.EditFile.Enabled
	case "find_skills":
		return t.FindSkills.Enabled
	case "i2c":
		return t.I2C.Enabled
	case "install_skill":
		return t.InstallSkill.Enabled
	case "list_dir":
		return t.ListDir.Enabled
	case "load_image":
		return t.LoadImage.Enabled
	case "load_video":
		return t.LoadVideo.Enabled
	case "transcribe_audio":
		return t.TranscribeAudio.Enabled
	case "message":
		return t.Message.Enabled
	case "read_file":
		return t.ReadFile.Enabled
	case "serial":
		return t.Serial.Enabled
	case "spawn":
		return t.Spawn.Enabled
	case "spawn_status":
		return t.SpawnStatus.Enabled
	case "spi":
		return t.SPI.Enabled
	case "subagent":
		return t.Subagent.Enabled
	case "web_fetch":
		return t.WebFetch.Enabled
	case "browser", "browser_open", "browser_snapshot", "browser_click",
		"browser_fill", "browser_screenshot", "browser_eval",
		"browser_wait", "browser_close":
		return t.Browser.Enabled
	case "send_file":
		return t.SendFile.Enabled
	case "send_tts":
		return t.SendTTS.Enabled
	case "write_file":
		return t.WriteFile.Enabled
	case "mcp":
		return t.MCP.Enabled
	case "web3", "web3_chain", "web3_balance", "web3_call", "web3_block",
		"web3_transaction", "web3_logs", "web3_rpc",
		"web3_wallet", "web3_pending", "web3_send_status",
		"web3_contract_call", "web3_erc20", "web3_erc721", "web3_ens",
		"web3_watch":
		return t.Web3.Enabled
	case "web3_signing", "web3_send", "web3_sign", "web3_approve",
		"web3_contract_send":
		return t.Web3.Enabled && t.Web3.Signing.Enabled
	default:
		return true
	}
}
