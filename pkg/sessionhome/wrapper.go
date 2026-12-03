package sessionhome

import (
	"context"
	"encoding/json"
	"log"

	"github.com/stpinkie/rhizome/pkg/providers"
	"github.com/stpinkie/rhizome/pkg/session"
)

// store is the SessionStore decorator installed by Service.WrapStore. It
// preserves the fire-and-forget write contract of session.SessionStore
// while routing every mutation through the pinned home peer.
type store struct {
	svc     *Service
	agentID string
	local   session.SessionStore
}

func (w *store) id(key string) SessionID {
	return SessionID{AgentID: w.agentID, SessionKey: key}
}

func (w *store) submit(ctx context.Context, key string, op EventOp) {
	if w.svc == nil || !w.svc.Enabled() {
		return
	}
	if _, err := w.svc.submitWrite(ctx, w.id(key), op); err != nil {
		log.Printf("sessionhome: write %s for %s: %v", op.Kind, w.id(key), err)
	}
}

func (w *store) AddMessage(sessionKey, role, content string) {
	w.submit(context.Background(), sessionKey, EventOp{Kind: EventMessage, Role: role, Content: content})
}

func (w *store) AddFullMessage(sessionKey string, msg providers.Message) {
	m := msg
	w.submit(context.Background(), sessionKey, EventOp{Kind: EventMessage, Message: &m})
}

func (w *store) SetSummary(sessionKey, summary string) {
	w.submit(context.Background(), sessionKey, EventOp{Kind: EventSummary, Summary: summary})
}

func (w *store) SetHistory(sessionKey string, history []providers.Message) {
	w.submit(context.Background(), sessionKey, EventOp{Kind: EventHistory, History: history})
}

func (w *store) TruncateHistory(sessionKey string, keepLast int) {
	w.submit(context.Background(), sessionKey, EventOp{Kind: EventTruncate, KeepLast: keepLast})
}

// Save persists pending state. At the home this compacts the local store
// and appends a save marker event; on a replica it confirms the home has
// the writes then compacts locally. Remote failures are returned so the
// agent loop can surface them.
func (w *store) Save(key string) error {
	if w.svc == nil || !w.svc.Enabled() {
		return w.local.Save(key)
	}
	ctx, cancel := context.WithTimeout(context.Background(), w.svc.cfg.WriteTimeout)
	defer cancel()
	id := w.id(key)
	rec, err := w.svc.HomeFor(ctx, id)
	if err != nil {
		return err
	}
	if !w.svc.isHome(rec) {
		if _, err := w.svc.submitWrite(ctx, id, EventOp{Kind: EventSave}); err != nil {
			return err
		}
	}
	if err := w.local.Save(key); err != nil {
		return err
	}
	if w.svc.isHome(rec) {
		// Append a save marker so replicas can observe the durable point.
		if _, err := w.svc.appendLocalEvent(ctx, rec, EventOp{Kind: EventSave}, w.svc.localPeer); err != nil {
			return err
		}
	}
	return nil
}

// Delete removes the session at home and locally when the underlying store
// supports deletion.
func (w *store) Delete(key string) error {
	if w.svc == nil || !w.svc.Enabled() {
		if d, ok := w.local.(sessionDeleter); ok {
			return d.Delete(key)
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), w.svc.cfg.WriteTimeout)
	defer cancel()
	id := w.id(key)
	rec, err := w.svc.HomeFor(ctx, id)
	if err != nil {
		return err
	}
	if !w.svc.isHome(rec) {
		if _, err := w.svc.submitWrite(ctx, id, EventOp{Kind: EventDelete}); err != nil {
			return err
		}
	}
	if d, ok := w.local.(sessionDeleter); ok {
		return d.Delete(key)
	}
	return nil
}

// GetHistory serves the local replica after a freshness check. When the
// home is unreachable and the replica is stale it returns an empty slice;
// callers that need the error should use GetHistoryContext.
func (w *store) GetHistory(key string) []providers.Message {
	msgs, err := w.GetHistoryContext(context.Background(), key)
	if err != nil {
		return []providers.Message{}
	}
	return msgs
}

// GetHistoryContext is the error-returning read used by turn-critical
// paths. It fails with ErrRetryable when freshness cannot be established.
func (w *store) GetHistoryContext(ctx context.Context, key string) ([]providers.Message, error) {
	if w.svc != nil && w.svc.Enabled() {
		if err := w.svc.EnsureFresh(ctx, w.id(key)); err != nil {
			return nil, err
		}
	}
	return w.local.GetHistory(key), nil
}

func (w *store) GetSummary(key string) string {
	summary, err := w.GetSummaryContext(context.Background(), key)
	if err != nil {
		return ""
	}
	return summary
}

// GetSummaryContext is the error-returning summary read.
func (w *store) GetSummaryContext(ctx context.Context, key string) (string, error) {
	if w.svc != nil && w.svc.Enabled() {
		if err := w.svc.EnsureFresh(ctx, w.id(key)); err != nil {
			return "", err
		}
	}
	return w.local.GetSummary(key), nil
}

func (w *store) ListSessions() []string { return w.local.ListSessions() }

func (w *store) Close() error { return w.local.Close() }

// EnsureSessionMetadata delegates alias/scope metadata to the local store
// when it supports structured metadata, then records a metadata event so
// the home and other replicas converge.
func (w *store) EnsureSessionMetadata(sessionKey string, scope *session.SessionScope, aliases []string) {
	if ms, ok := w.local.(session.MetadataAwareSessionStore); ok {
		ms.EnsureSessionMetadata(sessionKey, scope, aliases)
	}
	if w.svc == nil || !w.svc.Enabled() {
		return
	}
	var raw []byte
	if scope != nil {
		if data, err := json.Marshal(scope); err == nil {
			raw = data
		}
	}
	w.submit(context.Background(), sessionKey, EventOp{Kind: EventMetadata, Scope: raw, Aliases: aliases})
}

// ResolveSessionKey delegates alias resolution to the local store.
func (w *store) ResolveSessionKey(sessionKey string) string {
	if ms, ok := w.local.(session.MetadataAwareSessionStore); ok {
		return ms.ResolveSessionKey(sessionKey)
	}
	return sessionKey
}

// GetSessionScope delegates scope reads to the local store.
func (w *store) GetSessionScope(sessionKey string) *session.SessionScope {
	if ms, ok := w.local.(session.MetadataAwareSessionStore); ok {
		return ms.GetSessionScope(sessionKey)
	}
	return nil
}
