package lease

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func appendN(t *testing.T, s *Store, priv ed25519.PrivateKey, n int, epoch uint64) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, err := s.Append(
			"peer-a",
			"write",
			"deadbeef",
			epoch,
			HLC{PhysicalMs: int64(i), NodeID: "n1"},
			priv,
		); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
}

func TestChainAppendVerifyLinks(t *testing.T) {
	dir := t.TempDir()
	priv, pub := testKey(t)
	s, err := OpenStore(dir, ScopeWorkspace, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	appendN(t, s, priv, 5, 1)

	entries := s.Entries()
	if len(entries) != 5 {
		t.Fatalf("want 5 entries, got %d", len(entries))
	}
	for i, e := range entries {
		if e.Seq != uint64(i) {
			t.Fatalf("seq %d: got %d", i, e.Seq)
		}
		if !e.VerifyEntry(pub) {
			t.Fatalf("entry %d signature invalid", i)
		}
		if i > 0 && e.PrevHash != entries[i-1].EntryHash() {
			t.Fatalf("entry %d prev_hash broken", i)
		}
	}
	if err := s.VerifyLinks(); err != nil {
		t.Fatal(err)
	}
	if s.Head() != entries[4].EntryHash() {
		t.Fatal("head mismatch")
	}
}

func TestChainStaleEpochRejected(t *testing.T) {
	dir := t.TempDir()
	priv, _ := testKey(t)
	s, err := OpenStore(dir, ScopeTasks, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	appendN(t, s, priv, 2, 3)

	// Epoch regression rejected.
	if _, err := s.Append("peer-a", "write", "x", 2, HLC{}, priv); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("want ErrStaleEpoch, got %v", err)
	}
	// Same epoch fine, higher epoch fine.
	if _, err := s.Append("peer-a", "write", "x", 3, HLC{}, priv); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append("peer-a", "write", "x", 4, HLC{}, priv); err != nil {
		t.Fatal(err)
	}
}

func TestChainAddRemoteMerge(t *testing.T) {
	dirA, dirB := t.TempDir(), t.TempDir()
	privA, pubA := testKey(t)
	privB, _ := testKey(t)

	a, _ := OpenStore(dirA, ScopeTasks, 0, 0)
	b, _ := OpenStore(dirB, ScopeTasks, 0, 0)

	// A appends 3, B appends 2 independently (simulating pre-sync state).
	appendN(t, a, privA, 3, 1)
	appendN(t, b, privB, 2, 1)

	// Conflict: B's seq-0..1 differ from A's → ErrFork on first clash.
	err := b.AddRemote(a.Entries()[0], pubA)
	if !errors.Is(err, ErrFork) {
		t.Fatalf("want ErrFork for divergent seq 0, got %v", err)
	}

	// Clean case: C starts empty, merges A's chain in order.
	dirC := t.TempDir()
	c, _ := OpenStore(dirC, ScopeTasks, 0, 0)
	for _, e := range a.Entries() {
		if err := c.AddRemote(e, pubA); err != nil {
			t.Fatalf("add remote seq %d: %v", e.Seq, err)
		}
	}
	if len(c.Entries()) != 3 {
		t.Fatalf("want 3 merged entries, got %d", len(c.Entries()))
	}
	if err := c.VerifyLinks(); err != nil {
		t.Fatal(err)
	}
	// Duplicate add is a no-op.
	if err := c.AddRemote(a.Entries()[0], pubA); err != nil {
		t.Fatalf("duplicate add should be no-op: %v", err)
	}
}

func TestChainRemoteBadSignature(t *testing.T) {
	dir := t.TempDir()
	priv, _ := testKey(t)
	_, wrongPub := testKey(t)
	s, _ := OpenStore(dir, ScopeConfig, 0, 0)
	appendN(t, s, priv, 1, 1)

	e := s.Entries()[0]
	if err := s.AddRemote(e, wrongPub); err == nil {
		t.Fatal("entry verified under wrong key")
	}
}

func TestChainRotationAndSegmentLinkage(t *testing.T) {
	dir := t.TempDir()
	priv, _ := testKey(t)
	// Tiny segment cap forces rotation every ~2 entries.
	s, err := OpenStore(dir, ScopeWorkspace, 900, 3)
	if err != nil {
		t.Fatal(err)
	}
	appendN(t, s, priv, 8, 1)

	entries := s.Entries()
	if len(entries) != 8 {
		t.Fatalf("want 8 entries after rotation, got %d", len(entries))
	}
	// At least one entry should carry PrevSegHead (segment-first entries).
	linked := 0
	for _, e := range entries {
		if e.PrevSegHead != "" {
			linked++
		}
	}
	if linked == 0 {
		t.Fatal("no segment-first entries recorded PrevSegHead")
	}
	if err := s.VerifySegments(); err != nil {
		t.Fatal(err)
	}
	if err := s.VerifyLinks(); err != nil {
		t.Fatal(err)
	}

	// Reload from disk — chain survives restart intact.
	s2, err := OpenStore(dir, ScopeWorkspace, 900, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(s2.Entries()) != 8 {
		t.Fatalf("reload lost entries: %d", len(s2.Entries()))
	}
	if s2.Head() != s.Head() {
		t.Fatal("head changed across reload")
	}
}

func TestChainLoadDetectsFork(t *testing.T) {
	dir := t.TempDir()
	priv, _ := testKey(t)
	s, _ := OpenStore(dir, ScopeSigning, 0, 0)
	appendN(t, s, priv, 3, 1)

	// Corrupt seq 1's payload hash on disk: rewrite line 2 with a
	// different op, re-signed — a valid-but-divergent entry, i.e. a fork.
	path := filepath.Join(dir, ScopeSigning+".jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Flip a byte inside the second line's payload_hash region — simplest:
	// rewrite line 2 with a different op.
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	var e ChainEntry
	if err := json.Unmarshal([]byte(lines[1]), &e); err != nil {
		t.Fatal(err)
	}
	e.Op = "tampered"
	e.SignEntry(priv)
	lines[1] = mustJSON(t, e)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// OpenStore verifies links on load — tampering fails fast.
	if _, err := OpenStore(dir, ScopeSigning, 0, 0); err == nil {
		t.Fatal("OpenStore should reject a chain with a broken prev_hash link")
	}
}
