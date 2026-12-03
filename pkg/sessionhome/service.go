package sessionhome

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/stpinkie/rhizome/pkg/providers"
	"github.com/stpinkie/rhizome/pkg/session"
)

// Config controls session-home behavior. It is populated from
// mesh.session_home.* by the gateway.
type Config struct {
	Enabled          bool
	MaxSnapshotBytes int64
	EventRetention   int
	FetchTimeout     time.Duration
	WriteTimeout     time.Duration
}

// DefaultConfig returns the enabled-by-default session-home config.
func DefaultConfig() Config {
	return Config{
		Enabled:          true,
		MaxSnapshotBytes: 32 << 20,
		EventRetention:   4096,
		FetchTimeout:     30 * time.Second,
		WriteTimeout:     15 * time.Second,
	}
}

// sessionDeleter is implemented by stores that can remove a session.
type sessionDeleter interface {
	Delete(key string) error
}

// Service is the per-daemon session-home coordinator. It wraps each
// agent's SessionStore, routes writes to the pinned home peer, and keeps
// local replicas fresh enough for reads.
type Service struct {
	cfg    Config
	store  *Store
	remote Remote // may be nil (local-only mode / tests)

	localPeer string

	// eventRetention mirrors cfg.EventRetention as uint64 for seq arithmetic.
	eventRetention uint64

	mu     sync.Mutex
	stores map[string]session.SessionStore // agentID -> wrapped local store
	locks  map[SessionID]*sync.Mutex
	health map[SessionID]error // last retryable failure per session
}

// NewService creates a session-home service. localPeer is this node's peer
// id string; remote may be nil when the mesh transport is unavailable.
func NewService(cfg Config, dir string, localPeer string, remote Remote) (*Service, error) {
	if cfg.MaxSnapshotBytes <= 0 {
		cfg.MaxSnapshotBytes = DefaultConfig().MaxSnapshotBytes
	}
	if cfg.EventRetention <= 0 {
		cfg.EventRetention = DefaultConfig().EventRetention
	}
	if cfg.FetchTimeout <= 0 {
		cfg.FetchTimeout = DefaultConfig().FetchTimeout
	}
	if cfg.WriteTimeout <= 0 {
		cfg.WriteTimeout = DefaultConfig().WriteTimeout
	}
	st, err := NewStore(dir)
	if err != nil {
		return nil, err
	}
	return &Service{
		cfg:            cfg,
		eventRetention: uint64(cfg.EventRetention), //nolint:gosec // G115: validated positive above
		store:          st,
		remote:         remote,
		localPeer:      localPeer,
		stores:         make(map[string]session.SessionStore),
		locks:          make(map[SessionID]*sync.Mutex),
		health:         make(map[SessionID]error),
	}, nil
}

// Enabled reports whether session-home routing is active.
func (s *Service) Enabled() bool { return s != nil && s.cfg.Enabled }

// Store exposes the underlying state store (tests/diagnostics).
func (s *Service) Store() *Store { return s.store }

// SetRemote swaps the transport (e.g. when the mesh comes up after the
// service was constructed).
func (s *Service) SetRemote(r Remote) {
	s.mu.Lock()
	s.remote = r
	s.mu.Unlock()
}

// LocalPeer returns this node's peer id.
func (s *Service) LocalPeer() string { return s.localPeer }

func (s *Service) sessionLock(id SessionID) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.locks[id]
	if !ok {
		l = &sync.Mutex{}
		s.locks[id] = l
	}
	return l
}

func (s *Service) localStore(agentID string) session.SessionStore {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stores[agentID]
}

// registerStore records the local store for an agent so remote events and
// bundles can be applied without going through the wrapper (no recursion).
func (s *Service) registerStore(agentID string, st session.SessionStore) {
	s.mu.Lock()
	s.stores[agentID] = st
	s.mu.Unlock()
}

// WrapStore decorates a local SessionStore with session-home routing for
// the given agent. Writes are forwarded to the pinned home peer; reads are
// served from the local replica after a freshness check.
func (s *Service) WrapStore(agentID string, local session.SessionStore) session.SessionStore {
	if s == nil || !s.cfg.Enabled {
		return local
	}
	s.registerStore(agentID, local)
	return &store{svc: s, agentID: agentID, local: local}
}

// HomeFor resolves the pinned home record for a session, creating a
// local-home record on first use.
func (s *Service) HomeFor(ctx context.Context, id SessionID) (HomeRecord, error) {
	rec, ok, err := s.store.LoadRecord(ctx, id)
	if err != nil {
		return HomeRecord{}, err
	}
	if ok && rec.HomePeer != "" {
		return rec, nil
	}
	rec = HomeRecord{
		Session:   id,
		HomePeer:  s.localPeer,
		Epoch:     1,
		UpdatedAt: time.Now(),
	}
	if err := s.store.SaveRecord(ctx, rec); err != nil {
		return HomeRecord{}, err
	}
	return rec, nil
}

func (s *Service) isHome(rec HomeRecord) bool { return rec.HomePeer == s.localPeer }

// remoteFor returns the transport or a retryable error when a remote home
// is required but no transport is configured.
func (s *Service) remoteFor() (Remote, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.remote == nil {
		return nil, Retryable(errors.New("mesh transport unavailable"))
	}
	return s.remote, nil
}

// submitWrite routes one mutation to the session home and returns the
// signed event the home produced. When this node is home, the event is
// appended locally; otherwise the home peer's signed event is applied to
// the local replica.
func (s *Service) submitWrite(
	ctx context.Context,
	id SessionID,
	op EventOp,
) (*SessionEvent, error) {
	rec, err := s.HomeFor(ctx, id)
	if err != nil {
		return nil, err
	}
	if s.isHome(rec) {
		return s.appendLocalEvent(ctx, rec, op, s.localPeer)
	}
	r, err := s.remoteFor()
	if err != nil {
		return nil, err
	}
	wctx, cancel := context.WithTimeout(ctx, s.cfg.WriteTimeout)
	defer cancel()
	resp, err := r.Call(wctx, rec.HomePeer, &Request{
		Op:      OpWrite,
		Session: &id,
		Op_:     &op,
	})
	if err != nil {
		return nil, Retryable(err)
	}
	if !resp.OK || resp.Event == nil {
		if resp.Retryable {
			return nil, Retryable(errors.New(resp.Error))
		}
		return nil, fmt.Errorf("session home write rejected: %s", resp.Error)
	}
	ev := *resp.Event
	if !ev.VerifyHash() {
		return nil, errors.New("session home returned event with bad hash")
	}
	if err := s.applyEvent(ctx, id, ev); err != nil {
		return nil, fmt.Errorf("apply remote event: %w", err)
	}
	return &ev, nil
}

// appendLocalEvent applies op to the authoritative local store, seals it
// into a hash-chained event, persists the log, and bumps the record seq.
// Caller must NOT hold the session lock — this function takes it.
func (s *Service) appendLocalEvent(
	ctx context.Context,
	rec HomeRecord,
	op EventOp,
	author string,
) (*SessionEvent, error) {
	id := rec.Session
	lock := s.sessionLock(id)
	lock.Lock()
	defer lock.Unlock()

	local := s.localStore(id.AgentID)
	if local == nil {
		return nil, fmt.Errorf("no local store for agent %q", id.AgentID)
	}

	// Reload record under the lock — seq may have advanced.
	fresh, _, err := s.store.LoadRecord(ctx, id)
	if err != nil {
		return nil, err
	}
	if fresh.HomePeer == "" {
		fresh = rec
	}

	last, _, err := s.store.LastEvent(ctx, id)
	if err != nil {
		return nil, err
	}

	ev := SessionEvent{
		Session:   id,
		Epoch:     fresh.Epoch,
		Seq:       fresh.Seq + 1,
		PrevHash:  last.Hash,
		Op:        op,
		Author:    author,
		HomePeer:  s.localPeer,
		CreatedAt: time.Now(),
	}
	if err := ev.ComputeHash(); err != nil {
		return nil, err
	}

	// Apply first so a failed apply never enters the log.
	if err := applyOpToStore(local, id.SessionKey, ev.Op); err != nil {
		return nil, fmt.Errorf("apply session op: %w", err)
	}
	if err := s.store.AppendEvent(ctx, ev); err != nil {
		return nil, err
	}
	fresh.Seq = ev.Seq
	fresh.UpdatedAt = time.Now()
	if err := s.store.SaveRecord(ctx, fresh); err != nil {
		return nil, err
	}
	if s.cfg.EventRetention > 0 {
		_ = s.store.TruncateEvents(ctx, id, s.cfg.EventRetention)
	}
	s.setHealth(id, nil)
	return &ev, nil
}

// applyEvent folds a remote signed event into the local replica store and
// advances the replica cursor.
func (s *Service) applyEvent(ctx context.Context, id SessionID, ev SessionEvent) error {
	lock := s.sessionLock(id)
	lock.Lock()
	defer lock.Unlock()

	st, ok, err := s.store.LoadReplicaState(ctx, id, s.localPeer)
	if err != nil {
		return err
	}
	if ok && ev.Seq <= st.Seq && ev.Epoch == st.Epoch {
		return nil // already applied
	}

	local := s.localStore(id.AgentID)
	if local == nil {
		return fmt.Errorf("no local store for agent %q", id.AgentID)
	}
	switch ev.Op.Kind {
	case EventSnapshot:
		if err := s.applySnapshotRef(ctx, local, id, ev.Op.BlobHash); err != nil {
			return err
		}
	case EventHome:
		// Pointer change: fold it into this node's home record so future
		// writes route to the new home. Epoch/seq guards live in the event.
		if ev.Op.NewHomePeer != "" {
			if rec, ok, rerr := s.store.LoadRecord(ctx, id); rerr == nil && ok {
				rec.HomePeer = ev.Op.NewHomePeer
				rec.Epoch = ev.Op.NewEpoch
				rec.Seq = ev.Seq
				rec.UpdatedAt = time.Now()
				_ = s.store.SaveRecord(ctx, rec)
			}
		}
	default:
		if err := applyOpToStore(local, id.SessionKey, ev.Op); err != nil {
			return err
		}
	}
	st = ReplicaState{
		Session:   id,
		Peer:      s.localPeer,
		Seq:       ev.Seq,
		Epoch:     ev.Epoch,
		UpdatedAt: time.Now(),
	}
	return s.store.SaveReplicaState(ctx, st)
}

// applyOpToStore executes one event op against a SessionStore. It is shared
// by the authoritative home path and replica apply path.
func applyOpToStore(local session.SessionStore, key string, op EventOp) error {
	switch op.Kind {
	case EventMessage:
		if op.Message != nil {
			local.AddFullMessage(key, *op.Message)
		} else {
			local.AddMessage(key, op.Role, op.Content)
		}
	case EventSummary:
		local.SetSummary(key, op.Summary)
	case EventHistory:
		local.SetHistory(key, op.History)
	case EventTruncate:
		local.TruncateHistory(key, op.KeepLast)
	case EventMetadata:
		if ms, ok := local.(session.MetadataAwareSessionStore); ok {
			var scope *session.SessionScope
			if len(op.Scope) > 0 {
				var sc session.SessionScope
				if json.Unmarshal(op.Scope, &sc) == nil {
					scope = &sc
				}
			}
			ms.EnsureSessionMetadata(key, scope, op.Aliases)
		}
	case EventSave, EventSnapshot, EventHome:
		// No direct store mutation; seq bump / pointer change only.
	case EventDelete:
		if d, ok := local.(sessionDeleter); ok {
			return d.Delete(key)
		}
	}
	return nil
}

// applySnapshotRef fetches a SessionBundle blob and installs it into the
// local store, then advances the replica cursor to the bundle seq.
func (s *Service) applySnapshotRef(
	ctx context.Context,
	local session.SessionStore,
	id SessionID,
	blobHash string,
) error {
	if blobHash == "" {
		return errors.New("snapshot event missing blob hash")
	}
	r, err := s.remoteFor()
	if err != nil {
		return err
	}
	// Blob refs are peer-qualified; extract hash for FetchBlob by rebuilding
	// the ref from the record's home peer when needed. The op carries the
	// full blob:// ref in BlobHash when produced by buildSnapshot.
	ref := blobHash
	if !strings.HasPrefix(ref, "blob://") {
		rec, _, rerr := s.store.LoadRecord(ctx, id)
		if rerr != nil {
			return rerr
		}
		ref = BundleRef(rec.HomePeer, ref)
	}
	fctx, cancel := context.WithTimeout(ctx, s.cfg.FetchTimeout)
	defer cancel()
	data, err := r.FetchBlob(fctx, ref)
	if err != nil {
		return Retryable(err)
	}
	var bundle SessionBundle
	if err := json.Unmarshal(data, &bundle); err != nil {
		return fmt.Errorf("decode session bundle: %w", err)
	}
	return s.installBundle(local, id.SessionKey, bundle)
}

// installBundle writes a snapshot's history/summary/metadata into the
// local store.
func (s *Service) installBundle(local session.SessionStore, key string, b SessionBundle) error {
	local.SetHistory(key, b.History)
	if b.Summary != "" {
		local.SetSummary(key, b.Summary)
	}
	if ms, ok := local.(session.MetadataAwareSessionStore); ok && len(b.Meta) > 0 {
		var scope session.SessionScope
		if json.Unmarshal(b.Meta, &scope) == nil {
			ms.EnsureSessionMetadata(key, &scope, nil)
		}
	}
	return nil
}

// EnsureFresh brings the local replica up to date with the home before a
// read. For locally-home sessions it is a no-op. Returns ErrRetryable when
// freshness cannot be established.
func (s *Service) EnsureFresh(ctx context.Context, id SessionID) error {
	rec, err := s.HomeFor(ctx, id)
	if err != nil {
		return err
	}
	if s.isHome(rec) {
		s.setHealth(id, nil)
		return nil
	}
	st, ok, err := s.store.LoadReplicaState(ctx, id, s.localPeer)
	if err != nil {
		return err
	}
	if !ok {
		st.Seq = 0
	}
	if st.Epoch == rec.Epoch && st.Seq >= rec.Seq {
		s.setHealth(id, nil)
		return nil
	}
	r, err := s.remoteFor()
	if err != nil {
		s.setHealth(id, err)
		return err
	}
	fctx, cancel := context.WithTimeout(ctx, s.cfg.FetchTimeout)
	defer cancel()
	resp, err := r.Call(fctx, rec.HomePeer, &Request{
		Op:      OpEvents,
		Session: &id,
		Since:   st.Seq,
	})
	if err != nil {
		err = Retryable(err)
		s.setHealth(id, err)
		return err
	}
	if !resp.OK {
		if resp.Retryable {
			err := Retryable(errors.New(resp.Error))
			s.setHealth(id, err)
			return err
		}
		err := fmt.Errorf("session catch-up rejected: %s", resp.Error)
		s.setHealth(id, err)
		return err
	}

	// Snapshot-first when the home says our cursor is too old.
	if resp.BundleRef != "" {
		if err := s.applySnapshotRef(fctx, s.mustLocal(id.AgentID), id, resp.BundleRef); err != nil {
			s.setHealth(id, err)
			return err
		}
	}
	for _, ev := range resp.Events {
		if ev.Session != id {
			continue
		}
		if ev.Epoch != rec.Epoch && ev.Op.Kind != EventHome {
			continue // stale epoch; snapshot/home event will fix cursor
		}
		if err := s.applyEvent(ctx, id, ev); err != nil {
			s.setHealth(id, err)
			return err
		}
	}
	s.setHealth(id, nil)
	return nil
}

func (s *Service) mustLocal(agentID string) session.SessionStore {
	st := s.localStore(agentID)
	if st == nil {
		return nil
	}
	return st
}

func (s *Service) setHealth(id SessionID, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		delete(s.health, id)
		return
	}
	s.health[id] = err
}

// History returns the session's messages and summary after a freshness
// check — the read path used by the daemon's session-messages endpoint and
// any consumer that needs error-returning replica reads.
func (s *Service) History(ctx context.Context, id SessionID) ([]providers.Message, string, error) {
	if err := s.EnsureFresh(ctx, id); err != nil {
		return nil, "", err
	}
	local := s.mustLocal(id.AgentID)
	if local == nil {
		return nil, "", fmt.Errorf("no local store for agent %q", id.AgentID)
	}
	return local.GetHistory(id.SessionKey), local.GetSummary(id.SessionKey), nil
}

// Health returns the last retryable failure for a session, if any. The
// gateway surfaces this via Save errors and status endpoints.
func (s *Service) Health(id SessionID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.health[id]
}

// DeleteSession removes a session at its home and locally.
func (s *Service) DeleteSession(ctx context.Context, id SessionID) error {
	rec, err := s.HomeFor(ctx, id)
	if err != nil {
		return err
	}
	if !s.isHome(rec) {
		r, err := s.remoteFor()
		if err != nil {
			return err
		}
		wctx, cancel := context.WithTimeout(ctx, s.cfg.WriteTimeout)
		defer cancel()
		resp, err := r.Call(wctx, rec.HomePeer, &Request{Op: OpDelete, Session: &id})
		if err != nil {
			return Retryable(err)
		}
		if !resp.OK {
			return fmt.Errorf("session delete rejected: %s", resp.Error)
		}
	}
	lock := s.sessionLock(id)
	lock.Lock()
	defer lock.Unlock()
	if local := s.localStore(id.AgentID); local != nil {
		if d, ok := local.(sessionDeleter); ok {
			_ = d.Delete(id.SessionKey)
		}
	}
	return s.store.DeleteRecord(ctx, id)
}

// RegisterInterest tells the home peer this node wants updates for a
// session. Called best-effort after first remote write/read.
func (s *Service) RegisterInterest(ctx context.Context, id SessionID) {
	rec, err := s.HomeFor(ctx, id)
	if err != nil || s.isHome(rec) {
		return
	}
	r, err := s.remoteFor()
	if err != nil {
		return
	}
	ictx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, _ = r.Call(ictx, rec.HomePeer, &Request{
		Op:      OpInterest,
		Session: &id,
		Peer:    s.localPeer,
	})
}

// --- Inbound protocol handling (called by the mesh transport adapter) ---

// HandleRequest serves one inbound session-home request. The adapter is
// responsible for transport-level auth (trusted peer, signature, replay,
// rate limit); this layer enforces session-home semantics.
func (s *Service) HandleRequest(ctx context.Context, from string, req *Request) *Response {
	fail := func(msg string, retryable bool) *Response {
		return &Response{OK: false, Error: msg, Retryable: retryable}
	}
	if req.Session == nil && req.Op != OpLookup {
		return fail("missing session", false)
	}
	id := SessionID{}
	if req.Session != nil {
		id = *req.Session
	}

	switch req.Op {
	case OpLookup:
		rec, err := s.HomeFor(ctx, id)
		if err != nil {
			return fail(err.Error(), true)
		}
		return &Response{
			OK:       true,
			Record:   &rec,
			HomePeer: rec.HomePeer,
			Epoch:    rec.Epoch,
			Seq:      rec.Seq,
		}

	case OpInterest:
		if req.Peer == "" {
			return fail("missing peer", false)
		}
		rec, err := s.HomeFor(ctx, id)
		if err != nil {
			return fail(err.Error(), true)
		}
		if !s.isHome(rec) {
			return fail("not home for session", false)
		}
		lock := s.sessionLock(id)
		lock.Lock()
		defer lock.Unlock()
		known := false
		for _, p := range rec.Replicas {
			if p == req.Peer {
				known = true
				break
			}
		}
		if !known {
			rec.Replicas = append(rec.Replicas, req.Peer)
			rec.UpdatedAt = time.Now()
			_ = s.store.SaveRecord(ctx, rec)
		}
		return &Response{OK: true, Record: &rec}

	case OpWrite:
		if req.Op_ == nil {
			return fail("missing event op", false)
		}
		rec, err := s.HomeFor(ctx, id)
		if err != nil {
			return fail(err.Error(), true)
		}
		if !s.isHome(rec) {
			return fail("not home for session", false)
		}
		ev, err := s.appendLocalEvent(ctx, rec, *req.Op_, from)
		if err != nil {
			return fail(err.Error(), true)
		}
		s.notifyReplicas(ctx, id, ev)
		return &Response{OK: true, Event: ev, Seq: ev.Seq, Epoch: ev.Epoch}

	case OpEvents:
		rec, err := s.HomeFor(ctx, id)
		if err != nil {
			return fail(err.Error(), true)
		}
		if !s.isHome(rec) {
			return fail("not home for session", false)
		}
		// If the replica's cursor predates retention, force a snapshot.
		needSnapshot := rec.SnapshotHash != "" && req.Since < rec.Seq &&
			req.Since+s.eventRetention < rec.Seq
		resp := &Response{OK: true, Seq: rec.Seq, Epoch: rec.Epoch}
		if needSnapshot {
			resp.BundleRef = BundleRef(s.localPeer, rec.SnapshotHash)
		}
		events, err := s.store.EventsSince(ctx, id, req.Since, 0)
		if err != nil {
			return fail(err.Error(), true)
		}
		resp.Events = events
		return resp

	case OpSnapshot:
		rec, err := s.HomeFor(ctx, id)
		if err != nil {
			return fail(err.Error(), true)
		}
		if !s.isHome(rec) {
			return fail("not home for session", false)
		}
		if rec.SnapshotHash == "" {
			return fail("no snapshot", true)
		}
		return &Response{OK: true, BundleRef: BundleRef(s.localPeer, rec.SnapshotHash)}

	case OpDelete:
		if err := s.DeleteSession(ctx, id); err != nil {
			return fail(err.Error(), IsRetryable(err))
		}
		return &Response{OK: true}

	case OpMigBegin:
		return s.handleMigBegin(ctx, from, id, req)
	case OpMigCommit:
		return s.handleMigCommit(ctx, from, id, req)
	case OpPush:
		// Home → replica delivery of one signed event. Push is a
		// latency optimization over pull: the replica still verifies the
		// hash and only applies an event that extends its cursor by
		// exactly one seq in the same epoch — anything else falls back
		// to the normal catch-up path.
		if req.Event == nil {
			return fail("missing event", false)
		}
		ev := *req.Event
		if ev.Session != id {
			return fail("event session mismatch", false)
		}
		if !ev.VerifyHash() {
			return fail("event hash mismatch", false)
		}
		st, ok, err := s.store.LoadReplicaState(ctx, id, s.localPeer)
		if err != nil {
			return fail(err.Error(), true)
		}
		if ok {
			if ev.Epoch != st.Epoch || ev.Seq <= st.Seq {
				return &Response{OK: true} // stale/foreign epoch — pull decides
			}
			if ev.Seq != st.Seq+1 {
				return fail("push gap — pull required", true)
			}
		} else if ev.Seq != 1 {
			return fail("no replica state — pull required", true)
		}
		if err := s.applyEvent(ctx, id, ev); err != nil {
			return fail(err.Error(), IsRetryable(err))
		}
		return &Response{OK: true, Seq: ev.Seq, Epoch: ev.Epoch}

	case OpHome:
		rec, err := s.HomeFor(ctx, id)
		if err != nil {
			return fail(err.Error(), true)
		}
		return &Response{OK: true, HomePeer: rec.HomePeer, Epoch: rec.Epoch, Seq: rec.Seq}

	default:
		return fail("unknown op "+req.Op, false)
	}
}

// notifyReplicas pushes a freshly-appended event to every registered
// replica, best-effort and asynchronous — pull-based catch-up remains
// the correctness path; push only removes the polling latency.
func (s *Service) notifyReplicas(ctx context.Context, id SessionID, ev *SessionEvent) {
	rec, ok, err := s.store.LoadRecord(ctx, id)
	if err != nil || !ok || len(rec.Replicas) == 0 {
		return
	}
	r, err := s.remoteFor()
	if err != nil {
		return
	}
	for _, peerID := range rec.Replicas {
		if peerID == s.localPeer || peerID == "" {
			continue
		}
		go func(to string) {
			// Push outlives the request ctx by design (best-effort
			// delivery); WithoutCancel keeps values, drops cancellation.
			pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			evCopy := *ev
			_, _ = r.Call(pctx, to, &Request{
				Op:      OpPush,
				Session: &id,
				Event:   &evCopy,
			})
		}(peerID)
	}
}

// handleMigBegin validates a migration target: the blob must fetch and
// decode as a SessionBundle for this session.
func (s *Service) handleMigBegin(
	ctx context.Context,
	from string,
	id SessionID,
	req *Request,
) *Response {
	if req.BlobRef == "" {
		return &Response{OK: false, Error: "missing blob_ref"}
	}
	if req.Epoch == 0 {
		return &Response{OK: false, Error: "missing epoch"}
	}
	data, err := s.fetchBlobBytes(ctx, req.BlobRef)
	if err != nil {
		return &Response{OK: false, Error: err.Error(), Retryable: true}
	}
	var bundle SessionBundle
	if err := json.Unmarshal(data, &bundle); err != nil || bundle.Session != id {
		return &Response{OK: false, Error: "invalid session bundle"}
	}
	local := s.localStore(id.AgentID)
	if local == nil {
		return &Response{OK: false, Error: "agent session store not available", Retryable: true}
	}
	if err := s.installBundle(local, id.SessionKey, bundle); err != nil {
		return &Response{OK: false, Error: err.Error(), Retryable: true}
	}
	// Stage the new home record; it becomes authoritative on mig_commit.
	rec := HomeRecord{
		Session:      id,
		HomePeer:     s.localPeer,
		Epoch:        req.Epoch,
		Seq:          bundle.Seq,
		SnapshotHash: bundleHashFromRef(req.BlobRef),
		SnapshotSeq:  bundle.Seq,
		UpdatedAt:    time.Now(),
	}
	_ = s.store.SaveRecord(ctx, rec)
	_ = s.store.SaveReplicaState(ctx, ReplicaState{
		Session: id, Peer: s.localPeer, Seq: bundle.Seq, Epoch: req.Epoch, UpdatedAt: time.Now(),
	})
	log.Printf("sessionhome: mig_begin accepted %s from %s epoch=%d", id, from, req.Epoch)
	return &Response{OK: true, Record: &rec, Epoch: req.Epoch, Seq: bundle.Seq}
}

// handleMigCommit is served by the OLD home: it appends a home event
// pointing at the new home and updates its record.
func (s *Service) handleMigCommit(
	ctx context.Context,
	from string,
	id SessionID,
	req *Request,
) *Response {
	rec, err := s.HomeFor(ctx, id)
	if err != nil {
		return &Response{OK: false, Error: err.Error(), Retryable: true}
	}
	if !s.isHome(rec) {
		return &Response{OK: false, Error: "not home for session"}
	}
	if req.Epoch <= rec.Epoch {
		return &Response{OK: false, Error: "stale migration epoch"}
	}
	newHome := homePeerFromRequest(req)
	if newHome == "" {
		return &Response{OK: false, Error: "missing target peer"}
	}

	lock := s.sessionLock(id)
	lock.Lock()
	defer lock.Unlock()
	fresh, _, err := s.store.LoadRecord(ctx, id)
	if err != nil {
		return &Response{OK: false, Error: err.Error(), Retryable: true}
	}
	last, _, err := s.store.LastEvent(ctx, id)
	if err != nil {
		return &Response{OK: false, Error: err.Error(), Retryable: true}
	}
	ev := SessionEvent{
		Session:   id,
		Epoch:     req.Epoch,
		Seq:       fresh.Seq + 1,
		PrevHash:  last.Hash,
		Op:        EventOp{Kind: EventHome, NewHomePeer: newHome, NewEpoch: req.Epoch},
		Author:    from,
		HomePeer:  s.localPeer,
		CreatedAt: time.Now(),
	}
	if err := ev.ComputeHash(); err != nil {
		return &Response{OK: false, Error: err.Error()}
	}
	if err := s.store.AppendEvent(ctx, ev); err != nil {
		return &Response{OK: false, Error: err.Error(), Retryable: true}
	}
	fresh.HomePeer = newHome
	fresh.Epoch = req.Epoch
	fresh.Seq = ev.Seq
	fresh.UpdatedAt = time.Now()
	if err := s.store.SaveRecord(ctx, fresh); err != nil {
		return &Response{OK: false, Error: err.Error(), Retryable: true}
	}
	return &Response{OK: true, Event: &ev, HomePeer: newHome, Epoch: req.Epoch, Seq: ev.Seq}
}

func homePeerFromRequest(req *Request) string {
	// mig_commit carries the target peer in Peer.
	if req.Peer != "" {
		return req.Peer
	}
	return ""
}

func bundleHashFromRef(ref string) string {
	// blob://<peer>/<hash>
	for i := len(ref) - 1; i >= 0; i-- {
		if ref[i] == '/' {
			return ref[i+1:]
		}
	}
	return ref
}

func (s *Service) fetchBlobBytes(ctx context.Context, ref string) ([]byte, error) {
	r, err := s.remoteFor()
	if err != nil {
		return nil, err
	}
	return r.FetchBlob(ctx, ref)
}

// buildSnapshot serializes the authoritative local state into a
// SessionBundle, stores it as a blob on this node, and records the hash on
// the home record. Returns the blob:// ref.
func (s *Service) buildSnapshot(ctx context.Context, id SessionID) (string, error) {
	local := s.mustLocal(id.AgentID)
	if local == nil {
		return "", fmt.Errorf("no local store for agent %q", id.AgentID)
	}
	rec, err := s.HomeFor(ctx, id)
	if err != nil {
		return "", err
	}
	history := local.GetHistory(id.SessionKey)
	summary := local.GetSummary(id.SessionKey)
	var meta json.RawMessage
	if ms, ok := local.(session.MetadataAwareSessionStore); ok {
		if scope := ms.GetSessionScope(id.SessionKey); scope != nil {
			meta, _ = json.Marshal(scope)
		}
	}
	bundle := SessionBundle{
		Session:   id,
		Epoch:     rec.Epoch,
		Seq:       rec.Seq,
		History:   history,
		Summary:   summary,
		Meta:      meta,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	data, err := json.Marshal(bundle)
	if err != nil {
		return "", err
	}
	if int64(len(data)) > s.cfg.MaxSnapshotBytes {
		return "", fmt.Errorf(
			"session snapshot exceeds max_snapshot_bytes (%d > %d)",
			len(data),
			s.cfg.MaxSnapshotBytes,
		)
	}
	r, err := s.remoteFor()
	if err != nil {
		// Local-only blob store: remote may be nil in tests; try anyway via
		// a nil-safe path — PutBlob requires remote, so fail clearly.
		return "", err
	}
	// Snapshots are stored on the HOME peer. When we are home, push to
	// ourselves is meaningless — store via remote.PutBlob to local peer is
	// not supported, so require remote for now; gateway wires a local blob
	// path through Remote.PutBlob(peerID=localPeer) which short-circuits.
	ref, err := r.PutBlob(ctx, s.localPeer, data, "session-"+sessionHash(id)+".json")
	if err != nil {
		return "", Retryable(err)
	}
	hash := bundleHashFromRef(ref)
	lock := s.sessionLock(id)
	lock.Lock()
	fresh, _, _ := s.store.LoadRecord(ctx, id)
	fresh.SnapshotHash = hash
	fresh.SnapshotSeq = fresh.Seq
	fresh.UpdatedAt = time.Now()
	_ = s.store.SaveRecord(ctx, fresh)
	lock.Unlock()
	return ref, nil
}

// SnapshotNow forces a fresh snapshot for a session (CLI `session snapshot`).
func (s *Service) SnapshotNow(ctx context.Context, id SessionID) (string, error) {
	rec, err := s.HomeFor(ctx, id)
	if err != nil {
		return "", err
	}
	if !s.isHome(rec) {
		return "", errors.New("snapshot must be built at the home peer")
	}
	return s.buildSnapshot(ctx, id)
}

// Migrate moves a session's home to targetPeer using the 3-phase pinned
// flow: snapshot blob -> mig_begin on target -> mig_commit on old home.
func (s *Service) Migrate(ctx context.Context, id SessionID, targetPeer string) error {
	if targetPeer == "" || targetPeer == s.localPeer {
		return errors.New("invalid migration target")
	}
	rec, err := s.HomeFor(ctx, id)
	if err != nil {
		return err
	}
	if !s.isHome(rec) {
		return errors.New("only the current home peer can initiate migration")
	}
	r, err := s.remoteFor()
	if err != nil {
		return err
	}

	// Phase 1: build + push snapshot to the target peer.
	bundleRef, err := s.buildSnapshot(ctx, id)
	if err != nil {
		return err
	}
	newEpoch := rec.Epoch + 1

	// Phase 2: target prepares (mig_begin).
	bctx, cancel := context.WithTimeout(ctx, s.cfg.WriteTimeout)
	resp, err := r.Call(bctx, targetPeer, &Request{
		Op:      OpMigBegin,
		Session: &id,
		BlobRef: bundleRef,
		Epoch:   newEpoch,
		Peer:    s.localPeer,
	})
	cancel()
	if err != nil {
		return Retryable(err)
	}
	if !resp.OK {
		return fmt.Errorf("migration target rejected snapshot: %s", resp.Error)
	}

	// Phase 3: old home commits the pointer change. We ARE the old home;
	// update record + append home event directly (equivalent to handling
	// our own mig_commit).
	lock := s.sessionLock(id)
	lock.Lock()
	fresh, _, _ := s.store.LoadRecord(ctx, id)
	last, _, _ := s.store.LastEvent(ctx, id)
	ev := SessionEvent{
		Session:   id,
		Epoch:     newEpoch,
		Seq:       fresh.Seq + 1,
		PrevHash:  last.Hash,
		Op:        EventOp{Kind: EventHome, NewHomePeer: targetPeer, NewEpoch: newEpoch},
		Author:    s.localPeer,
		HomePeer:  s.localPeer,
		CreatedAt: time.Now(),
	}
	_ = ev.ComputeHash()
	_ = s.store.AppendEvent(ctx, ev)
	fresh.HomePeer = targetPeer
	fresh.Epoch = newEpoch
	fresh.Seq = ev.Seq
	fresh.UpdatedAt = time.Now()
	_ = s.store.SaveRecord(ctx, fresh)
	lock.Unlock()
	log.Printf("sessionhome: migrated %s to %s epoch=%d", id, targetPeer, newEpoch)
	return nil
}
