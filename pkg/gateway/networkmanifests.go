package gateway

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"os"
	"time"

	"github.com/stpinkie/rhizome/pkg/rhizome/agentmanifest"
	"github.com/stpinkie/rhizome/pkg/rhizome/mesh"
)

// manifestItem is a manifest plus its lifecycle state and origin scope.
type manifestItem struct {
	agentmanifest.Manifest
	State string `json:"state"`
	Local bool   `json:"local,omitempty"`
}

// networkManifestsHandler serves agent-manifest inspection and revocation.
//
//	GET  /network/manifests?agent=<id>&peer=<id>&state=live|expired|revoked
//	POST /network/manifests/revoke        {"agent_id": "..."}
//	POST /network/manifests/verify        {"agent_id","peer_id"} | {"path"}
type networkManifestsHandler struct {
	mesh        *mesh.Mesh
	authToken   string
	manifestDir string
}

func newNetworkManifestsHandler(
	m *mesh.Mesh,
	authToken, manifestDir string,
) http.Handler {
	return &networkManifestsHandler{
		mesh:        m,
		authToken:   authToken,
		manifestDir: manifestDir,
	}
}

func (h *networkManifestsHandler) authorize(r *http.Request) bool {
	if h.authToken == "" {
		return false
	}
	given := extractBearerToken(r.Header.Get("Authorization"))
	return given != "" && subtle.ConstantTimeCompare([]byte(given), []byte(h.authToken)) == 1
}

func (h *networkManifestsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.authorize(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	if h.mesh == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "mesh disabled"})
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/network/manifests":
		h.list(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/network/manifests/revoke":
		h.revoke(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/network/manifests/verify":
		h.verify(w, r)
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	}
}

// collect returns every known manifest — local persisted plus received —
// classified by lifecycle state.
func (h *networkManifestsHandler) collect() []manifestItem {
	local := agentmanifest.LoadAllStates(h.manifestDir)
	received := h.mesh.ReceivedAgentManifests()
	out := make([]manifestItem, 0, len(local)+len(received))
	for _, s := range local {
		out = append(out, manifestItem{Manifest: s.Manifest, State: s.State, Local: true})
	}

	ingested := h.mesh.ReceivedRevocations()
	now := time.Now()
	for _, mf := range received {
		state := agentmanifest.StateLive
		if mf.ExpiresAt != nil && !mf.ExpiresAt.After(now) {
			state = agentmanifest.StateExpired
		} else if tomb, ok := ingested[manifestLifecycleKey(mf.PeerID, mf.AgentID)]; ok &&
			tomb.Revision >= mf.Revision {
			state = agentmanifest.StateRevoked
		}
		out = append(out, manifestItem{Manifest: mf, State: state})
	}
	return out
}

// manifestLifecycleKey mirrors mesh.manifestLifecycleKey for gateway-side
// classification of received manifests.
func manifestLifecycleKey(peerID, agentID string) string {
	return peerID + "|" + agentID
}

func (h *networkManifestsHandler) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	agentFilter, peerFilter, stateFilter := q.Get("agent"), q.Get("peer"), q.Get("state")

	items := h.collect()
	out := make([]manifestItem, 0, len(items))
	for _, it := range items {
		if agentFilter != "" && it.AgentID != agentFilter {
			continue
		}
		if peerFilter != "" && it.PeerID != peerFilter {
			continue
		}
		if stateFilter != "" && it.State != stateFilter {
			continue
		}
		out = append(out, it)
	}
	writeJSON(w, http.StatusOK, map[string]any{"manifests": out, "count": len(out)})
}

func (h *networkManifestsHandler) revoke(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AgentID string `json:"agent_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil ||
		req.AgentID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "agent_id required"})
		return
	}
	if !agentmanifest.ValidAgentID(req.AgentID) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid agent_id"})
		return
	}

	// The tombstone must retire at least the highest revision visible on
	// disk — the revision store can lag if state was reset.
	revision := h.mesh.CurrentManifestRevision(req.AgentID)
	for _, s := range agentmanifest.LoadAllStates(h.manifestDir) {
		if s.AgentID == req.AgentID && s.Revision > revision {
			revision = s.Revision
		}
	}

	tomb, err := h.mesh.SignManifestRevocation(req.AgentID, revision)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if err := tomb.SaveTo(h.manifestDir); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	// Re-announce promptly so connected peers learn the tombstone; the
	// manifest source also stops emitting the agent's manifest.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	h.mesh.Advertise(ctx)

	writeJSON(w, http.StatusOK, map[string]any{"revocation": tomb})
}

func (h *networkManifestsHandler) verify(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AgentID string `json:"agent_id"`
		PeerID  string `json:"peer_id"`
		Path    string `json:"path"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}

	var mf agentmanifest.Manifest
	var state string
	local := false

	switch {
	case req.Path != "":
		//nolint:gosec // G304: operator-supplied path on the daemon's own host.
		data, err := os.ReadFile(req.Path)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := json.Unmarshal(data, &mf); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "not a manifest document"})
			return
		}
		state = agentmanifest.StateLive
		if mf.ExpiresAt != nil && !mf.ExpiresAt.After(time.Now()) {
			state = agentmanifest.StateExpired
		}
		for _, s := range agentmanifest.LoadAllStates(h.manifestDir) {
			if s.Fingerprint() == mf.Fingerprint() {
				state, local = s.State, true
				break
			}
		}
	case req.AgentID != "":
		for _, it := range h.collect() {
			if it.AgentID == req.AgentID && (req.PeerID == "" || it.PeerID == req.PeerID) {
				mf, state, local = it.Manifest, it.State, it.Local
				break
			}
		}
		if mf.AgentID == "" {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "manifest not found"})
			return
		}
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "agent_id or path required"})
		return
	}

	key, ok := h.mesh.PeerManifestKey(mf.PeerID)
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{
			"found": true, "valid": false,
			"error": "issuer public key unknown to this node",
			"state": state, "local": local,
		})
		return
	}
	valid := mf.Verify(key) == nil
	if state == "" {
		state = agentmanifest.StateLive
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"found":       true,
		"valid":       valid,
		"state":       state,
		"local":       local,
		"fingerprint": mf.Fingerprint(),
		"revision":    mf.Revision,
	})
}
