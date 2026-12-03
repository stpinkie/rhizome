package api

import (
	"io"
	"net/http"
)

// Session-home proxy routes: the web UI talks to these; they forward to
// the daemon's /network/session-home endpoints when mesh.session_home
// is enabled. All are daemon-required — there is no CLI fallback for
// replica/home state.

func (h *Handler) registerNetworkSessionHomeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/network/session-home", h.handleSessionHomeStatus)
	mux.HandleFunc("GET /api/network/session-home/session", h.handleSessionHomeProxyGet)
	mux.HandleFunc("GET /api/network/session-home/events", h.handleSessionHomeProxyGet)
	mux.HandleFunc("POST /api/network/session-home/session/migrate", h.handleSessionHomeProxyPost)
	mux.HandleFunc("POST /api/network/session-home/session/snapshot", h.handleSessionHomeProxyPost)
	mux.HandleFunc("POST /api/network/session-home/session/delete", h.handleSessionHomeProxyPost)
}

func (h *Handler) sessionHomeProxy(
	w http.ResponseWriter, r *http.Request, method, upstream string,
) {
	var body []byte
	if r.Body != nil {
		var err error
		body, err = io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			respondNetworkError(w, http.StatusBadRequest, "read body: "+err.Error())
			return
		}
	}
	if method == http.MethodGet && r.URL.RawQuery != "" {
		upstream += "?" + r.URL.RawQuery
	}
	status, data, err := h.sessionHomeFromGateway(r.Context(), method, upstream, body)
	if err != nil {
		code := http.StatusBadGateway
		if err == errDaemonRequired {
			code = http.StatusServiceUnavailable
		}
		respondNetworkError(w, code, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func (h *Handler) handleSessionHomeStatus(w http.ResponseWriter, r *http.Request) {
	h.sessionHomeProxy(w, r, http.MethodGet, "/network/session-home")
}

func (h *Handler) handleSessionHomeProxyGet(w http.ResponseWriter, r *http.Request) {
	upstream := "/network" + r.URL.Path[len("/api/network"):]
	h.sessionHomeProxy(w, r, http.MethodGet, upstream)
}

func (h *Handler) handleSessionHomeProxyPost(w http.ResponseWriter, r *http.Request) {
	upstream := "/network" + r.URL.Path[len("/api/network"):]
	h.sessionHomeProxy(w, r, http.MethodPost, upstream)
}
