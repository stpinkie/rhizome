package gateway

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/stpinkie/rhizome/pkg/agent"
	"github.com/stpinkie/rhizome/pkg/config"
	"github.com/stpinkie/rhizome/pkg/evolution"
	"github.com/stpinkie/rhizome/pkg/rhizome/attest"
	"github.com/stpinkie/rhizome/pkg/rhizome/mesh"
	"github.com/stpinkie/rhizome/pkg/skills"
)

// evolutionHandler exposes the agent self-evolution subsystem on the
// daemon's gateway mux:
//
//	GET  /evolution/status                       config + per-workspace counters
//	GET  /evolution/drafts?workspace=&state=     skill drafts (all workspaces)
//	GET  /evolution/records?workspace=&kind=&limit=  learning records
//	GET  /evolution/skills?workspace=            skill profiles
//	POST /evolution/run                          {workspace|agent|all, dry_run}
//	POST /evolution/prune                        {workspace|agent|all, dry_run}
//	POST /evolution/feedback                     {workspace|agent, signal, record_id|session_key, reason?}
//	POST /evolution/drafts/<id>/accept           {workspace?, force?, attest?}
//	POST /evolution/drafts/<id>/reject           {workspace?, reason?}
//	POST /evolution/skills/<name>/rollback       {workspace?, to?, dry_run?}
//	POST /evolution/skills/<name>/archive        {workspace?}
//	POST /evolution/skills/<name>/restore        {workspace?}
//
// Reads are store-level and cheap; mutations go through the agent loop's
// evolution runtime so draft application uses the production applier path.
type evolutionHandler struct {
	agentLoop *agent.AgentLoop
	cfg       *config.Config
	authToken string
	mesh      *mesh.Mesh
}

func newEvolutionHandler(
	agentLoop *agent.AgentLoop,
	cfg *config.Config,
	authToken string,
	meshInst *mesh.Mesh,
) http.Handler {
	return &evolutionHandler{agentLoop: agentLoop, cfg: cfg, authToken: authToken, mesh: meshInst}
}

func (h *evolutionHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.authorize(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	sub := strings.TrimPrefix(r.URL.Path, "/evolution")
	sub = strings.TrimPrefix(sub, "/")

	switch {
	case sub == "status" && r.Method == http.MethodGet:
		h.handleStatus(w, r)
	case sub == "drafts" && r.Method == http.MethodGet:
		h.handleDrafts(w, r)
	case sub == "records" && r.Method == http.MethodGet:
		h.handleRecords(w, r)
	case sub == "skills" && r.Method == http.MethodGet:
		h.handleSkills(w, r)
	case sub == "activity" && r.Method == http.MethodGet:
		h.handleActivity(w, r)
	case sub == "run" && r.Method == http.MethodPost:
		h.handleRun(w, r)
	case sub == "prune" && r.Method == http.MethodPost:
		h.handlePrune(w, r)
	case sub == "feedback" && r.Method == http.MethodPost:
		h.handleFeedback(w, r)
	case strings.HasPrefix(sub, "drafts/"):
		h.handleDraftAction(w, r, strings.TrimPrefix(sub, "drafts/"))
	case strings.HasPrefix(sub, "skills/"):
		h.handleSkillAction(w, r, strings.TrimPrefix(sub, "skills/"))
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown evolution endpoint"})
	}
}

func (h *evolutionHandler) handleStatus(w http.ResponseWriter, _ *http.Request) {
	evCfg := h.evolutionConfig()
	workspaces := h.workspaces()
	out := map[string]any{
		"enabled":                     evCfg.Enabled,
		"mode":                        evCfg.EffectiveMode(),
		"cold_path_trigger":           evCfg.ColdPathTriggerMode(),
		"cold_path_times":             evCfg.EffectiveColdPathTimes(),
		"state_dir":                   evCfg.StateDir,
		"min_task_count":              evCfg.EffectiveMinTaskCount(),
		"min_success_ratio":           evCfg.EffectiveMinSuccessRatio(),
		"apply_require_review":        evCfg.ApplyRequireReview,
		"apply_max_per_day":           evCfg.EffectiveApplyMaxPerDay(),
		"protected_skills":            evCfg.EffectiveProtectedSkills(),
		"retention_task_records_days": evCfg.EffectiveRetentionTaskRecordsDays(),
		"retention_drafts_days":       evCfg.EffectiveRetentionDraftsDays(),
		"workspaces":                  []any{},
	}
	statuses := make([]any, 0, len(workspaces))
	for _, ws := range workspaces {
		wsStatus, err := evolution.SummarizeWorkspace(h.storeFor(ws), ws)
		if err != nil {
			statuses = append(statuses, map[string]any{
				"workspace": ws,
				"error":     err.Error(),
			})
			continue
		}
		statuses = append(statuses, wsStatus)
	}
	out["workspaces"] = statuses
	if h.agentLoop != nil {
		if runs := h.agentLoop.EvolutionLastRuns(); len(runs) > 0 {
			out["last_runs"] = runs
		}
	}
	// Persisted run history: the audit trail survives restarts, unlike the
	// in-memory last_runs above.
	if recent := h.recentRunFinishes(10); len(recent) > 0 {
		out["recent_runs"] = recent
	}
	writeJSON(w, http.StatusOK, out)
}

// recentRunFinishes returns the newest run.finished audit entries across
// all known evolution state roots, newest-first.
func (h *evolutionHandler) recentRunFinishes(limit int) []evolution.AuditEntry {
	entries, err := h.auditEntries("", limit*4, "run.finished")
	if err != nil || len(entries) == 0 {
		return nil
	}
	if len(entries) > limit {
		entries = entries[:limit]
	}
	return entries
}

// handleActivity serves GET /evolution/activity?workspace=&tail=&kind= —
// the persisted evolution audit trail (Track 155).
func (h *evolutionHandler) handleActivity(w http.ResponseWriter, r *http.Request) {
	workspace := evolution.ResolveWorkspacePath(r.URL.Query().Get("workspace"))
	tail := 50
	if raw := r.URL.Query().Get("tail"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			tail = n
		}
	}
	if tail > 500 {
		tail = 500
	}
	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	kind = strings.TrimPrefix(kind, "evolution.")
	entries, err := h.auditEntries(workspace, tail, kind)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"activity": entries})
}

// auditEntries merges audit tails across the relevant state roots. A shared
// state_dir produces one file serving every workspace — dedup roots so the
// same file is not read once per workspace. Entries are filtered by op
// prefix ("run." matches run.started/run.finished) and returned
// newest-first.
func (h *evolutionHandler) auditEntries(workspace string, tail int, opPrefix string) ([]evolution.AuditEntry, error) {
	workspaces := h.workspaces()
	if workspace != "" {
		workspaces = []string{workspace}
	}
	var stateDir string
	if h.cfg != nil {
		stateDir = h.cfg.Evolution.StateDir
	}
	seenRoots := make(map[string]struct{})
	merged := make([]evolution.AuditEntry, 0, tail)
	for _, ws := range workspaces {
		root := evolution.NewPaths(ws, stateDir).RootDir
		if _, ok := seenRoots[root]; ok {
			continue
		}
		seenRoots[root] = struct{}{}
		entries, err := evolution.LoadAuditTail(root, tail)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if workspace != "" && e.Workspace != "" && e.Workspace != workspace {
				continue
			}
			if opPrefix != "" && !strings.HasPrefix(e.Op, opPrefix) {
				continue
			}
			merged = append(merged, e)
		}
	}
	evolution.SortAuditEntries(merged)
	if len(merged) > tail {
		merged = merged[:tail]
	}
	return merged, nil
}

func (h *evolutionHandler) handleDrafts(w http.ResponseWriter, r *http.Request) {
	workspace := evolution.ResolveWorkspacePath(r.URL.Query().Get("workspace"))
	stateFilter := strings.TrimSpace(r.URL.Query().Get("state"))

	var states []evolution.DraftStatus
	if stateFilter != "" {
		for _, part := range strings.Split(stateFilter, ",") {
			if s := strings.TrimSpace(part); s != "" {
				states = append(states, evolution.DraftStatus(s))
			}
		}
	}

	workspaces := h.workspaces()
	if workspace != "" {
		workspaces = []string{workspace}
	}
	drafts := make([]evolution.SkillDraft, 0)
	for _, ws := range workspaces {
		list, err := evolution.SortedDrafts(h.storeFor(ws), ws, states...)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		drafts = append(drafts, list...)
	}
	writeJSON(w, http.StatusOK, map[string]any{"drafts": drafts})
}

func (h *evolutionHandler) handleRecords(w http.ResponseWriter, r *http.Request) {
	workspace := evolution.ResolveWorkspacePath(r.URL.Query().Get("workspace"))
	kind := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("kind")))
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > 500 {
		limit = 500
	}

	workspaces := h.workspaces()
	if workspace != "" {
		workspaces = []string{workspace}
	}
	// A shared state_dir serves every workspace the same store: filter
	// records to the workspace being read and dedup across the loop.
	seen := make(map[string]struct{})
	records := make([]evolution.LearningRecord, 0)
	for _, ws := range workspaces {
		list, err := evolution.LoadRecordsByKind(h.storeFor(ws), kind)
		if err != nil {
			status := http.StatusInternalServerError
			if strings.HasPrefix(err.Error(), "kind must be") {
				status = http.StatusBadRequest
			}
			writeJSON(w, status, map[string]string{"error": err.Error()})
			return
		}
		for _, rec := range list {
			if rec.WorkspaceID != "" && rec.WorkspaceID != ws {
				continue
			}
			key := rec.WorkspaceID + "\x00" + rec.ID
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			records = append(records, rec)
		}
	}
	if len(records) > limit {
		records = records[len(records)-limit:]
	}
	writeJSON(w, http.StatusOK, map[string]any{"records": records})
}

func (h *evolutionHandler) handleSkills(w http.ResponseWriter, r *http.Request) {
	workspace := evolution.ResolveWorkspacePath(r.URL.Query().Get("workspace"))
	workspaces := h.workspaces()
	if workspace != "" {
		workspaces = []string{workspace}
	}
	profiles := make([]evolution.SkillProfile, 0)
	seen := make(map[string]struct{})
	for _, ws := range workspaces {
		list, err := h.storeFor(ws).LoadProfiles()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		for _, p := range list {
			if p.WorkspaceID != ws && p.WorkspaceID != "" {
				continue
			}
			key := p.WorkspaceID + "\x00" + p.SkillName
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			profiles = append(profiles, p)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"skills": profiles})
}

// handleRun executes (or previews) a manual cold-path run. The run itself is
// synchronous on the request context so the CLI can report a summary; draft
// generation calls the configured LLM, so this can take minutes.
func (h *evolutionHandler) handleRun(w http.ResponseWriter, r *http.Request) {
	if h.agentLoop == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "agent loop unavailable"})
		return
	}
	var req struct {
		Workspace string `json:"workspace"`
		Agent     string `json:"agent"`
		All       bool   `json:"all"`
		DryRun    bool   `json:"dry_run"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil &&
		!errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	workspaces, err := h.resolveRunTargets(req.Workspace, req.Agent, req.All)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	results := make([]evolution.ColdPathRunSummary, 0, len(workspaces))
	for _, ws := range workspaces {
		if req.DryRun {
			preview, err := h.agentLoop.PreviewEvolutionColdPath(ws)
			if err != nil {
				results = append(results, evolution.ColdPathRunSummary{
					Workspace: ws, DryRun: true, Error: err.Error(),
				})
				continue
			}
			results = append(results, preview)
			continue
		}
		summary, err := h.agentLoop.RunEvolutionColdPath(r.Context(), ws)
		if err != nil && summary.Workspace == "" {
			summary = evolution.ColdPathRunSummary{Workspace: ws}
		}
		if err != nil && summary.Error == "" {
			summary.Error = err.Error()
		}
		results = append(results, summary)
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

// handlePrune runs the retention sweep — or counts it under dry_run — over
// the resolved workspaces.
func (h *evolutionHandler) handlePrune(w http.ResponseWriter, r *http.Request) {
	if h.agentLoop == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "agent loop unavailable"})
		return
	}
	var req struct {
		Workspace string `json:"workspace"`
		Agent     string `json:"agent"`
		All       bool   `json:"all"`
		DryRun    bool   `json:"dry_run"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil &&
		!errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	workspaces, err := h.resolveRunTargets(req.Workspace, req.Agent, req.All)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	results := make([]evolution.PruneSummary, 0, len(workspaces))
	for _, ws := range workspaces {
		summary, err := h.agentLoop.PruneEvolutionState(ws, req.DryRun)
		if err != nil {
			summary = evolution.PruneSummary{Workspace: ws, DryRun: req.DryRun}
			writeJSON(w, http.StatusInternalServerError, map[string]any{
				"error":   err.Error(),
				"results": append(results, summary),
			})
			return
		}
		results = append(results, summary)
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

// handleFeedback writes an operator feedback record — good/bad against a
// task record or session, defaulting to the workspace's most recent task
// record.
func (h *evolutionHandler) handleFeedback(w http.ResponseWriter, r *http.Request) {
	if h.agentLoop == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "agent loop unavailable"})
		return
	}
	var req struct {
		Workspace  string `json:"workspace"`
		Agent      string `json:"agent"`
		Signal     string `json:"signal"`
		RecordID   string `json:"record_id"`
		SessionKey string `json:"session_key"`
		Reason     string `json:"reason"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if !evolution.IsValidFeedbackSignal(req.Signal) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "signal must be good|bad"})
		return
	}
	workspaces, err := h.resolveRunTargets(req.Workspace, req.Agent, false)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if len(workspaces) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "no workspace resolved"})
		return
	}
	record, err := h.agentLoop.RecordEvolutionFeedback(
		workspaces[0], req.Signal, req.RecordID, req.SessionKey, req.Reason)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, evolution.ErrFeedbackTarget) ||
			strings.Contains(err.Error(), "signal must be") {
			status = http.StatusBadRequest
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"feedback": record})
}

func (h *evolutionHandler) handleDraftAction(w http.ResponseWriter, r *http.Request, rest string) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if h.agentLoop == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "agent loop unavailable"})
		return
	}
	id, action, found := strings.Cut(strings.TrimSuffix(rest, "/"), "/")
	if !found || id == "" || (action != "accept" && action != "reject") {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown draft endpoint"})
		return
	}
	var req struct {
		Workspace string `json:"workspace"`
		Force     bool   `json:"force"`
		Reason    string `json:"reason"`
		Attest    bool   `json:"attest"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req)

	workspace, err := h.resolveDraftWorkspace(req.Workspace, id)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	var draft evolution.SkillDraft
	switch action {
	case "accept":
		draft, err = h.agentLoop.AcceptEvolutionDraft(r.Context(), workspace, id, req.Force)
	case "reject":
		draft, err = h.agentLoop.RejectEvolutionDraft(workspace, id, req.Reason)
	}
	if err != nil {
		status := http.StatusInternalServerError
		if strings.Contains(err.Error(), "not found") || strings.Contains(err.Error(), "not reviewable") {
			status = http.StatusBadRequest
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}

	resp := map[string]any{"draft": draft}
	// --attest: mint a review receipt bound to the draft fingerprint and
	// link it into .evolution-origin.json. The draft is already applied at
	// this point, so an attest failure degrades to the v0.18.0 self-claim
	// provenance and is reported, never rolled back.
	if action == "accept" && req.Attest {
		attID, attErr := h.attestDraftAccept(workspace, draft)
		if attErr != nil {
			resp["attestation_error"] = attErr.Error()
		} else {
			resp["attestation_id"] = attID
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// attestDraftAccept mints a review attestation bound to the accepted
// draft's fingerprint and writes review_attestation_id into the skill's
// .evolution-origin.json marker.
func (h *evolutionHandler) attestDraftAccept(
	workspace string,
	draft evolution.SkillDraft,
) (string, error) {
	if h.mesh == nil || h.mesh.AttestStore() == nil {
		return "", fmt.Errorf("attestations not configured")
	}
	fp := draftFingerprint(draft)
	a := &attest.Attestation{
		Kind:    attest.KindReview,
		Subject: fp,
		Payload: attest.MarshalPayload(map[string]any{
			"draft_id":  draft.ID,
			"skill":     draft.TargetSkillName,
			"workspace": draft.WorkspaceID,
		}),
	}
	signed, err := h.mesh.IssueAttestation(a)
	if err != nil {
		return "", err
	}

	skillDir := filepath.Join(workspace, "skills", draft.TargetSkillName)
	meta, err := skills.ReadEvolutionOrigin(skillDir)
	if err != nil {
		return signed.ID, fmt.Errorf("attestation minted but origin marker unreadable: %w", err)
	}
	meta.ReviewAttestationID = signed.ID
	if err := skills.WriteEvolutionOrigin(skillDir, meta); err != nil {
		return signed.ID, fmt.Errorf("attestation minted but origin marker update failed: %w", err)
	}
	return signed.ID, nil
}

// draftFingerprint is the stable "sha256:" subject an attestation binds
// to: the draft id plus its applied content identity.
func draftFingerprint(d evolution.SkillDraft) string {
	applied := int64(0)
	if d.AppliedAt != nil {
		applied = d.AppliedAt.UnixMilli()
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{
		d.ID, d.TargetSkillName, d.BodyOrPatch,
		fmt.Sprintf("%d", applied),
	}, "|")))
	return "sha256:" + hex.EncodeToString(sum[:16])
}

// handleSkillAction executes POST /evolution/skills/<name>/<action> —
// "rollback", "archive", or "restore".
func (h *evolutionHandler) handleSkillAction(w http.ResponseWriter, r *http.Request, rest string) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if h.agentLoop == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "agent loop unavailable"})
		return
	}
	name, action, found := strings.Cut(strings.TrimSuffix(rest, "/"), "/")
	if !found || name == "" ||
		(action != "rollback" && action != "archive" && action != "restore") {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown skill endpoint"})
		return
	}
	var req struct {
		Workspace string `json:"workspace"`
		To        string `json:"to"`
		DryRun    bool   `json:"dry_run"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req)

	workspace, err := h.resolveSkillWorkspace(req.Workspace, name)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if action == "rollback" {
		result, err := h.agentLoop.RollbackEvolutionSkill(
			r.Context(), workspace, name, evolution.RollbackRequest{To: req.To, DryRun: req.DryRun})
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, evolution.ErrRollbackUnavailable) ||
				strings.Contains(err.Error(), "skill name") {
				status = http.StatusBadRequest
			}
			writeJSON(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"rollback": result})
		return
	}

	var target evolution.SkillStatus
	if action == "archive" {
		target = evolution.SkillStatusArchived
	} else {
		target = evolution.SkillStatusActive
	}
	profile, err := h.agentLoop.TransitionEvolutionSkill(workspace, name, target)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, evolution.ErrSkillTransition) ||
			strings.Contains(err.Error(), "no profile") {
			status = http.StatusBadRequest
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"skill": profile})
}

// resolveSkillWorkspace locates the workspace owning a skill profile: the
// explicit workspace when given, else the single workspace whose profile
// store names the skill.
func (h *evolutionHandler) resolveSkillWorkspace(workspace, skillName string) (string, error) {
	if workspace != "" {
		return evolution.ResolveWorkspacePath(workspace), nil
	}
	var matched []string
	for _, ws := range h.workspaces() {
		profiles, err := h.storeFor(ws).LoadProfiles()
		if err != nil {
			continue
		}
		for _, p := range profiles {
			if p.SkillName == skillName {
				matched = append(matched, ws)
				break
			}
		}
	}
	switch len(matched) {
	case 0:
		// No profile is not itself fatal — backups can exist without one —
		// but the daemon still needs a workspace to operate on; default it.
		return h.defaultWorkspace(), nil
	case 1:
		return matched[0], nil
	default:
		return "", fmt.Errorf("skill %q matches multiple workspaces; pass workspace", skillName)
	}
}

// resolveRunTargets turns the run request's targeting fields into concrete
// workspace paths.
func (h *evolutionHandler) resolveRunTargets(workspace, agentID string, all bool) ([]string, error) {
	switch {
	case all:
		return h.workspaces(), nil
	case workspace != "":
		return []string{evolution.ResolveWorkspacePath(workspace)}, nil
	case agentID != "":
		ws, ok := evolution.AgentWorkspace(h.cfg, agentID)
		if !ok {
			return nil, fmt.Errorf("unknown agent %q", agentID)
		}
		return []string{ws}, nil
	default:
		return []string{h.defaultWorkspace()}, nil
	}
}

// resolveDraftWorkspace locates the workspace owning draftID: the explicit
// workspace when given, else the single matching store across known
// workspaces.
func (h *evolutionHandler) resolveDraftWorkspace(workspace, draftID string) (string, error) {
	if workspace != "" {
		return evolution.ResolveWorkspacePath(workspace), nil
	}
	var matched []string
	for _, ws := range h.workspaces() {
		drafts, err := evolution.SortedDrafts(h.storeFor(ws), ws)
		if err != nil {
			continue
		}
		for _, d := range drafts {
			if d.ID == draftID || strings.HasPrefix(d.ID, draftID) {
				matched = append(matched, ws)
				break
			}
		}
	}
	switch len(matched) {
	case 0:
		return "", fmt.Errorf("draft %q not found in any workspace", draftID)
	case 1:
		return matched[0], nil
	default:
		return "", fmt.Errorf("draft id %q matches multiple workspaces; pass workspace", draftID)
	}
}

func (h *evolutionHandler) workspaces() []string {
	seen := make(map[string]struct{})
	out := make([]string, 0, 4)
	for _, ws := range evolution.ConfigWorkspaces(h.cfg) {
		if _, ok := seen[ws]; !ok && ws != "" {
			seen[ws] = struct{}{}
			out = append(out, ws)
		}
	}
	if h.agentLoop != nil {
		for _, ws := range h.agentLoop.EvolutionWorkspaces() {
			if _, ok := seen[ws]; !ok && ws != "" {
				seen[ws] = struct{}{}
				out = append(out, ws)
			}
		}
	}
	return out
}

func (h *evolutionHandler) defaultWorkspace() string {
	if h.cfg == nil {
		return ""
	}
	return h.cfg.WorkspacePath()
}

func (h *evolutionHandler) evolutionConfig() config.EvolutionConfig {
	if h.cfg == nil {
		return config.EvolutionConfig{}
	}
	return h.cfg.Evolution
}

func (h *evolutionHandler) storeFor(workspace string) *evolution.Store {
	var stateDir string
	if h.cfg != nil {
		stateDir = h.cfg.Evolution.StateDir
	}
	return evolution.NewStore(evolution.NewPaths(workspace, stateDir))
}

func (h *evolutionHandler) authorize(r *http.Request) bool {
	if h.authToken == "" {
		return false
	}
	given := extractBearerToken(r.Header.Get("Authorization"))
	return given != "" && subtle.ConstantTimeCompare([]byte(given), []byte(h.authToken)) == 1
}
