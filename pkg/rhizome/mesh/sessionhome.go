package mesh

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"

	runtimeevents "github.com/stpinkie/rhizome/pkg/events"
	"github.com/stpinkie/rhizome/pkg/rhizome/blob"
	"github.com/stpinkie/rhizome/pkg/rhizome/identity"
	"github.com/stpinkie/rhizome/pkg/rhizome/p2putil"
	"github.com/stpinkie/rhizome/pkg/rhizome/stream"
	"github.com/stpinkie/rhizome/pkg/sessionhome"
)

const (
	sessionHomeFrameRequest  = byte(1)
	sessionHomeFrameResponse = byte(2)
)

// sessionHomeRemote adapts the mesh to sessionhome.Remote: signed
// request/response over /rhizome/session-home/1.0.0 and blob transfer for
// SessionBundle snapshots.
type sessionHomeRemote struct {
	m *Mesh
}

// PeerID returns this node's peer id.
func (r *sessionHomeRemote) PeerID() string { return r.m.PeerIDString() }

// Call issues a signed session-home request and verifies the response
// signature against the stream peer.
func (r *sessionHomeRemote) Call(
	ctx context.Context,
	peerID string,
	req *sessionhome.Request,
) (*sessionhome.Response, error) {
	pid, err := peer.Decode(peerID)
	if err != nil {
		return nil, fmt.Errorf("invalid peer id: %w", err)
	}
	if !r.m.isTrusted(pid) {
		return nil, fmt.Errorf("peer %s is not trusted", pid)
	}

	req.Nonce = newTaskNonce()
	req.Timestamp = time.Now().Unix()
	req.Signature = nil
	payload, err := sessionhome.MarshalRequest(req)
	if err != nil {
		return nil, fmt.Errorf("encode session-home request: %w", err)
	}
	req.Signature = identity.Sign(r.m.id.PrivateKey, payload)
	payload, err = json.Marshal(req)
	if err != nil {
		return nil, err
	}

	s, err := p2putil.OpenProtocolStream(ctx, r.m.host, pid, sessionhome.ProtocolID, 10*time.Second)
	if err != nil {
		return nil, fmt.Errorf("peer %s does not support %s: %w", pid, sessionhome.ProtocolID, err)
	}
	rc := stream.NewReliableConn(s,
		stream.WithReadTimeout(60*time.Second), stream.WithWriteTimeout(30*time.Second))
	defer func() { _ = rc.Close() }()

	if err := rc.WriteFrame(sessionHomeFrameRequest, payload); err != nil {
		return nil, fmt.Errorf("write session-home request: %w", err)
	}
	typ, raw, err := rc.ReadFrame()
	if err != nil || typ != sessionHomeFrameResponse {
		return nil, fmt.Errorf("read session-home response: %w", err)
	}
	var resp sessionhome.Response
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("decode session-home response: %w", err)
	}
	// Verify the response was signed by the stream peer.
	sig := resp.Signature
	resp.Signature = nil
	rpayload, err := sessionhome.MarshalResponse(&resp)
	if err != nil {
		return nil, err
	}
	pub := r.m.host.Peerstore().PubKey(pid)
	if pub == nil {
		return nil, fmt.Errorf("no public key for peer %s", pid)
	}
	ok, err := pub.Verify(rpayload, sig)
	if err != nil || !ok {
		return nil, fmt.Errorf("invalid session-home response signature")
	}
	return &resp, nil
}

// PutBlob stores data in the local blob store and pushes it to peerID,
// returning a blob:// ref. peerID == self short-circuits to a local store.
func (r *sessionHomeRemote) PutBlob(
	ctx context.Context,
	peerID string,
	data []byte,
	name string,
) (string, error) {
	if r.m.blobStore == nil {
		return "", fmt.Errorf("blob store not configured")
	}
	hash, err := r.m.blobStore.Put(
		bytes.NewReader(data),
		blob.Meta{Name: name, ContentType: "application/json"},
		"",
	)
	if err != nil {
		return "", err
	}
	ref := blob.MakeRef(r.m.host.ID().String(), hash)
	if peerID == "" || peerID == r.m.host.ID().String() {
		return ref, nil
	}
	pid, err := peer.Decode(peerID)
	if err != nil {
		return "", fmt.Errorf("invalid peer id: %w", err)
	}
	if !r.m.isTrusted(pid) {
		return "", fmt.Errorf("peer %s is not trusted", pid)
	}
	if err := r.m.blob.Put(ctx, pid, hash); err != nil {
		return "", fmt.Errorf("push session bundle: %w", err)
	}
	return blob.MakeRef(pid.String(), hash), nil
}

// FetchBlob resolves a blob:// ref to bytes, pulling from the owning peer
// when remote.
func (r *sessionHomeRemote) FetchBlob(ctx context.Context, ref string) ([]byte, error) {
	path, _, err := r.m.FetchBlob(ctx, ref)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(path) //nolint:gosec // G304: path comes from the local blob store resolved by hash
}

// --- Mesh wiring ---

// SetSessionHomeService installs the session-home service. The protocol
// handler is registered on Start when mesh.session_home is enabled.
func (m *Mesh) SetSessionHomeService(svc *sessionhome.Service) {
	m.sessionHomeMu.Lock()
	m.sessionHome = svc
	m.sessionHomeMu.Unlock()
}

// sessionHomeService returns the installed service, if any.
func (m *Mesh) sessionHomeService() *sessionhome.Service {
	m.sessionHomeMu.RLock()
	defer m.sessionHomeMu.RUnlock()
	return m.sessionHome
}

// SessionHomeEnabled reports whether session-home routing is live: config
// on, service installed, and the local capability advertises it.
func (m *Mesh) SessionHomeEnabled() bool {
	return m != nil && m.cfg.SessionHome.Enabled && m.sessionHomeService() != nil
}

// startSessionHome registers the protocol handler. Called from Start.
func (m *Mesh) startSessionHome() {
	if !m.SessionHomeEnabled() {
		return
	}
	m.host.SetStreamHandler(sessionhome.ProtocolID, m.handleSessionHomeStream)
}

// SessionHomeRemote exposes the session-home transport adapter so the
// daemon can construct the service before Mesh.Start registers handlers.
func (m *Mesh) SessionHomeRemote() sessionhome.Remote {
	return &sessionHomeRemote{m: m}
}

// handleSessionHomeStream services one inbound session-home request:
// trust + replay + rate-limit gates, signature verification, dispatch to
// the service, signed response.
func (m *Mesh) handleSessionHomeStream(s network.Stream) {
	serveSignedStream(m, s, sessionHomeFrameRequest, sessionHomeFrameResponse,
		func(from peer.ID, req sessionhome.Request) sessionhome.Response {
			return *m.handleSessionHomeRequest(from, req)
		},
		func(r *sessionhome.Response) *[]byte { return &r.Signature })
}

func (m *Mesh) handleSessionHomeRequest(
	from peer.ID,
	req sessionhome.Request,
) *sessionhome.Response {
	started := time.Now()
	reject := func(msg string) *sessionhome.Response {
		m.publishMeshEvent(runtimeevents.KindMeshSessionHomeError, map[string]any{
			"stage":   "session_home." + req.Op,
			"error":   msg,
			"peer_id": from.String(),
		})
		m.auditMesh(from, "session_home."+req.Op, "", "", "rejected", started, msg)
		return &sessionhome.Response{OK: false, Error: msg}
	}

	svc := m.sessionHomeService()
	if svc == nil || !svc.Enabled() {
		return reject("session home not enabled")
	}
	if !m.isTrusted(from) {
		return reject("peer is not trusted")
	}
	if err := m.replay.check(from, req.Nonce, req.Timestamp); err != nil {
		return reject(fmt.Sprintf("replay check failed: %v", err))
	}
	if !m.allowRate(from) {
		return reject("rate_limited: session-home request rate exceeded")
	}

	// Verify the request signature binds the whole request to the peer.
	sig := req.Signature
	req.Signature = nil
	payload, err := sessionhome.MarshalRequest(&req)
	if err != nil {
		return reject("encode request")
	}
	pub := m.host.Peerstore().PubKey(from)
	if pub == nil {
		return reject("no public key for peer")
	}
	ok, err := pub.Verify(payload, sig)
	if err != nil || !ok {
		return reject("invalid signature")
	}

	resp := svc.HandleRequest(m.ctx, from.String(), &req)
	status := "ok"
	if !resp.OK {
		status = "error"
	}
	sessionKey := ""
	if req.Session != nil {
		sessionKey = req.Session.SessionKey
	}
	m.auditMesh(from, "session_home."+req.Op, "", sessionKey, status, started, resp.Error)
	kind := runtimeevents.KindMeshSessionHomeRead
	if req.Op == sessionhome.OpWrite || req.Op == sessionhome.OpDelete ||
		req.Op == sessionhome.OpMigCommit {
		kind = runtimeevents.KindMeshSessionHomeWrite
	}
	if req.Op == sessionhome.OpMigBegin || req.Op == sessionhome.OpMigCommit {
		kind = runtimeevents.KindMeshSessionHomeMigrate
	}
	if !resp.OK {
		kind = runtimeevents.KindMeshSessionHomeError
	}
	m.publishMeshEvent(kind, map[string]any{
		"peer_id": from.String(),
		"op":      req.Op,
		"session": sessionKey,
		"agent_id": func() string {
			if req.Session != nil {
				return req.Session.AgentID
			}
			return ""
		}(),
		"seq":       resp.Seq,
		"epoch":     resp.Epoch,
		"retryable": resp.Retryable,
		"error":     resp.Error,
	})
	return resp
}
