package evolution_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stpinkie/rhizome/pkg/config"
	"github.com/stpinkie/rhizome/pkg/evolution"
)

func TestLoadAuditTail_ReadsLastNAndSkipsCorrupt(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "evolution-audit.jsonl")
	lines := []string{
		`{"ts":"2026-01-01T00:00:00Z","workspace":"ws","op":"run.started","attrs":{"run_id":"1"}}`,
		`not json`,
		`{"ts":"2026-01-01T00:00:01Z","workspace":"ws","op":"draft.candidate"}`,
		`{"ts":"2026-01-01T00:00:02Z","workspace":"ws","op":"draft.accepted"}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	entries, err := evolution.LoadAuditTail(root, 2)
	if err != nil {
		t.Fatalf("LoadAuditTail: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(entries))
	}
	if entries[0].Op != "draft.candidate" || entries[1].Op != "draft.accepted" {
		t.Fatalf("unexpected ops: %v, %v", entries[0].Op, entries[1].Op)
	}

	all, err := evolution.LoadAuditTail(root, 0)
	if err != nil {
		t.Fatalf("LoadAuditTail all: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("expected 3 valid entries, got %d", len(all))
	}
}

func TestLoadAuditTail_MissingFile(t *testing.T) {
	entries, err := evolution.LoadAuditTail(t.TempDir(), 10)
	if err != nil {
		t.Fatalf("LoadAuditTail: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected empty, got %d", len(entries))
	}
}

func TestRejectDraft_WritesAuditAndEmits(t *testing.T) {
	workspace := t.TempDir()
	store := evolution.NewStore(evolution.NewPaths(workspace, ""))
	draft := evolution.SkillDraft{
		ID:              "draft-test-1",
		WorkspaceID:     workspace,
		CreatedAt:       time.Now(),
		SourceRecordID:  "pattern-1",
		TargetSkillName: "weather",
		Status:          evolution.DraftStatusCandidate,
	}
	if err := store.SaveDrafts([]evolution.SkillDraft{draft}); err != nil {
		t.Fatalf("SaveDrafts: %v", err)
	}

	var emitted []string
	rt, err := evolution.NewRuntime(evolution.RuntimeOptions{
		Config: config.EvolutionConfig{Enabled: true, Mode: "draft"},
		Store:  store,
		Emit: func(kind string, _ map[string]any) {
			emitted = append(emitted, kind)
		},
	})
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}

	if _, err := rt.RejectDraft(workspace, "draft-test-1", "not useful"); err != nil {
		t.Fatalf("RejectDraft: %v", err)
	}

	found := false
	for _, k := range emitted {
		if k == "evolution.draft.rejected" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected evolution.draft.rejected emit, got %v", emitted)
	}

	entries, err := evolution.LoadAuditTailForWorkspace(workspace, "", 10)
	if err != nil {
		t.Fatalf("LoadAuditTailForWorkspace: %v", err)
	}
	if len(entries) != 1 || entries[0].Op != "draft.rejected" {
		t.Fatalf("unexpected audit entries: %+v", entries)
	}
	if entries[0].Attrs["draft_id"] != "draft-test-1" {
		t.Fatalf("unexpected attrs: %+v", entries[0].Attrs)
	}
}

func TestAuditEntry_JSONRoundTrip(t *testing.T) {
	entry := evolution.AuditEntry{
		Timestamp: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Workspace: "/ws",
		Op:        "run.finished",
		Attrs:     map[string]any{"run_id": "r1", "duration_ms": int64(5)},
	}
	data, err := json.Marshal(entry)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var back evolution.AuditEntry
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if back.Op != entry.Op || back.Workspace != entry.Workspace {
		t.Fatalf("round trip mismatch: %+v", back)
	}
}
