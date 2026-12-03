package agent

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stpinkie/rhizome/pkg/config"
	runtimeevents "github.com/stpinkie/rhizome/pkg/events"
	"github.com/stpinkie/rhizome/pkg/evolution"
	"github.com/stpinkie/rhizome/pkg/logger"
	"github.com/stpinkie/rhizome/pkg/providers"
)

type evolutionBridge struct {
	cfg            config.EvolutionConfig
	registry       *AgentRegistry
	runtime        *evolution.Runtime
	coldPathRunner *evolution.ColdPathRunner
	runtimeSub     runtimeevents.Subscription
	bgCtx          context.Context
	cancel         context.CancelFunc
	closeMu        sync.Mutex
	closed         bool
	wg             sync.WaitGroup
	isCurrent      func(*evolutionBridge) bool

	scheduledMu         sync.Mutex
	scheduledWorkspaces map[string]struct{}

	runsMu     sync.Mutex
	runHistory map[string]EvolutionRunRecord
}

const evolutionDirectDeliveryAttr = "evolution_direct_delivery"

func newEvolutionBridge(
	registry *AgentRegistry,
	cfg *config.Config,
	provider providers.LLMProvider,
) (*evolutionBridge, error) {
	if cfg == nil {
		return nil, nil
	}

	modelID := resolvedEvolutionModelID(cfg, provider)
	runtime, err := evolution.NewRuntime(evolution.RuntimeOptions{
		Config: cfg.Evolution,
		PatternClusterer: evolution.NewLLMPatternClusterer(
			provider,
			modelID,
			evolution.NewHeuristicPatternClusterer(cfg.Evolution.EffectiveMinTaskCount(), nil),
			cfg.Evolution.EffectiveMinTaskCount(),
			nil,
		),
		GeneratorFactory: func(workspace string) evolution.DraftGenerator {
			return evolution.NewDraftGeneratorForWorkspace(workspace, provider, modelID)
		},
		SuccessJudgeFactory: func(workspace string) evolution.SuccessJudge {
			return evolution.NewLLMTaskSuccessJudge(provider, modelID, &evolution.HeuristicSuccessJudge{})
		},
		ApplierFactory: func(workspace string) *evolution.Applier {
			return evolution.NewApplier(evolution.NewPaths(workspace, cfg.Evolution.StateDir), nil)
		},
	})
	if err != nil {
		return nil, err
	}
	bgCtx, cancel := context.WithCancel(context.Background())

	bridge := &evolutionBridge{
		cfg:      cfg.Evolution,
		registry: registry,
		runtime:  runtime,
		bgCtx:    bgCtx,
		cancel:   cancel,
	}
	if cfg.Evolution.RunsColdPathAutomatically() {
		bridge.coldPathRunner = evolution.NewColdPathRunnerWithErrorHandler(runtime, func(err error) {
			logger.WarnCF("agent", "Cold path run failed", map[string]any{
				"error": err.Error(),
			})
		})
	}
	if cfg.Evolution.RunsColdPathScheduled() {
		bridge.startScheduledColdPath(cfg.Agents.Defaults.Workspace, cfg.Evolution.EffectiveColdPathTimes())
		bridge.rememberScheduledColdPathWorkspaces(registryWorkspaces(registry))
	}

	return bridge, nil
}

func resolvedEvolutionModelID(cfg *config.Config, provider providers.LLMProvider) string {
	if cfg != nil {
		if modelID := cfg.Agents.Defaults.GetModelName(); modelID != "" {
			return modelID
		}
	}
	if provider != nil {
		return provider.GetDefaultModel()
	}
	return ""
}

func (b *evolutionBridge) Close() error {
	if b == nil {
		return nil
	}

	if b.runtimeSub != nil {
		if err := b.runtimeSub.Close(); err != nil {
			logger.WarnCF("agent", "Failed to close evolution runtime subscription", map[string]any{
				"error": err.Error(),
			})
		}
		<-b.runtimeSub.Done()
	}

	b.closeMu.Lock()
	alreadyClosed := b.closed
	b.closed = true
	b.closeMu.Unlock()
	if alreadyClosed {
		return nil
	}
	if b.cancel != nil {
		b.cancel()
	}
	var closeErr error
	if b.coldPathRunner != nil {
		closeErr = b.coldPathRunner.Close()
	}
	b.wg.Wait()
	return closeErr
}

func (b *evolutionBridge) OnEvent(_ context.Context, evt Event) error {
	if b == nil || !b.cfg.Enabled || b.runtime == nil {
		return nil
	}

	switch evt.Kind {
	case EventKindTurnEnd:
		payload, ok := evt.Payload.(TurnEndPayload)
		if !ok {
			return nil
		}
		b.handleTurnEndAsync(evt.Meta, payload)
		return nil
	}

	return nil
}

func (b *evolutionBridge) OnRuntimeEvent(_ context.Context, evt runtimeevents.Event) error {
	if b == nil || !b.cfg.Enabled || b.runtime == nil || evt.Kind != runtimeevents.KindAgentTurnEnd {
		return nil
	}
	if b.isCurrent != nil && !b.isCurrent(b) {
		return nil
	}
	if deliveredDirectly, _ := evt.Attrs[evolutionDirectDeliveryAttr].(bool); deliveredDirectly {
		return nil
	}
	payload, ok := evt.Payload.(TurnEndPayload)
	if !ok {
		return nil
	}
	b.handleTurnEndAsync(hookMetaFromRuntimeEvent(evt), payload)
	return nil
}

func (b *evolutionBridge) handleRuntimeTurnEnd(evt runtimeevents.Event) bool {
	if b == nil || !b.cfg.Enabled || b.runtime == nil || evt.Kind != runtimeevents.KindAgentTurnEnd {
		return false
	}
	payload, ok := evt.Payload.(TurnEndPayload)
	if !ok {
		return false
	}
	return b.handleTurnEndAsync(hookMetaFromRuntimeEvent(evt), payload)
}

func (b *evolutionBridge) handleTurnEndAsync(meta EventMeta, payload TurnEndPayload) bool {
	if b == nil || b.runtime == nil {
		return false
	}

	input := evolution.TurnCaseInput{
		Workspace:             payload.Workspace,
		WorkspaceID:           payload.Workspace,
		TurnID:                meta.TurnID,
		SessionKey:            meta.SessionKey,
		AgentID:               meta.AgentID,
		Status:                string(payload.Status),
		UserMessage:           payload.UserMessage,
		FinalContent:          payload.FinalContent,
		ToolKinds:             append([]string(nil), payload.ToolKinds...),
		ToolExecutions:        toEvolutionToolExecutions(payload.ToolExecutions),
		ActiveSkillNames:      append([]string(nil), payload.ActiveSkills...),
		AttemptedSkillNames:   append([]string(nil), payload.AttemptedSkills...),
		FinalSuccessfulPath:   append([]string(nil), payload.FinalSuccessfulPath...),
		SkillContextSnapshots: toEvolutionSkillContextSnapshots(payload.SkillContextSnapshots),
	}
	if isEvolutionHeartbeatInput(input) {
		return false
	}
	b.rememberScheduledColdPathWorkspace(input.Workspace)

	b.closeMu.Lock()
	if b.closed {
		b.closeMu.Unlock()
		return false
	}
	b.wg.Add(1)
	b.closeMu.Unlock()
	go func() {
		defer b.wg.Done()
		if err := b.runtime.FinalizeTurn(b.bgCtx, input); err != nil {
			logger.WarnCF("agent", "Evolution finalize turn failed", map[string]any{
				"error":     err.Error(),
				"turn_id":   input.TurnID,
				"workspace": input.Workspace,
			})
			return
		}
		if b.coldPathRunner != nil && b.cfg.RunsColdPathAfterTurn() {
			if b.coldPathRunner.Trigger(input.Workspace) {
				b.recordRun(input.Workspace, "after_turn", "trigger", "")
			}
		}
	}()
	return true
}

func isEvolutionHeartbeatInput(input evolution.TurnCaseInput) bool {
	return strings.EqualFold(strings.TrimSpace(input.SessionKey), "heartbeat")
}

func (b *evolutionBridge) subscribeRuntimeEvents(ch runtimeevents.EventChannel) error {
	if b == nil || ch == nil {
		return nil
	}
	sub, err := ch.Source("agent").OfKind(runtimeevents.KindAgentTurnEnd).Subscribe(
		b.bgCtx,
		runtimeevents.SubscribeOptions{
			Name:         "evolution-bridge",
			Buffer:       hookObserverBufferSize,
			Backpressure: runtimeevents.Block,
			Concurrency:  runtimeevents.Locked,
		},
		func(ctx context.Context, evt runtimeevents.Event) error {
			return b.OnRuntimeEvent(ctx, evt)
		},
	)
	if err != nil {
		return err
	}
	b.runtimeSub = sub
	return nil
}

func (b *evolutionBridge) setCurrentCheck(check func(*evolutionBridge) bool) {
	if b == nil {
		return
	}
	b.closeMu.Lock()
	defer b.closeMu.Unlock()
	b.isCurrent = check
}

// setEmit wires the evolution runtime's lifecycle events onto the agent
// loop's runtime event bus. Called after the bus exists — the bridge is
// constructed before AgentLoop owns one.
func (b *evolutionBridge) setEmit(bus runtimeevents.Bus) {
	if b == nil || b.runtime == nil || bus == nil {
		return
	}
	b.runtime.SetEmit(func(kind string, attrs map[string]any) {
		bus.PublishNonBlocking(runtimeevents.Event{
			Kind:     runtimeevents.Kind(kind),
			Source:   runtimeevents.Source{Component: "evolution"},
			Severity: runtimeevents.SeverityInfo,
			Attrs:    attrs,
		})
	})
}

func (b *evolutionBridge) startScheduledColdPath(workspace string, times []string) {
	if b == nil || b.coldPathRunner == nil || len(times) == 0 {
		return
	}
	b.rememberScheduledColdPathWorkspace(workspace)
	schedule := parseColdPathSchedule(times)
	if len(schedule) == 0 {
		logger.WarnCF("agent", "No valid evolution cold path schedule times configured", map[string]any{
			"times": times,
		})
		return
	}

	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		for {
			now := time.Now()
			next := nextColdPathScheduledTime(now, schedule)
			timer := time.NewTimer(time.Until(next))
			select {
			case <-timer.C:
				for _, workspace := range b.scheduledColdPathWorkspaces() {
					if b.coldPathRunner.Trigger(workspace) {
						b.recordRun(workspace, "scheduled", "trigger", "")
					}
				}
			case <-b.bgCtx.Done():
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				return
			}
		}
	}()
}

func (b *evolutionBridge) rememberScheduledColdPathWorkspace(workspace string) {
	if b == nil || !b.cfg.RunsColdPathScheduled() {
		return
	}
	workspace = strings.TrimSpace(workspace)
	if workspace == "" {
		return
	}
	b.scheduledMu.Lock()
	defer b.scheduledMu.Unlock()
	if b.scheduledWorkspaces == nil {
		b.scheduledWorkspaces = make(map[string]struct{})
	}
	b.scheduledWorkspaces[workspace] = struct{}{}
}

func (b *evolutionBridge) rememberScheduledColdPathWorkspaces(workspaces []string) {
	for _, workspace := range workspaces {
		b.rememberScheduledColdPathWorkspace(workspace)
	}
}

func (b *evolutionBridge) scheduledColdPathWorkspaces() []string {
	if b == nil {
		return nil
	}
	b.scheduledMu.Lock()
	defer b.scheduledMu.Unlock()
	out := make([]string, 0, len(b.scheduledWorkspaces))
	for workspace := range b.scheduledWorkspaces {
		out = append(out, workspace)
	}
	sort.Strings(out)
	return out
}

func registryWorkspaces(registry *AgentRegistry) []string {
	if registry == nil {
		return nil
	}
	registry.mu.RLock()
	defer registry.mu.RUnlock()

	out := make([]string, 0, len(registry.agents))
	seen := make(map[string]struct{}, len(registry.agents))
	for _, agent := range registry.agents {
		if agent == nil {
			continue
		}
		workspace := strings.TrimSpace(agent.Workspace)
		if workspace == "" {
			continue
		}
		if _, ok := seen[workspace]; ok {
			continue
		}
		seen[workspace] = struct{}{}
		out = append(out, workspace)
	}
	sort.Strings(out)
	return out
}

type coldPathScheduleTime struct {
	hour   int
	minute int
}

func parseColdPathSchedule(values []string) []coldPathScheduleTime {
	out := make([]coldPathScheduleTime, 0, len(values))
	seen := make(map[coldPathScheduleTime]struct{}, len(values))
	for _, value := range values {
		parts := strings.Split(strings.TrimSpace(value), ":")
		if len(parts) != 2 {
			continue
		}
		hour, err := strconv.Atoi(parts[0])
		if err != nil || hour < 0 || hour > 23 {
			continue
		}
		minute, err := strconv.Atoi(parts[1])
		if err != nil || minute < 0 || minute > 59 {
			continue
		}
		item := coldPathScheduleTime{hour: hour, minute: minute}
		if _, ok := seen[item]; ok {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].hour != out[j].hour {
			return out[i].hour < out[j].hour
		}
		return out[i].minute < out[j].minute
	})
	return out
}

func nextColdPathScheduledTime(now time.Time, schedule []coldPathScheduleTime) time.Time {
	for _, item := range schedule {
		candidate := time.Date(now.Year(), now.Month(), now.Day(), item.hour, item.minute, 0, 0, now.Location())
		if candidate.After(now) {
			return candidate
		}
	}
	first := schedule[0]
	tomorrow := now.AddDate(0, 0, 1)
	return time.Date(tomorrow.Year(), tomorrow.Month(), tomorrow.Day(), first.hour, first.minute, 0, 0, now.Location())
}

// workspaces returns every workspace with a live registered agent.
func (b *evolutionBridge) workspaces() []string {
	if b == nil {
		return nil
	}
	return registryWorkspaces(b.registry)
}

// runColdPathSummary executes one cold-path run synchronously — the manual
// trigger path behind `rhizome evolution run` and POST /evolution/run.
func (b *evolutionBridge) runColdPathSummary(
	ctx context.Context,
	workspace string,
) (evolution.ColdPathRunSummary, error) {
	if b == nil || b.runtime == nil {
		return evolution.ColdPathRunSummary{Workspace: workspace}, errors.New("evolution runtime unavailable")
	}
	workspace = strings.TrimSpace(workspace)
	if workspace == "" {
		return evolution.ColdPathRunSummary{}, errors.New("workspace required")
	}
	summary := b.runtime.RunColdPathSummary(ctx, workspace)
	b.recordRunSummary(workspace, "manual", summary)
	if summary.Error != "" {
		return summary, errors.New(summary.Error)
	}
	return summary, nil
}

func (b *evolutionBridge) previewColdPath(workspace string) evolution.ColdPathRunSummary {
	if b == nil || b.runtime == nil {
		return evolution.ColdPathRunSummary{Workspace: workspace, DryRun: true, Note: "evolution runtime unavailable"}
	}
	return b.runtime.PreviewColdPath(workspace)
}

func (b *evolutionBridge) acceptDraft(
	ctx context.Context,
	workspace, draftID string,
	force bool,
) (evolution.SkillDraft, error) {
	if b == nil || b.runtime == nil {
		return evolution.SkillDraft{}, errors.New("evolution runtime unavailable")
	}
	return b.runtime.AcceptDraft(ctx, workspace, draftID, force)
}

func (b *evolutionBridge) rejectDraft(workspace, draftID, reason string) (evolution.SkillDraft, error) {
	if b == nil || b.runtime == nil {
		return evolution.SkillDraft{}, errors.New("evolution runtime unavailable")
	}
	return b.runtime.RejectDraft(workspace, draftID, reason)
}

func (b *evolutionBridge) rollbackSkill(
	ctx context.Context,
	workspace, skillName string,
	req evolution.RollbackRequest,
) (evolution.RollbackResult, error) {
	if b == nil || b.runtime == nil {
		return evolution.RollbackResult{}, errors.New("evolution runtime unavailable")
	}
	return b.runtime.RollbackSkill(ctx, workspace, skillName, req)
}

func (b *evolutionBridge) transitionSkill(
	workspace, skillName string,
	target evolution.SkillStatus,
) (evolution.SkillProfile, error) {
	if b == nil || b.runtime == nil {
		return evolution.SkillProfile{}, errors.New("evolution runtime unavailable")
	}
	switch target {
	case evolution.SkillStatusArchived:
		return b.runtime.ArchiveSkill(workspace, skillName)
	case evolution.SkillStatusActive:
		return b.runtime.RestoreSkill(workspace, skillName)
	default:
		return evolution.SkillProfile{}, fmt.Errorf("%w: unsupported target %q", evolution.ErrSkillTransition, target)
	}
}

func (b *evolutionBridge) pruneState(workspace string, dryRun bool) (evolution.PruneSummary, error) {
	if b == nil || b.runtime == nil {
		return evolution.PruneSummary{}, errors.New("evolution runtime unavailable")
	}
	return b.runtime.PruneState(workspace, dryRun)
}

func (b *evolutionBridge) recordFeedback(
	workspace, signal, recordID, sessionKey, reason string,
) (evolution.LearningRecord, error) {
	if b == nil || b.runtime == nil {
		return evolution.LearningRecord{}, errors.New("evolution runtime unavailable")
	}
	return b.runtime.RecordFeedback(workspace, signal, recordID, sessionKey, reason)
}

// recordRun remembers the latest cold-path activity for a workspace so
// `evolution status` can show it. Kind is "trigger" (async run scheduled
// through the coalescing runner) or "run" (completed synchronous run).
func (b *evolutionBridge) recordRun(workspace, source, kind, errStr string) {
	if b == nil || workspace == "" {
		return
	}
	b.runsMu.Lock()
	defer b.runsMu.Unlock()
	if b.runHistory == nil {
		b.runHistory = make(map[string]EvolutionRunRecord)
	}
	b.runHistory[workspace] = EvolutionRunRecord{
		At:     time.Now(),
		Source: source,
		Kind:   kind,
		Error:  errStr,
	}
}

// recordRunSummary records a completed synchronous run with its outcome
// counts.
func (b *evolutionBridge) recordRunSummary(workspace, source string, s evolution.ColdPathRunSummary) {
	if b == nil || workspace == "" {
		return
	}
	b.runsMu.Lock()
	defer b.runsMu.Unlock()
	if b.runHistory == nil {
		b.runHistory = make(map[string]EvolutionRunRecord)
	}
	b.runHistory[workspace] = EvolutionRunRecord{
		At:            time.Now(),
		Source:        source,
		Kind:          "run",
		DraftsCreated: s.DraftsCreated,
		DraftsApplied: s.DraftsApplied,
		Error:         s.Error,
	}
}

func (b *evolutionBridge) lastRuns() map[string]EvolutionRunRecord {
	if b == nil {
		return nil
	}
	b.runsMu.Lock()
	defer b.runsMu.Unlock()
	out := make(map[string]EvolutionRunRecord, len(b.runHistory))
	for ws, rec := range b.runHistory {
		out[ws] = rec
	}
	return out
}

func toEvolutionSkillContextSnapshots(input []SkillContextSnapshot) []evolution.SkillContextSnapshot {
	if len(input) == 0 {
		return nil
	}

	out := make([]evolution.SkillContextSnapshot, 0, len(input))
	for _, snapshot := range input {
		out = append(out, evolution.SkillContextSnapshot{
			Sequence:   snapshot.Sequence,
			Trigger:    snapshot.Trigger,
			SkillNames: append([]string(nil), snapshot.SkillNames...),
		})
	}
	return out
}

func toEvolutionToolExecutions(input []ToolExecutionRecord) []evolution.ToolExecutionRecord {
	if len(input) == 0 {
		return nil
	}

	out := make([]evolution.ToolExecutionRecord, 0, len(input))
	for _, record := range input {
		out = append(out, evolution.ToolExecutionRecord{
			Name:         record.Name,
			Success:      record.Success,
			ErrorSummary: record.ErrorSummary,
			SkillNames:   append([]string(nil), record.SkillNames...),
		})
	}
	return out
}
