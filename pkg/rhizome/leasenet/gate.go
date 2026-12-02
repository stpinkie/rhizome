package leasenet

import (
	"github.com/stpinkie/rhizome/pkg/rhizome/lease"
	"github.com/stpinkie/rhizome/pkg/rhizome/leasegate"
)

// GateFor returns the leasegate.GateFunc that enforces A2 fencing on a
// write surface: the node must validly hold the scope and not be
// self-fenced, and every accepted write is appended to the scope's hash
// chain (design §4/§6) before the surface commits its mutation.
func GateFor(m *Manager) leasegate.GateFunc {
	return func(scope, op, payloadHash string) error {
		if !m.Holds(scope) {
			return leasegate.ErrNoLease
		}
		if m.Fenced(scope) {
			return leasegate.ErrFenced
		}
		if _, err := m.AppendEntry(scope, op, payloadHash); err != nil {
			return err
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
