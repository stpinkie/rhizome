package sessionhome

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stpinkie/rhizome/pkg/providers"
	"github.com/stpinkie/rhizome/pkg/session"
)

func testID() SessionID {
	return SessionID{AgentID: "agent-a", SessionKey: "sess-1"}
}

func TestStoreRecordRoundTrip(t *testing.T) {
	dir := t.TempDir()
	st, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	ctx := context.Background()
	id := testID()

	_, ok, err := st.LoadRecord(ctx, id)
	if err != nil || ok {
		t.Fatalf("expected no record, got ok=%v err=%v", ok, err)
	}

	rec := HomeRecord{
		Session:   id,
		HomePeer:  "peer-home",
		Epoch:     2,
		Seq:       7,
		UpdatedAt: time.Now(),
		Replicas:  []string{"peer-b"},
	}
	if err := st.SaveRecord(ctx, rec); err != nil {
		t.Fatalf("SaveRecord: %v", err)
	}
	got, ok, err := st.LoadRecord(ctx, id)
	if err != nil || !ok {
		t.Fatalf("LoadRecord: ok=%v err=%v", ok, err)
	}
	if got.HomePeer != "peer-home" || got.Epoch != 2 || got.Seq != 7 {
		t.Fatalf("record mismatch: %+v", got)
	}
	if len(got.Replicas) != 1 || got.Replicas[0] != "peer-b" {
		t.Fatalf("replicas mismatch: %+v", got.Replicas)
	}

	ids, err := st.ListSessions(ctx)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(ids) != 1 || ids[0] != id {
		t.Fatalf("ListSessions = %v", ids)
	}

	if err := st.DeleteRecord(ctx, id); err != nil {
		t.Fatalf("DeleteRecord: %v", err)
	}
	if _, ok, _ := st.LoadRecord(ctx, id); ok {
		t.Fatal("record still present after delete")
	}
}

func TestStoreEvents(t *testing.T) {
	dir := t.TempDir()
	st, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	ctx := context.Background()
	id := testID()

	for i := uint64(1); i <= 5; i++ {
		ev := SessionEvent{
			Session: id, Epoch: 1, Seq: i, Author: "peer-a", HomePeer: "peer-a",
			Op:        EventOp{Kind: EventMessage, Role: "user", Content: "m"},
			CreatedAt: time.Now(),
		}
		if err := ev.ComputeHash(); err != nil {
			t.Fatalf("ComputeHash: %v", err)
		}
		if err := st.AppendEvent(ctx, ev); err != nil {
			t.Fatalf("AppendEvent %d: %v", i, err)
		}
	}

	all, err := st.EventsSince(ctx, id, 0, 0)
	if err != nil {
		t.Fatalf("EventsSince: %v", err)
	}
	if len(all) != 5 {
		t.Fatalf("expected 5 events, got %d", len(all))
	}
	for i, ev := range all {
		if ev.Seq != uint64(i+1) {
			t.Fatalf("event %d seq = %d", i, ev.Seq)
		}
	}

	tail, err := st.EventsSince(ctx, id, 3, 0)
	if err != nil {
		t.Fatalf("EventsSince tail: %v", err)
	}
	if len(tail) != 2 || tail[0].Seq != 4 {
		t.Fatalf("tail = %+v", tail)
	}

	limited, err := st.EventsSince(ctx, id, 0, 2)
	if err != nil {
		t.Fatalf("EventsSince limit: %v", err)
	}
	if len(limited) != 2 {
		t.Fatalf("limited = %d events", len(limited))
	}

	last, found, err := st.LastEvent(ctx, id)
	if err != nil || !found {
		t.Fatalf("LastEvent: found=%v err=%v", found, err)
	}
	if last.Seq != 5 {
		t.Fatalf("last seq = %d", last.Seq)
	}

	if err := st.TruncateEvents(ctx, id, 2); err != nil {
		t.Fatalf("TruncateEvents: %v", err)
	}
	all, err = st.EventsSince(ctx, id, 0, 0)
	if err != nil {
		t.Fatalf("EventsSince after truncate: %v", err)
	}
	if len(all) != 2 || all[0].Seq != 4 {
		t.Fatalf("after truncate = %+v", all)
	}
}

func TestStoreReplicaState(t *testing.T) {
	dir := t.TempDir()
	st, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	ctx := context.Background()
	id := testID()

	if _, ok, err := st.LoadReplicaState(ctx, id, "peer-b"); err != nil || ok {
		t.Fatalf("expected no replica state, ok=%v err=%v", ok, err)
	}

	want := ReplicaState{
		Session:   id,
		Peer:      "peer-b",
		Seq:       42,
		Epoch:     3,
		UpdatedAt: time.Now(),
	}
	if err := st.SaveReplicaState(ctx, want); err != nil {
		t.Fatalf("SaveReplicaState: %v", err)
	}
	got, ok, err := st.LoadReplicaState(ctx, id, "peer-b")
	if err != nil || !ok {
		t.Fatalf("LoadReplicaState: ok=%v err=%v", ok, err)
	}
	if got.Seq != 42 || got.Epoch != 3 || got.Peer != "peer-b" {
		t.Fatalf("replica state mismatch: %+v", got)
	}
	// Different peer must not collide.
	if _, ok, _ := st.LoadReplicaState(ctx, id, "peer-c"); ok {
		t.Fatal("replica state leaked across peers")
	}
}

func TestEventHashChain(t *testing.T) {
	ev := SessionEvent{
		Session: testID(), Epoch: 1, Seq: 1, Author: "peer-a", HomePeer: "peer-a",
		Op:        EventOp{Kind: EventMessage, Role: "user", Content: "hello"},
		CreatedAt: time.Now(),
	}
	if err := ev.ComputeHash(); err != nil {
		t.Fatalf("ComputeHash: %v", err)
	}
	if !ev.VerifyHash() {
		t.Fatal("VerifyHash failed on fresh event")
	}

	// Tampering with the payload must break verification.
	ev.Op.Content = "tampered"
	if ev.VerifyHash() {
		t.Fatal("VerifyHash passed after payload mutation")
	}

	// Empty hash never verifies.
	ev2 := ev
	ev2.Hash = ""
	if ev2.VerifyHash() {
		t.Fatal("empty hash verified")
	}
}

// fakeStore is an in-memory SessionStore for service tests.
type fakeStore struct {
	history []providers.Message
	summary string
	deleted []string
}

func (f *fakeStore) AddMessage(key, role, content string) {
	f.history = append(f.history, providers.Message{Role: role, Content: content})
}

func (f *fakeStore) AddFullMessage(key string, msg providers.Message) {
	f.history = append(f.history, msg)
}
func (f *fakeStore) GetHistory(key string) []providers.Message { return f.history }
func (f *fakeStore) GetSummary(key string) string              { return f.summary }
func (f *fakeStore) SetSummary(key, summary string)            { f.summary = summary }
func (f *fakeStore) SetHistory(key string, history []providers.Message) {
	f.history = history
}

func (f *fakeStore) TruncateHistory(key string, keepLast int) {
	if keepLast >= len(f.history) {
		return
	}
	f.history = f.history[len(f.history)-keepLast:]
}
func (f *fakeStore) Save(key string) error  { return nil }
func (f *fakeStore) ListSessions() []string { return []string{"sess-1"} }
func (f *fakeStore) Close() error           { return nil }
func (f *fakeStore) Delete(key string) error {
	f.deleted = append(f.deleted, key)
	f.history = nil
	f.summary = ""
	return nil
}

func newTestService(t *testing.T, remote Remote) (*Service, *fakeStore) {
	t.Helper()
	cfg := DefaultConfig()
	svc, err := NewService(cfg, t.TempDir(), "peer-a", remote)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	local := &fakeStore{}
	svc.WrapStore("agent-a", local)
	return svc, local
}

func TestServiceLocalHomeWrite(t *testing.T) {
	svc, local := newTestService(t, nil)
	wrapped := svc.WrapStore("agent-a", local)
	id := testID()

	wrapped.AddMessage(id.SessionKey, "user", "hello")

	ctx := context.Background()
	rec, _, err := svc.Store().LoadRecord(ctx, id)
	if err != nil {
		t.Fatalf("LoadRecord: %v", err)
	}
	if rec.HomePeer != "peer-a" || rec.Seq != 1 {
		t.Fatalf("record = %+v", rec)
	}
	if len(local.history) != 1 || local.history[0].Content != "hello" {
		t.Fatalf("local history = %+v", local.history)
	}

	events, err := svc.Store().EventsSince(ctx, id, 0, 0)
	if err != nil {
		t.Fatalf("EventsSince: %v", err)
	}
	if len(events) != 1 || !events[0].VerifyHash() {
		t.Fatalf("events = %+v", events)
	}
	if events[0].Op.Kind != EventMessage {
		t.Fatalf("event op = %v", events[0].Op.Kind)
	}

	// Freshness check is a no-op for the local home.
	if err := svc.EnsureFresh(ctx, id); err != nil {
		t.Fatalf("EnsureFresh: %v", err)
	}
	msgs, _, err := svc.History(ctx, id)
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("History len = %d", len(msgs))
	}
}

func TestServiceRemoteHomeStaleReadRetryable(t *testing.T) {
	svc, _ := newTestService(t, nil)
	ctx := context.Background()
	id := testID()

	// Pin the session to a remote home with no replica cursor and no
	// transport — reads must fail retryably, not silently serve stale data.
	rec := HomeRecord{
		Session:   id,
		HomePeer:  "peer-remote",
		Epoch:     1,
		Seq:       9,
		UpdatedAt: time.Now(),
	}
	if err := svc.Store().SaveRecord(ctx, rec); err != nil {
		t.Fatalf("SaveRecord: %v", err)
	}

	err := svc.EnsureFresh(ctx, id)
	if err == nil || !IsRetryable(err) {
		t.Fatalf("EnsureFresh err = %v, want retryable", err)
	}
	if svc.Health(id) == nil {
		t.Fatal("expected health error recorded")
	}
}

func TestServiceRemoteHomeCatchUp(t *testing.T) {
	// Fake transport that answers events queries with a signed tail and
	// accepts writes.
	remote := &fakeRemote{peer: "peer-b"}
	svc, local := newTestService(t, remote)
	ctx := context.Background()
	id := testID()

	// Remote home produces one message event.
	ev := SessionEvent{
		Session: id, Epoch: 1, Seq: 3, Author: "peer-b", HomePeer: "peer-b",
		Op:        EventOp{Kind: EventMessage, Role: "user", Content: "remote hi"},
		CreatedAt: time.Now(),
	}
	if err := ev.ComputeHash(); err != nil {
		t.Fatalf("ComputeHash: %v", err)
	}
	remote.events = []SessionEvent{ev}
	remote.record = &HomeRecord{Session: id, HomePeer: "peer-b", Epoch: 1, Seq: 3, UpdatedAt: time.Now()}
	// Pin the session to the remote home so EnsureFresh takes the replica path.
	if err := svc.Store().SaveRecord(ctx, *remote.record); err != nil {
		t.Fatalf("SaveRecord: %v", err)
	}

	if err := svc.EnsureFresh(ctx, id); err != nil {
		t.Fatalf("EnsureFresh: %v", err)
	}
	if len(local.history) != 1 || local.history[0].Content != "remote hi" {
		t.Fatalf("local history = %+v", local.history)
	}
	st, ok, err := svc.Store().LoadReplicaState(ctx, id, "peer-a")
	if err != nil || !ok || st.Seq != 3 {
		t.Fatalf("replica state = %+v ok=%v err=%v", st, ok, err)
	}

	// Second EnsureFresh is a no-op (cursor already current).
	remote.calls = 0
	if err := svc.EnsureFresh(ctx, id); err != nil {
		t.Fatalf("EnsureFresh 2: %v", err)
	}
	if remote.calls != 0 {
		t.Fatalf("expected no remote call, got %d", remote.calls)
	}
}

func TestServiceWrappedSaveAndDelete(t *testing.T) {
	svc, local := newTestService(t, nil)
	wrapped := svc.WrapStore("agent-a", local)
	id := testID()

	wrapped.AddMessage(id.SessionKey, "user", "hi")
	if err := wrapped.Save(id.SessionKey); err != nil {
		t.Fatalf("Save: %v", err)
	}
	events, _ := svc.Store().EventsSince(context.Background(), id, 0, 0)
	if len(events) != 2 || events[1].Op.Kind != EventSave {
		t.Fatalf("events after save = %+v", events)
	}

	d, ok := wrapped.(sessionDeleter)
	if !ok {
		t.Fatal("wrapped store lacks Delete")
	}
	if err := d.Delete(id.SessionKey); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if len(local.deleted) != 1 || local.deleted[0] != id.SessionKey {
		t.Fatalf("deleted = %v", local.deleted)
	}
}

type fakeRemote struct {
	peer   string
	events []SessionEvent
	record *HomeRecord
	calls  int
}

func (f *fakeRemote) PeerID() string { return "peer-a" }

func (f *fakeRemote) Call(_ context.Context, peerID string, req *Request) (*Response, error) {
	f.calls++
	if peerID != f.peer {
		return nil, errors.New("wrong peer")
	}
	switch req.Op {
	case OpEvents:
		return &Response{OK: true, Events: f.events}, nil
	case OpWrite:
		if req.Session == nil || req.Op_ == nil {
			return &Response{OK: false, Error: "missing fields"}, nil
		}
		ev := SessionEvent{
			Session: *req.Session, Epoch: 1, Seq: 1, Author: f.peer, HomePeer: f.peer,
			Op: *req.Op_, CreatedAt: time.Now(),
		}
		if err := ev.ComputeHash(); err != nil {
			return nil, err
		}
		return &Response{OK: true, Event: &ev}, nil
	}
	return &Response{OK: false, Error: "unknown op"}, nil
}

func (f *fakeRemote) PutBlob(_ context.Context, _ string, _ []byte, _ string) (string, error) {
	return "", errors.New("not implemented")
}

func (f *fakeRemote) FetchBlob(_ context.Context, _ string) ([]byte, error) {
	return nil, errors.New("not implemented")
}

var (
	_ session.SessionStore = (*fakeStore)(nil)
	_ Remote               = (*fakeRemote)(nil)
)

func pushEvent(t *testing.T, id SessionID, seq uint64, prev, content string) SessionEvent {
	t.Helper()
	ev := SessionEvent{
		Session: id, Epoch: 1, Seq: seq, PrevHash: prev,
		Author: "peer-b", HomePeer: "peer-b",
		Op:        EventOp{Kind: EventMessage, Role: "user", Content: content},
		CreatedAt: time.Now(),
	}
	if err := ev.ComputeHash(); err != nil {
		t.Fatal(err)
	}
	return ev
}

func TestServicePushAppliesInOrder(t *testing.T) {
	svc, local := newTestService(t, nil)
	ctx := context.Background()
	id := testID()

	ev1 := pushEvent(t, id, 1, "", "first")
	resp := svc.HandleRequest(ctx, "peer-b", &Request{Op: OpPush, Session: &id, Event: &ev1})
	if !resp.OK {
		t.Fatalf("push 1 rejected: %s", resp.Error)
	}
	ev2 := pushEvent(t, id, 2, ev1.Hash, "second")
	resp = svc.HandleRequest(ctx, "peer-b", &Request{Op: OpPush, Session: &id, Event: &ev2})
	if !resp.OK {
		t.Fatalf("push 2 rejected: %s", resp.Error)
	}
	if len(local.history) != 2 {
		t.Fatalf("history len = %d, want 2", len(local.history))
	}
	st, ok, err := svc.Store().LoadReplicaState(ctx, id, "peer-a")
	if err != nil || !ok || st.Seq != 2 {
		t.Fatalf("replica state = %+v ok=%v err=%v", st, ok, err)
	}

	// Duplicate push is a no-op, not an error.
	resp = svc.HandleRequest(ctx, "peer-b", &Request{Op: OpPush, Session: &id, Event: &ev2})
	if !resp.OK {
		t.Fatalf("dup push rejected: %s", resp.Error)
	}

	// Gap (seq 4 after 2) is retryable — pull path must catch up.
	ev4 := pushEvent(t, id, 4, "x", "gap")
	resp = svc.HandleRequest(ctx, "peer-b", &Request{Op: OpPush, Session: &id, Event: &ev4})
	if resp.OK || !resp.Retryable {
		t.Fatalf("gap push = %+v, want retryable failure", resp)
	}

	// Tampered hash is a hard failure.
	ev3 := pushEvent(t, id, 3, ev2.Hash, "third")
	ev3.Op.Content = "tampered"
	resp = svc.HandleRequest(ctx, "peer-b", &Request{Op: OpPush, Session: &id, Event: &ev3})
	if resp.OK {
		t.Fatal("tampered push accepted")
	}
}
