package lease

import (
	"path/filepath"
	"testing"
	"time"
)

func TestHLCOrdering(t *testing.T) {
	a := HLC{PhysicalMs: 100, Logical: 0, NodeID: "peer-a"}
	b := HLC{PhysicalMs: 100, Logical: 1, NodeID: "peer-a"}
	c := HLC{PhysicalMs: 100, Logical: 0, NodeID: "peer-b"}
	d := HLC{PhysicalMs: 101, Logical: 0, NodeID: "peer-a"}

	if CompareHLC(a, b) >= 0 || CompareHLC(b, a) <= 0 {
		t.Fatal("logical counter must order same-physical timestamps")
	}
	if CompareHLC(a, c) >= 0 {
		t.Fatal("node ID must break physical+logical ties")
	}
	if CompareHLC(c, a) <= 0 {
		t.Fatal("node ID ordering must be antisymmetric")
	}
	if CompareHLC(a, d) >= 0 || CompareHLC(d, a) <= 0 {
		t.Fatal("physical time dominates")
	}
}

func TestClockMonotonicAndPersisted(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hlc.json")

	c1, err := NewClock("peer-a", path)
	if err != nil {
		t.Fatal(err)
	}
	t1 := c1.Now()
	time.Sleep(2 * time.Millisecond)
	t2 := c1.Now()
	if CompareHLC(t1, t2) >= 0 {
		t.Fatal("clock must advance")
	}

	// Restart: new clock loads state and does not reuse timestamps.
	c2, err := NewClock("peer-a", path)
	if err != nil {
		t.Fatal(err)
	}
	t3 := c2.Now()
	if CompareHLC(t3, t2) <= 0 {
		t.Fatal("restarted clock went backwards")
	}

	// Node ID is authoritative — a foreign state file can't steal identity.
	c3, err := NewClock("peer-b", path)
	if err != nil {
		t.Fatal(err)
	}
	if c3.Peek().NodeID != "peer-b" {
		t.Fatal("node ID not enforced on load")
	}
}

func TestClockObserveMergesRemote(t *testing.T) {
	c, err := NewClock("peer-a", "")
	if err != nil {
		t.Fatal(err)
	}
	remote := HLC{PhysicalMs: time.Now().UnixMilli() + 60_000, Logical: 5, NodeID: "peer-b"}
	merged := c.Observe(remote)
	if merged.PhysicalMs < remote.PhysicalMs {
		t.Fatal("observe must adopt remote physical time when ahead")
	}
}
