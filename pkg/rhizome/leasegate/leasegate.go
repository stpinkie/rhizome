// Package leasegate is the zero-dependency bridge between write surfaces
// (workspace fs tools, web3 signing, config saves) and the A2 lease
// authority in pkg/rhizome/leasenet. The daemon installs a gate function
// at startup when mesh.lease.enabled is set; surfaces call Check before
// committing a write. With no gate installed, Check is a no-op — CLI
// tools and tests are unaffected.
package leasegate

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync/atomic"
)

// GateFunc validates and records a fenced write. scope is a lease scope
// (lease.ScopeWorkspace etc.), op a short verb, payloadHash the hex
// sha256 of the canonical write payload (see HashPayload). Returning a
// non-nil error rejects the write.
type GateFunc func(scope, op, payloadHash string) error

var gate atomic.Value // stores GateFunc

// Install sets the process-wide write gate. Pass nil to clear.
func Install(f GateFunc) {
	if f == nil {
		gate.Store(GateFunc(nil))
		return
	}
	gate.Store(f)
}

// Check runs the installed gate, or returns nil when none is installed.
func Check(scope, op, payloadHash string) error {
	if v := gate.Load(); v != nil {
		if f, ok := v.(GateFunc); ok && f != nil {
			return f(scope, op, payloadHash)
		}
	}
	return nil
}

// HashPayload returns the canonical payload commitment for a write:
// sha256 over "op|scope|parts..." joined by unit separators.
func HashPayload(scope, op string, parts ...string) string {
	h := sha256.New()
	h.Write([]byte(scope))
	h.Write([]byte{0})
	h.Write([]byte(op))
	for _, p := range parts {
		h.Write([]byte{0})
		h.Write([]byte(p))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ErrNoLease is the canonical fencing rejection surfaces should surface
// to callers/users.
var ErrNoLease = errors.New("no valid lease for scope")

// ErrFenced is returned when the local node holds a lease but has lost
// peer contact past the self-fencing threshold.
var ErrFenced = errors.New("lease self-fenced: peer contact lost")
