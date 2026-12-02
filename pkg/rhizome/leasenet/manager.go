package leasenet

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/stpinkie/rhizome/pkg/rhizome/lease"
	"github.com/stpinkie/rhizome/pkg/rhizome/stream"
)

// ManagerConfig configures a lease directory + replication engine.
type ManagerConfig struct {
	PeerID    string // this node's peer ID — lease record Holder and chain Signer
	Dir       string // lease state dir (<RHIZOME_HOME>/lease)
	LeasePriv ed25519.PrivateKey
	LeasePub  ed25519.PublicKey

	Scopes        []string // default lease.Scopes()
	ChainMaxBytes int64    // default 10 MiB
	ChainKeep     int      // default 3

	TTL       time.Duration // record validity; default 10s
	Heartbeat time.Duration // renew cadence; default 3s

	// Now is a test hook; defaults to time.Now.
	Now func() time.Time
}

// ForwardHandler executes a proxied write on the lease-holder (wired in
// step 5). Returning an error rejects the forward.
type ForwardHandler func(ctx context.Context, from peer.ID, scope, op string, payload json.RawMessage) (json.RawMessage, error)

// Manager owns the node's lease directory: persisted records, chain
// stores, the peer→lease-pubkey map, gossip subscriptions, and the
// acquire/renew/release replication policy.
type Manager struct {
	cfg ManagerConfig

	mu          sync.Mutex
	transport   *Transport
	records     map[string]*lease.LeaseRecord
	stores      map[string]*lease.Store
	storeDir    string
	keys        map[string]string // peerID -> hex lease pubkey
	subs        map[peer.ID]*sub
	outbound    map[peer.ID]context.CancelFunc
	contacts    map[peer.ID]time.Time
	everPeers   bool
	lastContact time.Time
	clock       *lease.Clock

	forwardHandler   ForwardHandler // deprecated: superseded by forwardExecutors
	forwardExecutors map[string]ForwardExecutor
}

// NewManager loads persisted lease state and returns a Manager. Call
// AttachTransport before Start for networked operation; the Manager is
// fully usable offline (records/chains still persist and verify).
func NewManager(cfg ManagerConfig) (*Manager, error) {
	if cfg.PeerID == "" {
		return nil, errors.New("leasenet: PeerID required")
	}
	if cfg.Dir == "" {
		return nil, errors.New("leasenet: Dir required")
	}
	if cfg.LeasePriv == nil || cfg.LeasePub == nil {
		return nil, errors.New("leasenet: lease keypair required")
	}
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = lease.Scopes()
	}
	if cfg.TTL <= 0 {
		cfg.TTL = 10 * time.Second
	}
	if cfg.Heartbeat <= 0 {
		cfg.Heartbeat = 3 * time.Second
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	m := &Manager{
		cfg:              cfg,
		records:          make(map[string]*lease.LeaseRecord),
		stores:           make(map[string]*lease.Store),
		storeDir:         cfg.Dir + "/logs",
		keys:             map[string]string{cfg.PeerID: hex.EncodeToString(cfg.LeasePub)},
		subs:             make(map[peer.ID]*sub),
		outbound:         make(map[peer.ID]context.CancelFunc),
		contacts:         make(map[peer.ID]time.Time),
		lastContact:      cfg.Now(),
		forwardExecutors: make(map[string]ForwardExecutor),
	}

	clock, err := lease.NewClock(cfg.PeerID, cfg.Dir+"/hlc.json")
	if err != nil {
		return nil, err
	}
	m.clock = clock

	for _, scope := range cfg.Scopes {
		rec, err := lease.LoadRecord(cfg.Dir, scope)
		if err != nil {
			return nil, err
		}
		if rec != nil {
			m.records[scope] = rec
		}
	}
	return m, nil
}

// AttachTransport wires the network transport (called by NewTransport).
func (m *Manager) AttachTransport(t *Transport) { m.transport = t }

// SetForwardHandler installs the step-5 write proxy target.
func (m *Manager) SetForwardHandler(h ForwardHandler) { m.forwardHandler = h }

// Record returns the effective persisted record for scope (nil = unheld).
func (m *Manager) Record(scope string) *lease.LeaseRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.records[scope]
}

// Holds reports whether this node is the valid, unexpired holder of scope.
func (m *Manager) Holds(scope string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.records[scope]
	return rec != nil && rec.Holder == m.cfg.PeerID && rec.ValidAt(m.cfg.Now().Unix())
}

// Fenced reports self-fencing state (design §3): we hold the scope but
// have lost contact with every known peer for longer than TTL/2 — a
// partitioned holder must stop writing and signing on its own. A node
// that has never seen a peer is not fenced (solo mode is legitimate).
func (m *Manager) Fenced(scope string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.records[scope]
	if rec == nil || rec.Holder != m.cfg.PeerID || rec.Released {
		return false
	}
	if !m.everPeers {
		return false
	}
	return m.cfg.Now().Sub(m.lastContact) > m.cfg.TTL/2
}

func (m *Manager) now() time.Time { return m.cfg.Now() }

func (m *Manager) pubHex() string { return hex.EncodeToString(m.cfg.LeasePub) }

// pubFor resolves a peer ID to its lease public key: own ID → own key,
// otherwise the gossip-learned directory.
func (m *Manager) pubFor(id string) (ed25519.PublicKey, bool) {
	if id == m.cfg.PeerID {
		return m.cfg.LeasePub, true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	h, ok := m.keys[id]
	if !ok {
		return nil, false
	}
	pub, err := hex.DecodeString(h)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return nil, false
	}
	return ed25519.PublicKey(pub), true
}

// learnKeys records the sender's asserted lease pubkey and merges its
// known peer→pub map. Assertions ride authenticated libp2p streams, so a
// peer can only poison its own entry — honest-peer v1 posture.
func (m *Manager) learnKeys(from peer.ID, pub string, keys map[string]string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if pub != "" {
		m.keys[from.String()] = pub
	}
	for k, v := range keys {
		if k != "" && v != "" {
			m.keys[k] = v
		}
	}
}

func (m *Manager) keysSnapshot() map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]string, len(m.keys))
	for k, v := range m.keys {
		out[k] = v
	}
	return out
}

func (m *Manager) touch(from peer.ID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.contacts[from] = m.cfg.Now()
	m.lastContact = m.cfg.Now()
}

func (m *Manager) storeFor(scope string) (*lease.Store, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.stores[scope]; ok {
		return s, nil
	}
	s, err := lease.OpenStore(m.storeDir, scope, m.cfg.ChainMaxBytes, m.cfg.ChainKeep)
	if err != nil {
		return nil, err
	}
	m.stores[scope] = s
	return s, nil
}

// nextSeq returns the seq the next local append would take (0 when the
// chain is empty) — the FromSeq value for "give me what I'm missing".
func (m *Manager) nextSeq(scope string) uint64 {
	s, err := m.storeFor(scope)
	if err != nil {
		return 0
	}
	entries := s.Entries()
	if len(entries) == 0 {
		return 0
	}
	return entries[len(entries)-1].Seq + 1
}

// ── Request/response ops ──────────────────────────────────────────────

// HandleRequest processes one inbound request/response op. ctx is the
// transport's daemon-lifetime context — request handlers derive
// per-operation timeouts from it (no per-request ctx exists on the
// libp2p stream; client-side cancel does not propagate).
func (m *Manager) HandleRequest(ctx context.Context, from peer.ID, req Request) Response {
	m.learnKeys(from, req.LeasePub, req.Keys)
	m.touch(from)

	switch req.Op {
	case OpAcquire, OpRelease:
		return m.handleRecordOp(from, req)
	case OpLeaseState:
		return m.handleLeaseState(req.Scope)
	case OpChainHead:
		return m.handleChainHead(req.Scope)
	case OpChainEntries:
		return m.handleChainEntries(req.Scope, req.FromSeq, req.Limit)
	case OpForwardWrite:
		return m.handleForwardWrite(ctx, from, req)
	default:
		return Response{OK: false, Error: fmt.Sprintf("unknown op %q", req.Op)}
	}
}

func (m *Manager) handleRecordOp(from peer.ID, req Request) Response {
	rec := req.Record
	if rec == nil {
		return Response{OK: false, Error: "missing record"}
	}
	if req.Scope != "" && req.Scope != rec.Scope {
		return Response{OK: false, Error: "scope mismatch"}
	}
	valid := false
	for _, s := range m.cfg.Scopes {
		if s == rec.Scope {
			valid = true
			break
		}
	}
	if !valid {
		return Response{OK: false, Error: fmt.Sprintf("unknown scope %q", rec.Scope)}
	}
	if req.Op == OpRelease && !rec.Released {
		return Response{OK: false, Error: "release requires Released=true"}
	}
	pub, ok := m.pubFor(rec.Holder)
	if !ok {
		return Response{OK: false, Error: fmt.Sprintf("unknown holder key for %s", rec.Holder)}
	}
	if !rec.VerifyRecord(pub) {
		return Response{OK: false, Error: "record signature invalid"}
	}

	eff, err := lease.AcceptRecord(m.cfg.Dir, rec.Scope, rec)
	if err != nil {
		return Response{OK: false, Error: err.Error()}
	}
	m.mu.Lock()
	m.records[rec.Scope] = eff
	m.mu.Unlock()
	m.Broadcast(Event{
		Kind: EventRecord, Scope: rec.Scope, Record: eff,
		LeasePub: m.pubHex(), Keys: m.keysSnapshot(), At: m.now(),
	})
	return Response{OK: true, Record: eff, LeasePub: m.pubHex(), Keys: m.keysSnapshot()}
}

func (m *Manager) handleLeaseState(scope string) Response {
	keys := m.keysSnapshot()
	m.mu.Lock()
	defer m.mu.Unlock()
	resp := Response{OK: true, LeasePub: m.pubHex(), Keys: keys}
	if scope != "" {
		if rec := m.records[scope]; rec != nil {
			resp.Records = []lease.LeaseRecord{*rec}
		}
		return resp
	}
	// Stable scope order for deterministic responses.
	scopes := make([]string, 0, len(m.records))
	for s := range m.records {
		scopes = append(scopes, s)
	}
	sort.Strings(scopes)
	for _, s := range scopes {
		resp.Records = append(resp.Records, *m.records[s])
	}
	return resp
}

func (m *Manager) handleChainHead(scope string) Response {
	s, err := m.storeFor(scope)
	if err != nil {
		return Response{OK: false, Error: err.Error()}
	}
	entries := s.Entries()
	return Response{OK: true, Head: s.Head(), Count: len(entries)}
}

func (m *Manager) handleChainEntries(scope string, fromSeq uint64, limit int) Response {
	if limit <= 0 || limit > 1024 {
		limit = 256
	}
	s, err := m.storeFor(scope)
	if err != nil {
		return Response{OK: false, Error: err.Error()}
	}
	var out []lease.ChainEntry
	for _, e := range s.Entries() {
		if e.Seq >= fromSeq {
			out = append(out, e)
			if len(out) >= limit {
				break
			}
		}
	}
	return Response{OK: true, Entries: out}
}

// handleForwardWrite lives in forward.go (step 5).

// ── Gossip stream ─────────────────────────────────────────────────────

// Subscribe registers an inbound gossip subscriber, learns its keys, and
// pushes current state (all records + chain heads) as catch-up events.
func (m *Manager) Subscribe(from peer.ID, hello GossipHello, rc *stream.ReliableConn) {
	m.learnKeys(from, hello.LeasePub, hello.Keys)
	m.touch(from)

	s := &sub{peer: from, rc: rc}
	m.mu.Lock()
	m.subs[from] = s
	m.mu.Unlock()

	// Catch-up push: every known record, then every chain head.
	for _, scope := range m.cfg.Scopes {
		if rec := m.Record(scope); rec != nil {
			m.sendTo(s, Event{
				Kind: EventRecord, Scope: scope, Record: rec,
				LeasePub: m.pubHex(), Keys: m.keysSnapshot(), At: m.now(),
			})
		}
		if head, count, err := m.chainHead(scope); err == nil && count > 0 {
			m.sendTo(s, Event{
				Kind: EventChain, Scope: scope, Head: head,
				LeasePub: m.pubHex(), Keys: m.keysSnapshot(), At: m.now(),
			})
		}
	}
}

func (m *Manager) Unsubscribe(from peer.ID) {
	m.mu.Lock()
	delete(m.subs, from)
	m.mu.Unlock()
}

// sendTo writes one event to a single subscriber, reporting success.
func (m *Manager) sendTo(s *sub, ev Event) bool {
	if err := s.write(ev); err != nil {
		m.mu.Lock()
		if m.subs[s.peer] == s {
			delete(m.subs, s.peer)
		}
		m.mu.Unlock()
		return false
	}
	m.mu.Lock()
	m.lastContact = m.cfg.Now()
	m.mu.Unlock()
	return true
}

// Broadcast pushes an event to every gossip subscriber. Failed
// subscribers are dropped.
func (m *Manager) Broadcast(ev Event) {
	m.mu.Lock()
	subs := make([]*sub, 0, len(m.subs))
	for _, s := range m.subs {
		subs = append(subs, s)
	}
	m.mu.Unlock()
	for _, s := range subs {
		m.sendTo(s, ev)
	}
}

// HandleEvent processes an inbound gossip event (client side of Subscribe).
func (m *Manager) HandleEvent(from peer.ID, ev Event) {
	m.learnKeys(from, ev.LeasePub, ev.Keys)
	m.touch(from)

	switch ev.Kind {
	case EventRecord:
		if ev.Record == nil {
			return
		}
		rec := ev.Record
		pub, ok := m.pubFor(rec.Holder)
		if !ok || !rec.VerifyRecord(pub) {
			return
		}
		eff, err := lease.AcceptRecord(m.cfg.Dir, rec.Scope, rec)
		if err != nil {
			return // fork/regression — keep ours, evidence stays local
		}
		m.mu.Lock()
		m.records[rec.Scope] = eff
		m.mu.Unlock()

	case EventChain:
		m.catchUpChain(from, ev.Scope)
	}
}

// catchUpChain pulls entries from fromSeq until the peer stops sending
// new ones. Bounded to avoid unbounded catch-up loops; progress is
// measured by our local head advancing, so duplicate batches terminate.
func (m *Manager) catchUpChain(from peer.ID, scope string) {
	if m.transport == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	const batch = 512
	for i := 0; i < 16; i++ {
		before := m.nextSeq(scope)
		resp, err := m.transport.Call(ctx, from, Request{
			Op: OpChainEntries, Scope: scope, FromSeq: before, Limit: batch,
			LeasePub: m.pubHex(), Keys: m.keysSnapshot(),
		})
		if err != nil || !resp.OK {
			return
		}
		for _, e := range resp.Entries {
			pub, ok := m.pubFor(e.Signer)
			if !ok {
				continue
			}
			// AddRemote is idempotent for duplicates and enforces fork /
			// stale-epoch rules — merge errors are evidence, not fatal.
			_ = m.addRemoteEntry(scope, e, pub)
		}
		if len(resp.Entries) < batch || m.nextSeq(scope) == before {
			return
		}
	}
}

// addRemoteEntry inserts a verified remote entry into the scope store.
func (m *Manager) addRemoteEntry(scope string, e lease.ChainEntry, pub ed25519.PublicKey) error {
	s, err := m.storeFor(scope)
	if err != nil {
		return err
	}
	return s.AddRemote(e, pub)
}

// ── Peer lifecycle ────────────────────────────────────────────────────

// OnPeerConnected is invoked by the transport's notify bundle. It opens
// our outbound gossip subscription to the peer.
func (m *Manager) OnPeerConnected(ctx context.Context, id peer.ID) {
	m.mu.Lock()
	if _, ok := m.outbound[id]; ok {
		m.mu.Unlock()
		return
	}
	m.everPeers = true
	m.contacts[id] = m.cfg.Now()
	m.lastContact = m.cfg.Now()
	m.mu.Unlock()

	if m.transport == nil {
		return
	}
	gctx, cancel := context.WithCancel(ctx)
	m.mu.Lock()
	m.outbound[id] = cancel
	m.mu.Unlock()

	go func() {
		// Subscribe error = peer doesn't speak lease protocol; require-
		// upgrade posture means it simply never appears in our directory.
		_, _ = m.transport.Subscribe(gctx, id, GossipHello{
			LeasePub: m.pubHex(), Keys: m.keysSnapshot(),
		}, func(ev Event) { m.HandleEvent(id, ev) })
		m.mu.Lock()
		delete(m.outbound, id)
		m.mu.Unlock()
	}()
}

// OnPeerDisconnected tears down the outbound subscription.
func (m *Manager) OnPeerDisconnected(id peer.ID) {
	m.mu.Lock()
	if cancel, ok := m.outbound[id]; ok {
		cancel()
		delete(m.outbound, id)
	}
	m.mu.Unlock()
}

// ── Local authority operations ────────────────────────────────────────

// Acquire campaigns for scope: builds a record at last_seen_epoch+1,
// signs it, persists locally, and broadcasts it. Returns the effective
// record (which may be a competitor's if we lost the race) and whether
// we hold it.
func (m *Manager) Acquire(scope string) (*lease.LeaseRecord, bool, error) {
	valid := false
	for _, s := range m.cfg.Scopes {
		if s == scope {
			valid = true
			break
		}
	}
	if !valid {
		return nil, false, fmt.Errorf("leasenet: unknown scope %q", scope)
	}
	m.mu.Lock()
	prev := m.records[scope]
	m.mu.Unlock()
	if prev == nil {
		if rec, err := lease.LoadRecord(m.cfg.Dir, scope); err == nil {
			prev = rec
		}
	}

	now := m.now()
	epoch := uint64(1)
	prevHash := ""
	if prev != nil {
		epoch = prev.Epoch + 1
		prevHash = prev.Hash()
	}
	rec := &lease.LeaseRecord{
		Scope:      scope,
		Holder:     m.cfg.PeerID,
		Epoch:      epoch,
		IssuedAt:   now.Unix(),
		ExpiresAt:  now.Add(m.cfg.TTL).Unix(),
		PrevRecord: prevHash,
	}
	rec.SignRecord(m.cfg.LeasePriv)

	eff, err := lease.AcceptRecord(m.cfg.Dir, scope, rec)
	if err != nil {
		return nil, false, err
	}
	m.mu.Lock()
	m.records[scope] = eff
	m.mu.Unlock()
	m.Broadcast(Event{
		Kind: EventRecord, Scope: scope, Record: eff,
		LeasePub: m.pubHex(), Keys: m.keysSnapshot(), At: now,
	})
	held := eff.Holder == m.cfg.PeerID && eff.Epoch == rec.Epoch && eff.ValidAt(now.Unix())
	return eff, held, nil
}

// Release voluntarily steps down from scope (same epoch, Released=true).
func (m *Manager) Release(scope string) error {
	m.mu.Lock()
	rec := m.records[scope]
	m.mu.Unlock()
	if rec == nil || rec.Holder != m.cfg.PeerID {
		return fmt.Errorf("leasenet: not holder of %s", scope)
	}
	now := m.now()
	rel := *rec
	rel.Released = true
	// Keep ExpiresAt unchanged — Released alone makes ValidAt false, and
	// rewriting expiry to `now` can produce ExpiresAt <= IssuedAt within
	// the same second, which VerifyRecord rejects.
	rel.PrevRecord = rec.Hash()
	rel.SignRecord(m.cfg.LeasePriv)

	eff, err := lease.AcceptRecord(m.cfg.Dir, scope, &rel)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.records[scope] = eff
	m.mu.Unlock()
	m.Broadcast(Event{
		Kind: EventRecord, Scope: scope, Record: eff,
		LeasePub: m.pubHex(), Keys: m.keysSnapshot(), At: now,
	})
	return nil
}

// RenewLoop runs the holder heartbeat: every Heartbeat interval, valid
// local holdings are extended (same epoch, later expiry, re-signed) and
// gossiped. Run in a goroutine until ctx ends.
func (m *Manager) RenewLoop(ctx context.Context) {
	ticker := time.NewTicker(m.cfg.Heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.renewAll()
		}
	}
}

func (m *Manager) renewAll() {
	now := m.now()
	for _, scope := range m.cfg.Scopes {
		m.mu.Lock()
		rec := m.records[scope]
		m.mu.Unlock()
		if rec == nil || rec.Holder != m.cfg.PeerID || rec.Released {
			continue
		}
		if !rec.ValidAt(now.Unix()) {
			continue // expired — campaign, don't renew
		}
		renewed := *rec
		renewed.IssuedAt = now.Unix()
		renewed.ExpiresAt = now.Add(m.cfg.TTL).Unix()
		renewed.PrevRecord = rec.Hash()
		renewed.SignRecord(m.cfg.LeasePriv)

		eff, err := lease.AcceptRecord(m.cfg.Dir, scope, &renewed)
		if err != nil || eff.Holder != m.cfg.PeerID {
			continue
		}
		m.mu.Lock()
		m.records[scope] = eff
		m.mu.Unlock()
		m.Broadcast(Event{
			Kind: EventRecord, Scope: scope, Record: eff,
			LeasePub: m.pubHex(), Keys: m.keysSnapshot(), At: now,
		})
	}

	// Campaign for every scope that is unheld, released, or expired —
	// automatic failover (design §3): any node may claim an expired
	// scope and the deterministic epoch+peer-ID tie-break converges
	// racing campaigns. Takeover bound ≈ TTL + Heartbeat.
	for _, scope := range m.cfg.Scopes {
		m.mu.Lock()
		rec := m.records[scope]
		m.mu.Unlock()
		if rec != nil && !rec.Released && rec.ValidAt(now.Unix()) {
			continue // validly held — by us or a peer
		}
		if _, _, err := m.Acquire(scope); err != nil {
			continue // regression vs an unseen newer record — retry next tick
		}
	}
}

// AppendEntry appends a write to the scope's hash chain under the current
// lease epoch and notifies subscribers. Fencing policy (Holds/Fenced
// checks) is the caller's job — this is the storage+replication half.
func (m *Manager) AppendEntry(scope, op, payloadHash string) (*lease.ChainEntry, error) {
	m.mu.Lock()
	rec := m.records[scope]
	m.mu.Unlock()
	epoch := uint64(0)
	if rec != nil {
		epoch = rec.Epoch
	}
	s, err := m.storeFor(scope)
	if err != nil {
		return nil, err
	}
	e, err := s.Append(m.cfg.PeerID, op, payloadHash, epoch, m.clock.Now(), m.cfg.LeasePriv)
	if err != nil {
		return nil, err
	}
	m.Broadcast(Event{
		Kind: EventChain, Scope: scope, Head: e.EntryHash(),
		LeasePub: m.pubHex(), Keys: m.keysSnapshot(), At: m.now(),
	})
	return e, nil
}

// ChainHead exposes a scope's chain head for local inspection.
func (m *Manager) ChainHead(scope string) (string, int, error) {
	return m.chainHead(scope)
}

func (m *Manager) chainHead(scope string) (string, int, error) {
	s, err := m.storeFor(scope)
	if err != nil {
		return "", 0, err
	}
	return s.Head(), len(s.Entries()), nil
}

// Run starts the renew loop; blocks until ctx ends.
func (m *Manager) Run(ctx context.Context) {
	m.RenewLoop(ctx)
}
