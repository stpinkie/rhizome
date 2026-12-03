package sessionhome

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/stpinkie/rhizome/pkg/fileutil"
)

// Store persists home records and per-session event logs under a single
// directory. It is safe for concurrent use; per-session ordering is
// guaranteed by the service layer holding a session lock across
// record+event updates.
type Store struct {
	dir string
	mu  sync.Mutex
}

// NewStore opens (creating if needed) the session-home state directory.
func NewStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("sessionhome: create dir: %w", err)
	}
	return &Store{dir: dir}, nil
}

// Dir returns the store root.
func (s *Store) Dir() string { return s.dir }

func sessionHash(id SessionID) string {
	sum := sha256.Sum256([]byte(id.AgentID + "\x00" + id.SessionKey))
	return hex.EncodeToString(sum[:])
}

func (s *Store) recordPath(id SessionID) string {
	return filepath.Join(s.dir, "homes", sessionHash(id)+".json")
}

func (s *Store) eventsPath(id SessionID) string {
	return filepath.Join(s.dir, "events", sessionHash(id)+".jsonl")
}

// LoadRecord returns the home record for a session.
func (s *Store) LoadRecord(_ context.Context, id SessionID) (HomeRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := os.ReadFile(s.recordPath(id))
	if errors.Is(err, os.ErrNotExist) {
		return HomeRecord{}, false, nil
	}
	if err != nil {
		return HomeRecord{}, false, fmt.Errorf("sessionhome: read record: %w", err)
	}
	var rec HomeRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return HomeRecord{}, false, fmt.Errorf("sessionhome: decode record: %w", err)
	}
	return rec, true, nil
}

// SaveRecord atomically writes a home record.
func (s *Store) SaveRecord(_ context.Context, rec HomeRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return fmt.Errorf("sessionhome: encode record: %w", err)
	}
	path := s.recordPath(rec.Session)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	return fileutil.WriteFileAtomic(path, data, 0o600)
}

// DeleteRecord removes the home record and event log for a session.
func (s *Store) DeleteRecord(_ context.Context, id SessionID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range []string{s.recordPath(id), s.eventsPath(id)} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("sessionhome: remove %s: %w", p, err)
		}
	}
	return nil
}

// AppendEvent appends a signed event to the session log. The caller must
// hold the service-level session lock so seq/prev assignment is ordered.
func (s *Store) AppendEvent(_ context.Context, ev SessionEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := s.eventsPath(ev.Session)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	f, err := os.OpenFile(path, flags, 0o600) //nolint:gosec // G304: store-dir derived path
	if err != nil {
		return fmt.Errorf("sessionhome: open events: %w", err)
	}
	line, err := json.Marshal(ev)
	if err != nil {
		_ = f.Close()
		return err
	}
	line = append(line, '\n')
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return fmt.Errorf("sessionhome: append event: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// EventsSince returns events with Seq > sinceSeq in order. When limit > 0
// at most limit events are returned.
func (s *Store) EventsSince(_ context.Context, id SessionID, sinceSeq uint64, limit int) ([]SessionEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.Open(s.eventsPath(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("sessionhome: open events: %w", err)
	}
	defer func() { _ = f.Close() }()

	var out []SessionEvent
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var ev SessionEvent
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			continue // skip corrupt tail lines
		}
		if ev.Seq <= sinceSeq {
			continue
		}
		out = append(out, ev)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("sessionhome: scan events: %w", err)
	}
	return out, nil
}

// LastEvent returns the highest-seq event for a session.
func (s *Store) LastEvent(_ context.Context, id SessionID) (SessionEvent, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.Open(s.eventsPath(id))
	if errors.Is(err, os.ErrNotExist) {
		return SessionEvent{}, false, nil
	}
	if err != nil {
		return SessionEvent{}, false, fmt.Errorf("sessionhome: open events: %w", err)
	}
	defer func() { _ = f.Close() }()

	var last SessionEvent
	found := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var ev SessionEvent
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			continue
		}
		last, found = ev, true
	}
	return last, found, sc.Err()
}

// TruncateEvents keeps only the last keep events (retention bound).
func (s *Store) TruncateEvents(_ context.Context, id SessionID, keep int) error {
	if keep <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	path := s.eventsPath(id)
	data, err := os.ReadFile(path) //nolint:gosec // G304: path is store-dir derived
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	lines := splitLines(data)
	if len(lines) <= keep {
		return nil
	}
	kept := lines[len(lines)-keep:]
	var buf []byte
	for _, l := range kept {
		buf = append(buf, l...)
		buf = append(buf, '\n')
	}
	return fileutil.WriteFileAtomic(path, buf, 0o600)
}

func splitLines(data []byte) [][]byte {
	var out [][]byte
	start := 0
	for i, b := range data {
		if b == '\n' {
			if i > start {
				out = append(out, data[start:i])
			}
			start = i + 1
		}
	}
	if start < len(data) {
		out = append(out, data[start:])
	}
	return out
}

// ReplicaState is the local replica's applied cursor for a session: the
// highest event seq folded into the local store, plus freshness metadata.
type ReplicaState struct {
	Session   SessionID `json:"session"`
	Peer      string    `json:"peer"` // replica's own peer id
	Seq       uint64    `json:"seq"`
	Epoch     uint64    `json:"epoch"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (s *Store) replicaPath(id SessionID, peer string) string {
	sum := sha256.Sum256([]byte(id.AgentID + "\x00" + id.SessionKey + "\x00" + peer))
	return filepath.Join(s.dir, "replicas", hex.EncodeToString(sum[:])+".json")
}

// LoadReplicaState returns the replica cursor for (session, peer).
func (s *Store) LoadReplicaState(_ context.Context, id SessionID, peer string) (ReplicaState, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := os.ReadFile(s.replicaPath(id, peer))
	if errors.Is(err, os.ErrNotExist) {
		return ReplicaState{}, false, nil
	}
	if err != nil {
		return ReplicaState{}, false, err
	}
	var st ReplicaState
	if err := json.Unmarshal(data, &st); err != nil {
		return ReplicaState{}, false, err
	}
	return st, true, nil
}

// SaveReplicaState persists the replica cursor.
func (s *Store) SaveReplicaState(_ context.Context, st ReplicaState) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	path := s.replicaPath(st.Session, st.Peer)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	return fileutil.WriteFileAtomic(path, data, 0o600)
}

// ListSessions returns all session ids that have a home record, sorted.
func (s *Store) ListSessions(_ context.Context) ([]SessionID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Records are stored by hash; to enumerate sessions we must read each
	// record file. Bounded by session count which is small in practice.
	entries, err := os.ReadDir(filepath.Join(s.dir, "homes"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []SessionID
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.dir, "homes", e.Name()))
		if err != nil {
			continue
		}
		var rec HomeRecord
		if json.Unmarshal(data, &rec) == nil && rec.Session.SessionKey != "" {
			out = append(out, rec.Session)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out, nil
}
