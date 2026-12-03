// Package leasegate is the zero-dependency bridge between write surfaces
// (workspace fs tools, web3 signing, config saves, task admission) and the
// A2 lease authority in pkg/rhizome/leasenet. The daemon installs a gate
// function at startup when mesh.lease.enabled is set; surfaces call Check
// before committing a write. With no gate installed, Check is a no-op —
// CLI tools and tests are unaffected.
//
// The payload argument is the canonical write payload (raw bytes the
// surface would commit). The gate hashes it for the chain commitment and
// may forward the same bytes to the lease-holder when the local node is
// not the holder (design §8).
package leasegate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync/atomic"
)

// GateFunc validates and records a fenced write. scope is a lease scope
// (lease.ScopeWorkspace etc.), op a short verb, payload the canonical
// write payload. Returning a non-nil error rejects the write. The result
// carries the holder's executor output when the write was forwarded —
// nil for locally-executed writes and fire-and-forget surfaces.
type GateFunc func(scope, op string, payload []byte) (json.RawMessage, error)

var gate atomic.Value // stores GateFunc

// Install sets the process-wide write gate. Pass nil to clear.
func Install(f GateFunc) {
	if f == nil {
		gate.Store(GateFunc(nil))
		return
	}
	gate.Store(f)
}

// Check runs the installed gate, or returns (nil, nil) when none is
// installed. Surfaces that don't need the holder's result may discard it.
func Check(scope, op string, payload []byte) (json.RawMessage, error) {
	if v := gate.Load(); v != nil {
		if f, ok := v.(GateFunc); ok && f != nil {
			return f(scope, op, payload)
		}
	}
	return nil, nil
}

// HashPayload returns the chain commitment for a write: sha256 over
// "scope\x00op\x00payload".
func HashPayload(scope, op string, payload []byte) string {
	h := sha256.New()
	h.Write([]byte(scope))
	h.Write([]byte{0})
	h.Write([]byte(op))
	h.Write([]byte{0})
	h.Write(payload)
	return hex.EncodeToString(h.Sum(nil))
}

// ErrNoLease is the canonical fencing rejection surfaces should surface
// to callers/users.
var ErrNoLease = errors.New("no valid lease for scope")

// ErrFenced is returned when the local node holds a lease but has lost
// peer contact past the self-fencing threshold.
var ErrFenced = errors.New("lease self-fenced: peer contact lost")
