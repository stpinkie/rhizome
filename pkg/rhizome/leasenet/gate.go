package leasenet

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/stpinkie/rhizome/pkg/rhizome/lease"
	"github.com/stpinkie/rhizome/pkg/rhizome/leasegate"
)

// forwardTimeout bounds a proxied write round-trip (design §8).
const forwardTimeout = 15 * time.Second

// GateFor returns the leasegate.GateFunc that enforces A2 fencing on a
// write surface (design §4/§6/§8):
//   - self-fenced holder → reject (stale authority must not write)
//   - valid holder → append the write to the scope's hash chain
//   - non-holder → forward the write to the current holder over
//     /rhizome/lease/1.0.0; unreachable/no-record → ErrNoLease
func GateFor(m *Manager) leasegate.GateFunc {
	return func(scope, op string, payload []byte) (json.RawMessage, error) {
		if m.Fenced(scope) {
			return nil, leasegate.ErrFenced
		}
		if m.Holds(scope) {
			if _, err := m.AppendEntry(scope, op,
				leasegate.HashPayload(scope, op, payload)); err != nil {
				return nil, err
			}
			return nil, nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), forwardTimeout)
		defer cancel()
		res, err := m.ForwardWrite(ctx, scope, op, payload)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", leasegate.ErrNoLease, err)
		}
		return res, nil
	}
}

// Scope constants re-exported for callers that only import leasenet.
const (
	ScopeWorkspace = lease.ScopeWorkspace
	ScopeConfig    = lease.ScopeConfig
	ScopeSigning   = lease.ScopeSigning
	ScopeActivity  = lease.ScopeActivity
	ScopeChat      = lease.ScopeChat
	ScopeTasks     = lease.ScopeTasks
)
