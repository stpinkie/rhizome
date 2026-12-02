// Package leasenet implements the /rhizome/lease/1.0.0 wire protocol and
// the lease directory that replicates it (design §7–§8). The pure logic —
// records, epochs, HLC, hash chains — lives in pkg/rhizome/lease; this
// package owns transport, peer key distribution, and replication policy.
package leasenet

import (
	"encoding/json"
	"time"

	"github.com/libp2p/go-libp2p/core/protocol"

	"github.com/stpinkie/rhizome/pkg/rhizome/lease"
)

// ProtocolID is the libp2p protocol for lease authority.
const ProtocolID = protocol.ID("/rhizome/lease/1.0.0")

const (
	frameRequest     = byte(1) // request → response, one op per stream
	frameResponse    = byte(2)
	frameSubscribe   = byte(3) // client → server: begin gossip stream
	frameGossipEvent = byte(4) // server → client: replicated state event
)

// Op identifies a request/response operation.
type Op string

const (
	OpAcquire      Op = "acquire"       // claim an expired/unheld scope
	OpRelease      Op = "release"       // voluntary step-down
	OpLeaseState   Op = "lease_state"   // query current records (scope "" = all)
	OpChainHead    Op = "chain_head"    // query a scope chain's head
	OpChainEntries Op = "chain_entries" // fetch entries after a seq
	OpForwardWrite Op = "forward_write" // proxy a write to the holder (wired in step 5)
)

// Request is one lease-protocol operation. Flat struct with omitempty
// fields, matching the agenttask convention.
type Request struct {
	Op    Op     `json:"op"`
	Scope string `json:"scope,omitempty"`

	// Acquire
	Record *lease.LeaseRecord `json:"record,omitempty"`

	// LeasePub is the sender's lease public key (hex) — learned on first
	// contact and stored in the peer→key directory. Keys carries the
	// sender's known peer→pub map for transitive distribution.
	LeasePub string            `json:"lease_pub,omitempty"`
	Keys     map[string]string `json:"keys,omitempty"`

	// Release carries a LeaseRecord with Released=true (same epoch/holder,
	// holder-signed) — identical verification path to Acquire.

	// ChainEntries pagination — FromSeq is inclusive ("entries with
	// Seq >= FromSeq"); 0 fetches from genesis.
	FromSeq uint64 `json:"from_seq,omitempty"`
	Limit   int    `json:"limit,omitempty"`

	// ForwardWrite payload (step 5). WritePayload is base64 — surface
	// payloads are arbitrary bytes, not necessarily JSON.
	WriteOp      string `json:"write_op,omitempty"`
	WritePayload string `json:"write_payload,omitempty"` // base64
	WriteSig     string `json:"write_sig,omitempty"`
	WriteEpoch   uint64 `json:"write_epoch,omitempty"`
}

// Response answers every request, including rejections.
type Response struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`

	// LeasePub/Keys mirror the request-side key distribution so
	// request/response peers learn each other's keys without gossip.
	LeasePub string              `json:"lease_pub,omitempty"`
	Keys     map[string]string   `json:"keys,omitempty"`
	Record   *lease.LeaseRecord  `json:"record,omitempty"`  // acquire/release/lease_state
	Records  []lease.LeaseRecord `json:"records,omitempty"` // lease_state (all scopes)
	Head     string              `json:"head,omitempty"`    // chain_head
	Count    int                 `json:"count,omitempty"`   // chain_head entry count
	Entries  []lease.ChainEntry  `json:"entries,omitempty"` // chain_entries
	Result   json.RawMessage     `json:"result,omitempty"`  // forward_write
}

// Event kinds carried on the gossip stream.
const (
	EventRecord = "record" // a LeaseRecord snapshot (acquire/renew/release result)
	EventChain  = "chain"  // a scope chain advanced — pull entries after your head
)

// Event is one gossip-stream message (server → subscriber).
type Event struct {
	Kind     string             `json:"kind"`
	Scope    string             `json:"scope,omitempty"`
	Record   *lease.LeaseRecord `json:"record,omitempty"`
	Head     string             `json:"head,omitempty"`
	LeasePub string             `json:"lease_pub,omitempty"`
	Keys     map[string]string  `json:"keys,omitempty"`
	At       time.Time          `json:"at"`
}

// GossipHello is the subscribe-frame payload: the subscriber's lease pub
// and its known peer→pub map.
type GossipHello struct {
	LeasePub string            `json:"lease_pub"`
	Keys     map[string]string `json:"keys,omitempty"`
}
