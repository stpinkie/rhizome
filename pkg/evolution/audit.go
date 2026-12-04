package evolution

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Evolution observability (Track 155): every state transition the runtime
// drives lands in two places — a runtime event on the agent loop's bus
// (evolution.* kinds) and an append-only JSONL audit trail under the
// evolution state dir. The audit file is the durable record; it survives
// daemon restarts and is readable daemonless.

const (
	auditMaxBytes  = 10 << 20 // 10 MB before rotation
	auditKeepFiles = 3

	auditFileName = "evolution-audit.jsonl"
)

// AuditEntry is one line of the evolution audit trail.
type AuditEntry struct {
	Timestamp time.Time      `json:"ts"`
	Workspace string         `json:"workspace"`
	Op        string         `json:"op"`
	Attrs     map[string]any `json:"attrs,omitempty"`
}

// auditLogger appends JSONL entries with size-based rotation — same shape
// as the mesh audit trail.
type auditLogger struct {
	mu      sync.Mutex
	path    string
	maxSize int64
	keep    int
}

func newAuditLogger(path string) *auditLogger {
	return &auditLogger{path: path, maxSize: auditMaxBytes, keep: auditKeepFiles}
}

// append writes one entry. Failures are silent — observability must never
// break evolution runs.
func (l *auditLogger) append(entry AuditEntry) {
	if l == nil || l.path == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	if info, err := os.Stat(l.path); err == nil && info.Size() > l.maxSize {
		l.rotateLocked()
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	data, err := json.Marshal(entry)
	if err != nil {
		return
	}
	_, _ = f.Write(append(data, '\n'))
}

func (l *auditLogger) rotateLocked() {
	_ = os.Remove(fmt.Sprintf("%s.%d", l.path, l.keep))
	for i := l.keep - 1; i >= 1; i-- {
		old := fmt.Sprintf("%s.%d", l.path, i)
		newer := fmt.Sprintf("%s.%d", l.path, i+1)
		_ = os.Remove(newer)
		_ = os.Rename(old, newer)
	}
	_ = os.Remove(l.path + ".1")
	_ = os.Rename(l.path, l.path+".1")
}

// auditLogPath resolves the audit trail location for a workspace's
// evolution state root. A shared state_dir override means one file serves
// every workspace; entries carry the workspace field for filtering.
func auditLogPath(paths Paths) string {
	return filepath.Join(paths.RootDir, auditFileName)
}

// auditLoggerFor returns the cached logger for the workspace's state root,
// creating it on first use. Safe for concurrent callers.
func (rt *Runtime) auditLoggerFor(workspace string) *auditLogger {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.auditLoggers == nil {
		rt.auditLoggers = make(map[string]*auditLogger)
	}
	root := NewPaths(workspace, rt.cfg.StateDir).RootDir
	if l, ok := rt.auditLoggers[root]; ok {
		return l
	}
	l := newAuditLogger(auditLogPath(NewPaths(workspace, rt.cfg.StateDir)))
	rt.auditLoggers[root] = l
	return l
}

// observe records one evolution lifecycle event: it appends an audit entry
// and forwards a runtime event through the configured emitter (nil-safe —
// daemonless runtimes still get the audit trail).
func (rt *Runtime) observe(workspace, op string, attrs map[string]any) {
	if rt == nil {
		return
	}
	entry := AuditEntry{
		Timestamp: rt.now(),
		Workspace: workspace,
		Op:        op,
		Attrs:     attrs,
	}
	rt.auditLoggerFor(workspace).append(entry)
	if rt.emit != nil {
		merged := make(map[string]any, len(attrs)+2)
		for k, v := range attrs {
			merged[k] = v
		}
		merged["workspace"] = workspace
		merged["op"] = op
		rt.emit("evolution."+op, merged)
	}
}

// SetEmit installs the runtime-event sink (called once after the agent
// loop's event bus exists — the bridge is constructed before it).
func (rt *Runtime) SetEmit(emit func(kind string, attrs map[string]any)) {
	if rt == nil {
		return
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.emit = emit
}

// LoadAuditTail reads the last limit entries from an evolution audit file,
// returning them oldest-first. Missing files yield an empty slice.
func LoadAuditTail(rootDir string, limit int) ([]AuditEntry, error) {
	path := filepath.Join(rootDir, auditFileName)
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = f.Close() }()

	// Audit files are append-only JSONL; read all lines and keep the tail.
	// Files are rotation-bounded (≤ ~10MB live + 3 archives), so a full scan
	// stays cheap relative to the alternative of byte-offset bookkeeping.
	var entries []AuditEntry
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var entry AuditEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			continue // tolerate partial/corrupt lines
		}
		entries = append(entries, entry)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if limit > 0 && len(entries) > limit {
		entries = entries[len(entries)-limit:]
	}
	return entries, nil
}

// LoadAuditTailForWorkspace resolves the state root for workspace and reads
// its audit tail.
func LoadAuditTailForWorkspace(workspace, stateDirOverride string, limit int) ([]AuditEntry, error) {
	return LoadAuditTail(NewPaths(workspace, stateDirOverride).RootDir, limit)
}

// SortAuditEntries orders entries newest-first by timestamp.
func SortAuditEntries(entries []AuditEntry) {
	sort.SliceStable(entries, func(i, j int) bool {
		return entries[i].Timestamp.After(entries[j].Timestamp)
	})
}
