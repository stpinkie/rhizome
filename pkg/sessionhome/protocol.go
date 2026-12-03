package sessionhome

import (
	"context"
	"encoding/json"

	"github.com/libp2p/go-libp2p/core/protocol"
)

// ProtocolID is the libp2p protocol for session-home control traffic:
// home lookup, signed writes, event catch-up, snapshot fetch, replica
// interest, and pinned home migration.
const ProtocolID = protocol.ID("/rhizome/session-home/1.0.0")

// Request ops.
const (
	OpLookup    = "lookup"     // resolve session -> HomeRecord
	OpWrite     = "write"      // submit EventOp; home applies + returns signed SessionEvent
	OpEvents    = "events"     // fetch events since seq (or snapshot when gap)
	OpSnapshot  = "snapshot"   // fetch SessionBundle by blob hash or latest
	OpInterest  = "interest"   // register/refresh replica interest
	OpDelete    = "delete"     // delete session at home
	OpMigBegin  = "mig_begin"  // target accepts snapshot + prepares to become home
	OpMigCommit = "mig_commit" // old home fans out home-change event
	OpHome      = "home"       // query/announce current home pointer
	OpPush      = "push"       // home → replica: deliver one SessionEvent
)

// Request is the signed control message for the session-home protocol.
type Request struct {
	Op        string        `json:"op"`
	Session   *SessionID    `json:"session,omitempty"`
	Op_       *EventOp      `json:"event_op,omitempty"` // write payload (OpWrite)
	Since     uint64        `json:"since,omitempty"`    // events since seq (OpEvents)
	Limit     int           `json:"limit,omitempty"`
	BlobRef   string        `json:"blob_ref,omitempty"` // snapshot blob ref (OpSnapshot)
	Peer      string        `json:"peer,omitempty"`     // interest/migration peer
	Event     *SessionEvent `json:"event,omitempty"`    // push payload (OpPush)
	Epoch     uint64        `json:"epoch,omitempty"`    // migration epoch guard
	Nonce     string        `json:"nonce,omitempty"`
	Timestamp int64         `json:"timestamp,omitempty"`
	Signature []byte        `json:"signature,omitempty"`
}

// Response answers every op. Events carries catch-up tails; Event carries
// the signed event produced by OpWrite/OpMigCommit; Record carries the
// authoritative home pointer; BundleRef points at a snapshot blob.
type Response struct {
	OK        bool           `json:"ok"`
	Error     string         `json:"error,omitempty"`
	Retryable bool           `json:"retryable,omitempty"`
	Record    *HomeRecord    `json:"record,omitempty"`
	Events    []SessionEvent `json:"events,omitempty"`
	Event     *SessionEvent  `json:"event,omitempty"`
	BundleRef string         `json:"bundle_ref,omitempty"`
	HomePeer  string         `json:"home_peer,omitempty"`
	Epoch     uint64         `json:"epoch,omitempty"`
	Seq       uint64         `json:"seq,omitempty"`
	Signature []byte         `json:"signature,omitempty"`
}

// Remote is the transport the Service uses to reach a home peer. The mesh
// adapter implements it over /rhizome/session-home/1.0.0 plus the blob
// protocol for SessionBundle transfer.
type Remote interface {
	// PeerID returns this node's peer id string.
	PeerID() string
	// Call issues a signed request to peerID and returns the verified
	// response. Implementations must enforce trust + replay + rate limits.
	Call(ctx context.Context, peerID string, req *Request) (*Response, error)
	// PutBlob stores data in the local blob store, pushes it to peerID, and
	// returns a blob:// ref the peer can fetch.
	PutBlob(ctx context.Context, peerID string, data []byte, name string) (string, error)
	// FetchBlob resolves a blob:// ref (local or remote) to bytes.
	FetchBlob(ctx context.Context, ref string) ([]byte, error)
}

// BundleRef is a convenience for encoding blob refs in responses.
func BundleRef(peerID, hash string) string {
	return "blob://" + peerID + "/" + hash
}

// MarshalRequest canonicalizes a request for signing (signature cleared).
func MarshalRequest(req *Request) ([]byte, error) {
	sig := req.Signature
	req.Signature = nil
	defer func() { req.Signature = sig }()
	return json.Marshal(req)
}

// MarshalResponse canonicalizes a response for signing.
func MarshalResponse(resp *Response) ([]byte, error) {
	sig := resp.Signature
	resp.Signature = nil
	defer func() { resp.Signature = sig }()
	return json.Marshal(resp)
}
