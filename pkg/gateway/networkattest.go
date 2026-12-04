package gateway

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/stpinkie/rhizome/pkg/rhizome/attest"
	"github.com/stpinkie/rhizome/pkg/rhizome/mesh"
)

// networkAttestHandler serves attestation receipt inspection and issuance
// (v0.19.0 Track 165).
//
//	GET  /network/attest          ?subject=<fp-prefix>&kind=endorsement|review
//	GET  /network/attest/show     ?id=<sha256:…>
//	GET  /network/attest/verify   ?id=<sha256:…>
//	POST /network/attest/endorse  {"subject"|"agent"+"peer","score","tasks","note","ttl"}
type networkAttestHandler struct {
	mesh      *mesh.Mesh
	authToken string
}

func newNetworkAttestHandler(m *mesh.Mesh, authToken string) http.Handler {
	return &networkAttestHandler{mesh: m, authToken: authToken}
}

func (h *networkAttestHandler) authorize(r *http.Request) bool {
	if h.authToken == "" {
		return false
	}
	given := extractBearerToken(r.Header.Get("Authorization"))
	return given != "" && subtle.ConstantTimeCompare([]byte(given), []byte(h.authToken)) == 1
}

func (h *networkAttestHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.authorize(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	if h.mesh == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "mesh disabled"})
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/network/attest":
		h.list(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/network/attest/show":
		h.show(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/network/attest/verify":
		h.verify(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/network/attest/endorse":
		h.endorse(w, r)
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	}
}

func (h *networkAttestHandler) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	all, err := h.mesh.Attestations()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	subject, kind := q.Get("subject"), attest.Kind(q.Get("kind"))
	out := make([]attest.Attestation, 0, len(all))
	for i := len(all) - 1; i >= 0; i-- {
		a := all[i]
		if subject != "" && !strings.HasPrefix(a.Subject, subject) {
			continue
		}
		if kind != "" && a.Kind != kind {
			continue
		}
		out = append(out, a)
	}
	writeJSON(w, http.StatusOK, map[string]any{"attestations": out, "count": len(out)})
}

func (h *networkAttestHandler) show(w http.ResponseWriter, r *http.Request) {
	a, err := h.mesh.Attestation(r.URL.Query().Get("id"))
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"attestation": a})
}

// verify re-checks a stored receipt's signature against its issuer's key.
func (h *networkAttestHandler) verify(w http.ResponseWriter, r *http.Request) {
	a, err := h.mesh.Attestation(r.URL.Query().Get("id"))
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	pub, ok := h.mesh.PeerManifestKey(a.IssuerPeer)
	valid := ok && a.Verify(pub) == nil && !a.Expired(time.Now().UTC())
	writeJSON(w, http.StatusOK, map[string]any{
		"id":      a.ID,
		"valid":   valid,
		"issuer":  a.IssuerPeer,
		"subject": a.Subject,
		"kind":    a.Kind,
		"issued":  a.IssuedAt,
		"expired": a.Expired(time.Now().UTC()),
	})
}

// endorse mints an endorsement receipt. The subject is either a raw
// "sha256:" fingerprint or an agent reference ("agent" or "agent@peer")
// resolved against received agent manifests.
func (h *networkAttestHandler) endorse(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Subject string `json:"subject"`
		Agent   string `json:"agent"`
		Peer    string `json:"peer"`
		Score   int    `json:"score"`
		Tasks   int    `json:"tasks"`
		Note    string `json:"note"`
		TTL     string `json:"ttl"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}

	subject := req.Subject
	if subject == "" {
		resolved, ok := h.resolveSubject(req.Agent, req.Peer)
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{
				"error": "no received manifest matches agent/peer",
			})
			return
		}
		subject = resolved
	}
	if !strings.HasPrefix(subject, "sha256:") {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "subject must be a sha256: fingerprint or an agent reference",
		})
		return
	}

	var expires time.Time
	if req.TTL != "" {
		d, err := time.ParseDuration(req.TTL)
		if err != nil || d <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid ttl"})
			return
		}
		expires = time.Now().UTC().Add(d)
	}

	a := &attest.Attestation{
		Kind:    attest.KindEndorsement,
		Subject: subject,
		Payload: attest.MarshalPayload(map[string]any{
			"score": req.Score,
			"tasks": req.Tasks,
			"note":  req.Note,
		}),
		ExpiresAt: expires,
	}
	signed, err := h.mesh.IssueAttestation(a)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	// Re-announce so connected peers receive the receipt promptly; the
	// capability embed carries the whole trail regardless.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	h.mesh.Advertise(ctx)

	writeJSON(w, http.StatusOK, map[string]any{"attestation": signed})
}

// resolveSubject maps an agent reference to the fingerprint of a received
// agent manifest. agent may be "agent@peer" or bare "agent"; peer narrows
// bare agent lookups.
func (h *networkAttestHandler) resolveSubject(agent, peerID string) (string, bool) {
	agent = strings.TrimSpace(agent)
	if agent == "" {
		return "", false
	}
	if i := strings.Index(agent, "@"); i >= 0 {
		agent, peerID = agent[:i], agent[i+1:]
	}
	for _, mf := range h.mesh.ReceivedAgentManifests() {
		if mf.AgentID == agent && (peerID == "" || mf.PeerID == peerID) {
			return mf.Fingerprint(), true
		}
	}
	return "", false
}
