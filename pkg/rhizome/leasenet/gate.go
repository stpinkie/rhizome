package leasenet

import (
	"context"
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
	return func(scope, op string, payload []byte) error {
		if m.Fenced(scope) {
			return leasegate.ErrFenced
		}
		if m.Holds(scope) {
			if _, err := m.AppendEntry(scope, op,
				leasegate.HashPayload(scope, op, payload)); err != nil {
				return err
			}
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), forwardTimeout)
		defer cancel()
		if _, err := m.ForwardWrite(ctx, scope, op, payload); err != nil {
			return fmt.Errorf("%w: %v", leasegate.ErrNoLease, err)
		}
		return nil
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
