// Package sessionhome implements the session-home model from
// docs/design/lease-resume.md §14: each agent session has a pinned home
// peer that owns the authoritative history. All writes happen at home;
// replicas keep a local copy fed by signed, hash-chained events and
// blob-stored snapshots. Reads serve a fresh local replica or fail with a
// retryable error when freshness cannot be established.
package sessionhome

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/stpinkie/rhizome/pkg/providers"
)

// EventKind identifies the mutation carried by a SessionEvent.
type EventKind string

const (
	EventMessage  EventKind = "message"
	EventMetadata EventKind = "metadata"
	EventSummary  EventKind = "summary"
	EventHistory  EventKind = "history"
	EventTruncate EventKind = "truncate"
	EventSave     EventKind = "save"
	EventDelete   EventKind = "delete"
	EventHome     EventKind = "home"
	EventSnapshot EventKind = "snapshot"
)

// SessionID identifies one agent session. SessionKey is the opaque key the
// session store already uses; AgentID scopes it to one agent instance.
type SessionID struct {
	AgentID    string `json:"agent_id"`
	SessionKey string `json:"session_key"`
}

// String returns a stable "agent:key" rendering for logs and metrics.
func (s SessionID) String() string { return s.AgentID + ":" + s.SessionKey }

// HomeRecord is the pinned home pointer for a session. Epoch increments on
// every home change (manual pin or migration commit); Seq is the last
// applied event sequence at the home. SnapshotHash references the blob
// holding the authoritative snapshot when one exists.
type HomeRecord struct {
	Session      SessionID `json:"session"`
	HomePeer     string    `json:"home_peer"`
	Epoch        uint64    `json:"epoch"`
	Seq          uint64    `json:"seq"`
	SnapshotHash string    `json:"snapshot_hash,omitempty"`
	SnapshotSeq  uint64    `json:"snapshot_seq,omitempty"`
	UpdatedAt    time.Time `json:"updated_at"`
	// Replicas are peer ids that have registered interest and should
	// receive event notifications. Best-effort; pull-based catch-up is
	// always available.
	Replicas []string `json:"replicas,omitempty"`
}

// EventOp is the write payload carried inside a SessionEvent. Exactly one
// field is populated per kind.
type EventOp struct {
	// Kind selects which payload field is meaningful.
	Kind EventKind `json:"kind"`
	// Message carries AddFullMessage payloads (kind=message).
	Message *providers.Message `json:"message,omitempty"`
	// Role/Content carry AddMessage payloads (kind=message, simple form).
	Role    string `json:"role,omitempty"`
	Content string `json:"content,omitempty"`
	// Summary carries SetSummary payloads (kind=summary).
	Summary string `json:"summary,omitempty"`
	// History carries SetHistory payloads (kind=history).
	History []providers.Message `json:"history,omitempty"`
	// KeepLast carries TruncateHistory payloads (kind=truncate).
	KeepLast int `json:"keep_last,omitempty"`
	// Scope/Aliases carry metadata writes (kind=metadata).
	Scope   json.RawMessage `json:"scope,omitempty"`
	Aliases []string        `json:"aliases,omitempty"`
	// SnapshotHash carries the blob ref for kind=snapshot events.
	BlobHash string `json:"blob_hash,omitempty"`
	// HomePeer/Epoch carry kind=home pointer changes.
	NewHomePeer string `json:"new_home_peer,omitempty"`
	NewEpoch    uint64 `json:"new_epoch,omitempty"`
}

// SessionEvent is one hash-chained entry in a session's replicated log.
// Hash = sha256(canonical JSON of the event with Hash cleared); PrevHash
// links to the prior event so replicas can detect gaps and forks.
type SessionEvent struct {
	Session   SessionID `json:"session"`
	Epoch     uint64    `json:"epoch"`
	Seq       uint64    `json:"seq"`
	PrevHash  string    `json:"prev_hash,omitempty"`
	Hash      string    `json:"hash"`
	Op        EventOp   `json:"op"`
	Author    string    `json:"author"` // peer id that originated the write
	HomePeer  string    `json:"home_peer"`
	CreatedAt time.Time `json:"created_at"`
}

// HashPayload returns the canonical bytes the event hash covers.
func (e SessionEvent) HashPayload() ([]byte, error) {
	e.Hash = ""
	return json.Marshal(e)
}

// ComputeHash fills e.Hash from its current fields.
func (e *SessionEvent) ComputeHash() error {
	payload, err := e.HashPayload()
	if err != nil {
		return err
	}
	sum := sha256.Sum256(payload)
	e.Hash = hex.EncodeToString(sum[:])
	return nil
}

// VerifyHash reports whether e.Hash matches its payload.
func (e SessionEvent) VerifyHash() bool {
	if e.Hash == "" {
		return false
	}
	payload, err := e.HashPayload()
	if err != nil {
		return false
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:]) == e.Hash
}

// ReplicaInterest records that a peer wants session updates. SinceSeq is
// the replica's last applied seq; the home uses it to decide whether to
// push a snapshot or just tail events.
type ReplicaInterest struct {
	Session  SessionID `json:"session"`
	Peer     string    `json:"peer"`
	SinceSeq uint64    `json:"since_seq"`
	Updated  time.Time `json:"updated"`
}

// SessionBundle is the snapshot payload stored as a blob and referenced by
// HomeRecord.SnapshotHash. It carries everything needed to reconstruct the
// authoritative session state at SnapshotSeq without replaying events.
type SessionBundle struct {
	Session   SessionID           `json:"session"`
	Epoch     uint64              `json:"epoch"`
	Seq       uint64              `json:"seq"`
	History   []providers.Message `json:"history,omitempty"`
	Summary   string              `json:"summary,omitempty"`
	Meta      json.RawMessage     `json:"meta,omitempty"`
	CreatedAt time.Time           `json:"created_at"`
	UpdatedAt time.Time           `json:"updated_at"`
}

// ErrRetryable marks failures where the caller should surface "try again"
// rather than a hard error: home unreachable, replica stale, transport
// down. HTTP/gRPC layers map it to 503-style responses.
var ErrRetryable = errors.New("session home temporarily unavailable")

// Retryable wraps err as a retryable session-home failure.
func Retryable(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %v", ErrRetryable, err)
}

// IsRetryable reports whether err is (or wraps) ErrRetryable.
func IsRetryable(err error) bool { return errors.Is(err, ErrRetryable) }
