package lease

import (
	"bufio"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// Store is the on-disk per-scope hash-chained log (design §6).
//
// Layout under dir:
//
//	<scope>.jsonl        — active segment (append target)
//	<scope>.jsonl.1..N   — rotated segments, .1 newest
//
// Rotation mirrors the mesh audit trail: when the active segment would
// exceed maxBytes it is renamed .1 (pushing older generations up, oldest
// dropped beyond keep). The first entry of a fresh segment records
// PrevSegHead = hash of the last entry of the previous segment, so
// verification walks the segment chain.
type Store struct {
	dir      string
	scope    string
	maxBytes int64
	keep     int

	mu       sync.Mutex
	entries  []ChainEntry // sorted by Seq
	maxEpoch uint64       // highest fencing epoch accepted
}

// OpenStore loads (or creates) the chain store for scope under dir.
// maxBytes<=0 or keep<=0 select the audit-matching defaults (10 MiB, 3).
func OpenStore(dir, scope string, maxBytes int64, keep int) (*Store, error) {
	if maxBytes <= 0 {
		maxBytes = 10 << 20
	}
	if keep <= 0 {
		keep = 3
	}
	s := &Store{dir: dir, scope: scope, maxBytes: maxBytes, keep: keep}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) activePath() string { return filepath.Join(s.dir, s.scope+".jsonl") }
func (s *Store) segPath(gen int) string {
	return filepath.Join(s.dir, fmt.Sprintf("%s.jsonl.%d", s.scope, gen))
}

// load reads all segments oldest→newest and merges entries by Seq.
func (s *Store) load() error {
	// Read rotated segments newest-first is wrong for ordering; read all
	// generations then the active file, then sort by Seq.
	var files []string
	for g := s.keep; g >= 1; g-- {
		p := s.segPath(g)
		if _, err := os.Stat(p); err == nil {
			files = append(files, p)
		}
	}
	files = append(files, s.activePath())

	bySeq := make(map[uint64]ChainEntry)
	for _, f := range files {
		ents, err := readSegment(f)
		if err != nil {
			return fmt.Errorf("lease: read %s: %w", f, err)
		}
		for _, e := range ents {
			if e.Scope != s.scope {
				return fmt.Errorf("lease: entry scope %q in %s store", e.Scope, s.scope)
			}
			if prev, dup := bySeq[e.Seq]; dup {
				if prev.EntryHash() != e.EntryHash() {
					return fmt.Errorf("%w: seq %d", ErrFork, e.Seq)
				}
				continue
			}
			bySeq[e.Seq] = e
			if e.Epoch > s.maxEpoch {
				s.maxEpoch = e.Epoch
			}
		}
	}
	s.entries = make([]ChainEntry, 0, len(bySeq))
	for _, e := range bySeq {
		s.entries = append(s.entries, e)
	}
	sort.Slice(s.entries, func(i, j int) bool { return s.entries[i].Seq < s.entries[j].Seq })
	// Local chains are contiguous by construction (Append assigns seq,
	// AddRemote requires predecessors). A break means on-disk corruption
	// or tampering — fail at open rather than serve a poisoned chain.
	if err := s.VerifyLinks(); err != nil {
		return fmt.Errorf("lease: chain %s fails link verification: %w", s.scope, err)
	}
	return nil
}

func readSegment(path string) ([]ChainEntry, error) {
	f, err := os.Open(path) //nolint:gosec // G304: path is a store segment under the configured lease dir
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var out []ChainEntry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var e ChainEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			return nil, fmt.Errorf("lease: corrupt entry in %s: %w", path, err)
		}
		out = append(out, e)
	}
	return out, sc.Err()
}

// Append signs and appends a new entry under epoch. signer is this node's
// peer ID (recorded for pubkey resolution at verify time); op/payloadHash
// are caller-supplied; hlc comes from the node's Clock; priv is the lease
// key. It enforces contiguity: Seq = head+1, PrevHash = head hash
// ("" genesis).
func (s *Store) Append(
	signer, op, payloadHash string,
	epoch uint64,
	hlc HLC,
	priv ed25519.PrivateKey,
) (*ChainEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if epoch < s.maxEpoch {
		return nil, fmt.Errorf("%w: have %d, got %d", ErrStaleEpoch, s.maxEpoch, epoch)
	}
	if epoch > s.maxEpoch {
		s.maxEpoch = epoch
	}

	e := &ChainEntry{
		Scope:       s.scope,
		Epoch:       epoch,
		Signer:      signer,
		Op:          op,
		PayloadHash: payloadHash,
		HLC:         hlc,
	}
	if n := len(s.entries); n > 0 {
		e.Seq = s.entries[n-1].Seq + 1
		e.PrevHash = s.entries[n-1].EntryHash()
	} else {
		e.Seq = 0
		e.PrevHash = ""
	}

	// Rotate first if the new line won't fit, then sign — PrevSegHead is
	// part of the signed content, so the segment decision must precede
	// SignEntry. The estimate uses a full-length signature placeholder
	// (ed25519 sigs hex-encode to exactly 128 chars), so it is an upper
	// bound on the final line.
	if s.needsRotationLocked(e) || s.atSegmentBoundary() {
		if s.needsRotationLocked(e) {
			if err := s.rotateLocked(); err != nil {
				return nil, err
			}
		}
		e.PrevSegHead = s.lastRotatedHead()
	}
	e.SignEntry(priv)

	if err := s.writeEntryLocked(e); err != nil {
		return nil, err
	}
	s.entries = append(s.entries, *e)
	return e, nil
}

// AddRemote verifies and merges a chain entry received via reconciliation.
// Duplicates (same EntryHash) are no-ops. Same Seq with different content
// is ErrFork — fencing evidence. Entries with epoch below maxEpoch are
// ErrStaleEpoch. Out-of-order arrivals are accepted if their PrevHash
// target exists or is the current head; callers fetch missing predecessors
// via ChainEntries.
func (s *Store) AddRemote(e ChainEntry, pub ed25519.PublicKey) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if e.Scope != s.scope {
		return fmt.Errorf("lease: remote entry scope %q != %q", e.Scope, s.scope)
	}
	if !e.VerifyEntry(pub) {
		return errors.New("lease: remote entry signature invalid")
	}
	for _, ex := range s.entries {
		if ex.EntryHash() == e.EntryHash() {
			return nil // already have it
		}
	}
	if e.Epoch < s.maxEpoch {
		return fmt.Errorf("%w: have %d, got %d", ErrStaleEpoch, s.maxEpoch, e.Epoch)
	}
	// Seq conflict check.
	idx := sort.Search(len(s.entries), func(i int) bool { return s.entries[i].Seq >= e.Seq })
	if idx < len(s.entries) && s.entries[idx].Seq == e.Seq {
		return fmt.Errorf("%w: seq %d", ErrFork, e.Seq)
	}
	// Predecessor must exist (or be genesis) for link verification.
	if e.Seq > 0 {
		predIdx := sort.Search(len(s.entries), func(i int) bool { return s.entries[i].Seq >= e.Seq-1 })
		if predIdx >= len(s.entries) || s.entries[predIdx].Seq != e.Seq-1 {
			return errors.New("lease: missing predecessor entry")
		}
		if s.entries[predIdx].EntryHash() != e.PrevHash {
			return fmt.Errorf("%w: seq %d prev_hash mismatch", ErrFork, e.Seq)
		}
	}

	s.entries = append(s.entries, ChainEntry{})
	copy(s.entries[idx+1:], s.entries[idx:])
	s.entries[idx] = e
	if e.Epoch > s.maxEpoch {
		s.maxEpoch = e.Epoch
	}
	return s.writeEntryLocked(&e)
}

// needsRotationLocked reports whether appending e would push the active
// segment over maxBytes. Caller holds s.mu.
func (s *Store) needsRotationLocked(e *ChainEntry) bool {
	probe := *e
	probe.Signature = strings.Repeat("0", 128)
	line, err := json.Marshal(probe)
	if err != nil {
		return false
	}
	info, err := os.Stat(s.activePath())
	if err != nil {
		return false // no file yet — nothing to rotate
	}
	return info.Size()+int64(len(line))+1 > s.maxBytes
}

// writeEntryLocked appends the entry's JSON line to the active segment.
// For remote entries the content is already signed, so rotation here does
// not re-stamp PrevSegHead — the entry keeps its origin semantics and may
// physically open a local segment without the linkage field (VerifySegments
// tolerates missing PrevSegHead). Caller holds s.mu.
func (s *Store) writeEntryLocked(e *ChainEntry) error {
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	line = append(line, '\n')

	if s.needsRotationLocked(e) {
		if err := s.rotateLocked(); err != nil {
			return err
		}
	}

	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(s.activePath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if _, err := f.Write(line); err != nil {
		return err
	}
	return f.Sync()
}

// atSegmentBoundary reports whether the active segment is empty (the next
// append opens a new segment).
func (s *Store) atSegmentBoundary() bool {
	info, err := os.Stat(s.activePath())
	return err != nil || info.Size() == 0
}

// lastRotatedHead returns the EntryHash of the last entry in segment .1,
// or "" if none exists.
func (s *Store) lastRotatedHead() string {
	ents, err := readSegment(s.segPath(1))
	if err != nil || len(ents) == 0 {
		return ""
	}
	return ents[len(ents)-1].EntryHash()
}

// rotateLocked shifts segments up (.N-1 → .N) and moves the active file to
// .1. Caller holds s.mu.
func (s *Store) rotateLocked() error {
	// Drop the oldest generation.
	_ = os.Remove(s.segPath(s.keep))
	for g := s.keep - 1; g >= 1; g-- {
		src, dst := s.segPath(g), s.segPath(g+1)
		if _, err := os.Stat(src); err == nil {
			if err := os.Rename(src, dst); err != nil {
				return err
			}
		}
	}
	if _, err := os.Stat(s.activePath()); err == nil {
		return os.Rename(s.activePath(), s.segPath(1))
	}
	return nil
}

// Entries returns all chain entries sorted by Seq.
func (s *Store) Entries() []ChainEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ChainEntry, len(s.entries))
	copy(out, s.entries)
	return out
}

// Head returns the EntryHash of the highest-Seq entry, "" if empty.
func (s *Store) Head() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.entries) == 0 {
		return ""
	}
	return s.entries[len(s.entries)-1].EntryHash()
}

// VerifyLinks walks entries in Seq order checking PrevHash contiguity.
// It tolerates gaps only at segment boundaries via PrevSegHead: a missing
// predecessor (seq jump) is an error unless the entry carries
// PrevSegHead matching the previous segment's last hash — which the load
// path cannot see across the gap, so gaps are always errors here. Segment
// continuity is verified separately by VerifySegments.
func (s *Store) VerifyLinks() error {
	entries := s.Entries()
	for i := 1; i < len(entries); i++ {
		if entries[i].Seq != entries[i-1].Seq+1 {
			return fmt.Errorf("lease: seq gap %d→%d", entries[i-1].Seq, entries[i].Seq)
		}
		if entries[i].PrevHash != entries[i-1].EntryHash() {
			return fmt.Errorf("%w: seq %d prev_hash mismatch", ErrFork, entries[i].Seq)
		}
	}
	return nil
}

// VerifySegments checks that the first entry of each rotated segment links
// back via PrevSegHead. Returns nil for stores with ≤1 segment of history.
func (s *Store) VerifySegments() error {
	// Walk generations newest→oldest collecting segment-first entries.
	for g := 1; g <= s.keep; g++ {
		ents, err := readSegment(s.segPath(g))
		if err != nil || len(ents) == 0 {
			continue
		}
		first := ents[0]
		if first.PrevSegHead == "" {
			continue // segment predates linkage or is itself a continuation
		}
		// The previous (older) segment is .g+1. For the oldest retained
		// generation its predecessor may have been legitimately dropped —
		// skip rather than error.
		prev := s.segPath(g + 1)
		if g == s.keep {
			continue
		}
		pents, err := readSegment(prev)
		if err != nil {
			return fmt.Errorf("lease: segment .%d predecessor unreadable: %w", g, err)
		}
		if len(pents) == 0 {
			continue
		}
		if pents[len(pents)-1].EntryHash() != first.PrevSegHead {
			return fmt.Errorf("%w: segment .%d prev_seg_head mismatch", ErrFork, g)
		}
	}
	return nil
}
