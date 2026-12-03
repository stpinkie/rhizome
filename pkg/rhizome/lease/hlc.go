package lease

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// HLC is a hybrid logical clock timestamp (design §5). PhysicalMs is wall
// time in milliseconds; Logical breaks ties within one node; NodeID breaks
// ties across nodes. Ordering is (PhysicalMs, Logical, NodeID).
type HLC struct {
	PhysicalMs int64  `json:"physical_ms"`
	Logical    uint32 `json:"logical"`
	NodeID     string `json:"node_id"` // peer ID or short node name
}

// Clock is a node's persisted HLC state. It is safe for concurrent use.
type Clock struct {
	mu   sync.Mutex
	hlc  HLC
	path string // optional persistence file; "" = memory only
}

// NewClock returns a clock for nodeID. If path is non-empty, prior state is
// loaded from it (survives restart — a restarted node must not reuse
// timestamps).
func NewClock(nodeID, path string) (*Clock, error) {
	c := &Clock{path: path}
	c.hlc = HLC{NodeID: nodeID}
	if path != "" {
		data, err := os.ReadFile(path) //nolint:gosec // G304: path is the operator-configured lease state dir
		if err == nil {
			var saved HLC
			if err := json.Unmarshal(data, &saved); err == nil {
				// Keep our node ID authoritative — a copied state file
				// must not let another node claim our clock identity.
				saved.NodeID = nodeID
				if CompareHLC(saved, c.hlc) > 0 {
					c.hlc = saved
				}
			}
		} else if !os.IsNotExist(err) {
			return nil, fmt.Errorf("lease: read hlc state: %w", err)
		}
	}
	return c, nil
}

// Now returns a fresh timestamp for a local event and persists state.
func (c *Clock) Now() HLC {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.updateLocked(time.Now())
}

// Observe records a remote timestamp seen on the wire and returns the
// updated local clock (for piggybacking on outbound messages).
func (c *Clock) Observe(remote HLC) HLC {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.updateLocked(time.Now())
	if CompareHLC(remote, c.hlc) > 0 {
		c.hlc.PhysicalMs = remote.PhysicalMs
		c.hlc.Logical = remote.Logical
	}
	return c.hlc
}

// Peek returns the current clock value without advancing it.
func (c *Clock) Peek() HLC {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hlc
}

// updateLocked applies the HLC update rule: physical = max(local wall,
// last physical, remote physical already merged via Observe); logical
// increments on physical ties. Caller holds c.mu.
func (c *Clock) updateLocked(now time.Time) HLC {
	phys := now.UnixMilli()
	if phys > c.hlc.PhysicalMs {
		c.hlc.PhysicalMs = phys
		c.hlc.Logical = 0
	} else {
		c.hlc.Logical++
	}
	c.persistLocked()
	return c.hlc
}

func (c *Clock) persistLocked() {
	if c.path == "" {
		return
	}
	data, err := json.Marshal(c.hlc)
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(c.path), 0o700)
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, c.path)
}

// CompareHLC orders timestamps: physical, then logical, then node ID.
// Returns -1, 0, +1.
func CompareHLC(a, b HLC) int {
	if a.PhysicalMs != b.PhysicalMs {
		if a.PhysicalMs < b.PhysicalMs {
			return -1
		}
		return 1
	}
	if a.Logical != b.Logical {
		if a.Logical < b.Logical {
			return -1
		}
		return 1
	}
	switch {
	case a.NodeID < b.NodeID:
		return -1
	case a.NodeID > b.NodeID:
		return 1
	default:
		return 0
	}
}
