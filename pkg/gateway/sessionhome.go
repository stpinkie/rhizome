package gateway

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/stpinkie/rhizome/pkg/sessionhome"
)

var errSessionNotFound = errors.New("session not found")

// activeSessionHome holds the daemon's session-home service so HTTP
// handlers can serve session state without changing RunWithMesh's
// signature (same pattern as activeSwarm).
var activeSessionHome atomic.Pointer[sessionhome.Service]

// SetSessionHomeService registers the daemon's session-home service (nil
// clears it). Called by the daemon before the gateway serves.
func SetSessionHomeService(s *sessionhome.Service) {
	activeSessionHome.Store(s)
}

func currentSessionHome() *sessionhome.Service {
	return activeSessionHome.Load()
}

// networkSessionHomeHandler serves session-home status and administration:
//
//	GET  /network/session-home                      — status + session list
//	GET  /network/session-home/session?agent=&key=  — home record + replica state
//	GET  /network/session-home/session/messages?agent=&key= — fresh history+summary
//	GET  /network/session-home/events?agent=&key=&since= — event tail
//	POST /network/session-home/session/delete       — {agent, key}
//	POST /network/session-home/session/migrate      — {agent, key, target}
//	POST /network/session-home/session/snapshot     — {agent, key}
type networkSessionHomeHandler struct {
	authToken string
}

func newNetworkSessionHomeHandler(authToken string) http.Handler {
	return &networkSessionHomeHandler{authToken: authToken}
}

func (h *networkSessionHomeHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.authToken == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	given := extractBearerToken(r.Header.Get("Authorization"))
	if given == "" || subtle.ConstantTimeCompare([]byte(given), []byte(h.authToken)) != 1 {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}

	svc := currentSessionHome()
	if svc == nil || !svc.Enabled() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "session home is not enabled",
		})
		return
	}

	sub := strings.TrimPrefix(r.URL.Path, "/network/session-home")
	switch {
	case sub == "" || sub == "/":
		if r.Method != http.MethodGet {
			writeJSON(
				w,
				http.StatusMethodNotAllowed,
				map[string]string{"error": "method not allowed"},
			)
			return
		}
		h.status(w, r)
	case sub == "/session" && r.Method == http.MethodGet:
		h.detail(w, r)
	case sub == "/session/messages" && r.Method == http.MethodGet:
		h.messages(w, r)
	case sub == "/events" && r.Method == http.MethodGet:
		h.events(w, r)
	case sub == "/session/delete" && r.Method == http.MethodPost:
		h.delete(w, r)
	case sub == "/session/migrate" && r.Method == http.MethodPost:
		h.migrate(w, r)
	case sub == "/session/snapshot" && r.Method == http.MethodPost:
		h.snapshot(w, r)
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown sub-resource"})
	}
}

// sessionIDFromQuery resolves agent+key query params. agent may be empty —
// resolveSessionID then matches the key across known session records.
func sessionIDFromQuery(r *http.Request) (sessionhome.SessionID, bool) {
	agent := strings.TrimSpace(r.URL.Query().Get("agent"))
	key := strings.TrimSpace(r.URL.Query().Get("key"))
	if key == "" {
		return sessionhome.SessionID{}, false
	}
	return sessionhome.SessionID{AgentID: agent, SessionKey: key}, true
}

// resolveSessionID fills in the agent id when the caller only supplied a
// session key by matching against recorded sessions.
func resolveSessionID(
	ctx context.Context,
	svc *sessionhome.Service,
	id sessionhome.SessionID,
) (sessionhome.SessionID, error) {
	if id.AgentID != "" {
		return id, nil
	}
	ids, err := svc.Store().ListSessions(ctx)
	if err != nil {
		return id, err
	}
	for _, cand := range ids {
		if cand.SessionKey == id.SessionKey {
			return cand, nil
		}
	}
	return id, errSessionNotFound
}

func writeSessionError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	if sessionhome.IsRetryable(err) {
		status = http.StatusServiceUnavailable
	}
	writeJSON(
		w,
		status,
		map[string]string{
			"error":     err.Error(),
			"retryable": strconv.FormatBool(sessionhome.IsRetryable(err)),
		},
	)
}

func (h *networkSessionHomeHandler) status(w http.ResponseWriter, r *http.Request) {
	svc := currentSessionHome()
	ctx := r.Context()
	ids, err := svc.Store().ListSessions(ctx)
	if err != nil {
		writeSessionError(w, err)
		return
	}
	type sessionView struct {
		sessionhome.HomeRecord
		IsHome bool   `json:"is_home"`
		Health string `json:"health,omitempty"`
	}
	out := make([]sessionView, 0, len(ids))
	for _, id := range ids {
		rec, ok, err := svc.Store().LoadRecord(ctx, id)
		if err != nil || !ok {
			continue
		}
		v := sessionView{HomeRecord: rec, IsHome: rec.HomePeer == svc.LocalPeer()}
		if herr := svc.Health(id); herr != nil {
			v.Health = herr.Error()
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":    true,
		"local_peer": svc.LocalPeer(),
		"sessions":   out,
	})
}

func (h *networkSessionHomeHandler) detail(w http.ResponseWriter, r *http.Request) {
	svc := currentSessionHome()
	id, ok := sessionIDFromQuery(r)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "key is required"})
		return
	}
	ctx := r.Context()
	id, err := resolveSessionID(ctx, svc, id)
	if err != nil {
		if errors.Is(err, errSessionNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown session"})
			return
		}
		writeSessionError(w, err)
		return
	}
	rec, found, err := svc.Store().LoadRecord(ctx, id)
	if err != nil {
		writeSessionError(w, err)
		return
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown session"})
		return
	}
	st, hasReplica, err := svc.Store().LoadReplicaState(ctx, id, svc.LocalPeer())
	if err != nil {
		writeSessionError(w, err)
		return
	}
	resp := map[string]any{
		"record":        rec,
		"is_home":       rec.HomePeer == svc.LocalPeer(),
		"replica":       hasReplica,
		"replica_state": st,
	}
	if herr := svc.Health(id); herr != nil {
		resp["health"] = herr.Error()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *networkSessionHomeHandler) messages(w http.ResponseWriter, r *http.Request) {
	svc := currentSessionHome()
	id, ok := sessionIDFromQuery(r)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "key is required"})
		return
	}
	id, err := resolveSessionID(r.Context(), svc, id)
	if err != nil {
		if errors.Is(err, errSessionNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown session"})
			return
		}
		writeSessionError(w, err)
		return
	}
	history, summary, err := svc.History(r.Context(), id)
	if err != nil {
		writeSessionError(w, err)
		return
	}
	rec, _, _ := svc.Store().LoadRecord(r.Context(), id)
	writeJSON(w, http.StatusOK, map[string]any{
		"session": id,
		"record":  rec,
		"history": history,
		"summary": summary,
	})
}

func (h *networkSessionHomeHandler) events(w http.ResponseWriter, r *http.Request) {
	svc := currentSessionHome()
	id, ok := sessionIDFromQuery(r)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "key is required"})
		return
	}
	id, err := resolveSessionID(r.Context(), svc, id)
	if err != nil {
		if errors.Is(err, errSessionNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown session"})
			return
		}
		writeSessionError(w, err)
		return
	}
	since := uint64(0)
	if v := r.URL.Query().Get("since"); v != "" {
		if n, err := strconv.ParseUint(v, 10, 64); err == nil {
			since = n
		}
	}
	limit := 256
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 4096 {
			limit = n
		}
	}
	events, err := svc.Store().EventsSince(r.Context(), id, since, limit)
	if err != nil {
		writeSessionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

func (h *networkSessionHomeHandler) delete(w http.ResponseWriter, r *http.Request) {
	svc := currentSessionHome()
	var req struct {
		Agent string `json:"agent"`
		Key   string `json:"key"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if strings.TrimSpace(req.Key) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "key is required"})
		return
	}
	id := sessionhome.SessionID{AgentID: strings.TrimSpace(req.Agent), SessionKey: req.Key}
	id, err := resolveSessionID(r.Context(), svc, id)
	if err != nil {
		if errors.Is(err, errSessionNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown session"})
			return
		}
		writeSessionError(w, err)
		return
	}
	if err := svc.DeleteSession(r.Context(), id); err != nil {
		writeSessionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (h *networkSessionHomeHandler) migrate(w http.ResponseWriter, r *http.Request) {
	svc := currentSessionHome()
	var req struct {
		Agent  string `json:"agent"`
		Key    string `json:"key"`
		Target string `json:"target"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if strings.TrimSpace(req.Key) == "" || strings.TrimSpace(req.Target) == "" {
		writeJSON(
			w,
			http.StatusBadRequest,
			map[string]string{"error": "key and target are required"},
		)
		return
	}
	id := sessionhome.SessionID{AgentID: strings.TrimSpace(req.Agent), SessionKey: req.Key}
	id, err := resolveSessionID(r.Context(), svc, id)
	if err != nil {
		if errors.Is(err, errSessionNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown session"})
			return
		}
		writeSessionError(w, err)
		return
	}
	if err := svc.Migrate(r.Context(), id, req.Target); err != nil {
		writeSessionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"migrated": true, "target": req.Target})
}

func (h *networkSessionHomeHandler) snapshot(w http.ResponseWriter, r *http.Request) {
	svc := currentSessionHome()
	var req struct {
		Agent string `json:"agent"`
		Key   string `json:"key"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if strings.TrimSpace(req.Key) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "key is required"})
		return
	}
	id := sessionhome.SessionID{AgentID: strings.TrimSpace(req.Agent), SessionKey: req.Key}
	id, err := resolveSessionID(r.Context(), svc, id)
	if err != nil {
		if errors.Is(err, errSessionNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown session"})
			return
		}
		writeSessionError(w, err)
		return
	}
	ref, err := svc.SnapshotNow(r.Context(), id)
	if err != nil {
		writeSessionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"snapshot_ref": ref})
}
