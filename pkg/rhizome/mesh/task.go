package mesh

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	runtimeevents "github.com/stpinkie/rhizome/pkg/events"
	"github.com/stpinkie/rhizome/pkg/rhizome/agentrpc"
	"github.com/stpinkie/rhizome/pkg/rhizome/agenttask"
	"github.com/stpinkie/rhizome/pkg/rhizome/econ"
	"github.com/stpinkie/rhizome/pkg/rhizome/identity"
	"github.com/stpinkie/rhizome/pkg/rhizome/lease"
	"github.com/stpinkie/rhizome/pkg/rhizome/leasegate"
	toolshared "github.com/stpinkie/rhizome/pkg/tools/shared"
)

// taskPollWait is the server-side long-poll bound for result requests. It is
// kept well under the agent turn timeout so a dropped connection only costs
// one extra poll.
const taskPollWait = 30 * time.Second

// RemoteCall describes a task sent to a trusted mesh peer.
type RemoteCall struct {
	TargetAgentID string
	Model         string
	SystemPrompt  string
	Tools         []string
	// Async submits the work through the task protocol (/rhizome/agent-task)
	// and polls for completion instead of holding one RPC stream open. If the
	// peer does not support the task protocol, the call falls back to the
	// synchronous agent protocol.
	Async bool
	// Media attaches files to the remote task. Path entries are pushed to
	// the chosen callee over the blob protocol at submit time; Ref entries
	// (blob://<peer>/<sha256>) are passed through for the callee to pull
	// from the hosting peer.
	Media []MediaAttachment
	// UsageSink, when non-nil, receives the callee's summed usage report on
	// success — present only when the chosen peer advertised
	// allows.usage_report and the run could be metered.
	UsageSink *toolshared.RemoteUsage
	// Requires constrains failover candidates to manifests satisfying the
	// requirement (models, skills). The preferred peer is never filtered —
	// an explicit peer is an explicit choice.
	Requires Requirements
	// MaxCost caps this call's spend: a canonical non-negative decimal in
	// the negotiated unit. The effective wire cap is
	// min(MaxCost, mesh.economy.max_cost_per_task) — the flag can only
	// tighten the configured policy, never loosen it. Candidates whose
	// advertised min_charge exceeds the cap are filtered before dispatch;
	// on explicit-peer calls the cap still binds via Econ.max_charge.
	// Empty means "no per-call cap" (config cap alone applies); the whole
	// mechanism is inert unless mesh.economy is enabled and the peer
	// advertises economy terms.
	MaxCost string
}

// MediaAttachment names one file carried to a remote callee.
type MediaAttachment struct {
	// Path is a local file pushed to the callee over /rhizome/blob/1.0.0.
	Path string `json:"path,omitempty"`
	// Ref is an existing blob://<peer>/<sha256> reference passed through
	// unchanged; the callee pulls the content from the hosting peer.
	Ref string `json:"ref,omitempty"`
	// Name is the filename hint for Path attachments (defaults to the file
	// basename).
	Name string `json:"name,omitempty"`
	// ContentType is an optional MIME hint for Path attachments.
	ContentType string `json:"content_type,omitempty"`
}

func newTaskNonce() string {
	return randomHexToken()
}

// randomHexToken returns 128 bits of crypto-randomness hex-encoded. Used for
// task nonces and correlation ids — timestamp-derived ids collide on
// coarse-clock platforms (Windows CI) and poison the agentrpc result cache.
func randomHexToken() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// --- Callee side: agenttask.Handler ---

// HandleTaskRequest implements agenttask.Handler for incoming task ops.
func (m *Mesh) HandleTaskRequest(from peer.ID, req agenttask.Request) agenttask.Response {
	started := time.Now()
	reject := func(taskID, msg string) agenttask.Response {
		m.publishMeshEvent(runtimeevents.KindMeshError, map[string]any{
			"stage":   "task.request",
			"error":   msg,
			"peer_id": from.String(),
			"op":      string(req.Op),
			"task_id": taskID,
		})
		ref := taskID
		if ref == "" {
			ref = req.CorrelationID
		}
		m.auditMesh(from, string(req.Op), req.TargetAgentID, ref, "rejected", started, msg)
		return m.signedTaskResponse(agenttask.Response{
			TaskID: taskID,
			Status: agenttask.StatusRejected,
			Error:  msg,
		})
	}

	if !m.isTrusted(from) {
		return reject(req.TaskID, fmt.Sprintf("peer %s is not trusted", from))
	}
	if err := m.verifyTaskRequest(from, req); err != nil {
		return reject(req.TaskID, fmt.Sprintf("verify request: %v", err))
	}
	// The task protocol always carries nonce+timestamp (set by
	// signTaskRequest), so replay checks are strict here.
	if err := m.replay.check(from, req.Nonce, req.Timestamp); err != nil {
		return reject(req.TaskID, fmt.Sprintf("replay check failed: %v", err))
	}
	if !m.allowRate(from) {
		return reject(req.TaskID, "rate_limited: too many requests")
	}

	switch req.Op {
	case agenttask.OpSubmit:
		return m.handleTaskSubmit(from, req, started)
	case agenttask.OpStatus:
		resp := m.handleTaskStatus(from, req)
		m.auditMesh(from, string(req.Op), "", req.TaskID, string(resp.Status), started, resp.Error)
		return resp
	case agenttask.OpResult:
		resp := m.handleTaskResult(from, req)
		m.auditMesh(from, string(req.Op), "", req.TaskID, string(resp.Status), started, resp.Error)
		return resp
	case agenttask.OpCancel:
		resp := m.handleTaskCancel(from, req)
		m.auditMesh(from, string(req.Op), "", req.TaskID, string(resp.Status), started, resp.Error)
		return resp
	case agenttask.OpList:
		m.auditMesh(from, string(req.Op), "", "", "ok", started, "")
		return m.signedTaskResponse(agenttask.Response{
			Status: agenttask.StatusDone,
			Tasks:  m.tasks.List(from),
		})
	default:
		return reject(req.TaskID, fmt.Sprintf("unknown task op %q", req.Op))
	}
}

func (m *Mesh) handleTaskSubmit(from peer.ID, req agenttask.Request, started time.Time) agenttask.Response {
	// A2 fencing gate (docs/design/lease-resume.md §10): the tasks lease
	// is the single authority for admitting remote work. A non-holder
	// rejects with the stable "no_lease:" class so the caller's failover
	// loop moves to the next candidate (ultimately the lease-holder).
	// No-op unless the daemon installed a lease gate.
	if err := leasegate.Check(
		lease.ScopeTasks, "task_submit",
		leasegate.HashPayload(lease.ScopeTasks, "task_submit",
			req.CorrelationID, req.TargetAgentID),
	); err != nil {
		msg := fmt.Sprintf("no_lease: %v", err)
		m.publishMeshEvent(runtimeevents.KindMeshError, map[string]any{
			"stage":   "task.submit",
			"error":   msg,
			"peer_id": from.String(),
		})
		m.auditMesh(from, "submit", req.TargetAgentID, req.CorrelationID, "rejected", started, msg)
		return m.signedTaskResponse(agenttask.Response{
			Status: agenttask.StatusRejected,
			Error:  msg,
		})
	}
	if err := m.checkRemoteAllowed(from, "spawn", req.TargetAgentID); err != nil {
		m.publishMeshEvent(runtimeevents.KindMeshError, map[string]any{
			"stage":   "task.submit",
			"error":   fmt.Sprintf("forbidden: %v", err),
			"peer_id": from.String(),
		})
		m.auditMesh(from, "submit", req.TargetAgentID, req.CorrelationID, "rejected", started, err.Error())
		return m.signedTaskResponse(agenttask.Response{
			Status: agenttask.StatusRejected,
			Error:  fmt.Sprintf("forbidden: %v", err),
		})
	}
	if strings.TrimSpace(req.SystemPrompt) == "" {
		return m.signedTaskResponse(agenttask.Response{
			Status: agenttask.StatusRejected,
			Error:  "system_prompt is required",
		})
	}

	// Idempotent resubmits of an existing correlation id never count against
	// capacity — the task is already here. New submissions are admitted only
	// under the per-peer and global concurrency caps.
	if _, dup := m.tasks.getByCorr(from, req.CorrelationID); !dup {
		if err := m.checkCapacity(from); err != nil {
			m.publishMeshEvent(runtimeevents.KindMeshError, map[string]any{
				"stage":   "task.submit",
				"error":   err.Error(),
				"peer_id": from.String(),
			})
			m.auditMesh(from, "submit", req.TargetAgentID, req.CorrelationID, "rejected", started, err.Error())
			return m.signedTaskResponse(agenttask.Response{
				Status: agenttask.StatusRejected,
				Error:  err.Error(),
			})
		}
	}

	// Paired-settlement negotiation (v0.17.0 Track 139): a caller on
	// mesh.economy.bill_peers must carry valid economy terms; unbilled
	// callers' Econ field is inert and cleared so the task store records
	// terms only when billing applies.
	if err := econ.Negotiate(&m.cfg.Economy, from.String(), req.Econ); err != nil {
		m.publishMeshEvent(runtimeevents.KindMeshError, map[string]any{
			"stage":   "task.submit",
			"error":   err.Error(),
			"peer_id": from.String(),
		})
		m.auditMesh(from, "submit", req.TargetAgentID, req.CorrelationID, "rejected", started, err.Error())
		return m.signedTaskResponse(agenttask.Response{
			Status: agenttask.StatusRejected,
			Error:  err.Error(),
		})
	}
	if !m.econBills(from) {
		req.Econ = nil
	}

	task, created, err := m.tasks.Submit(from, req)
	if err != nil {
		return m.signedTaskResponse(agenttask.Response{
			Status: agenttask.StatusRejected,
			Error:  err.Error(),
		})
	}
	if !created {
		// Idempotent resubmit: report the existing task.
		return m.signedTaskResponse(agenttask.Response{
			TaskID: task.ID,
			Status: task.Status,
		})
	}

	m.publishMeshEvent(runtimeevents.KindMeshTaskSubmit, map[string]any{
		"peer_id":        from.String(),
		"task_id":        task.ID,
		"agent_id":       req.TargetAgentID,
		"model":          req.Model,
		"correlation_id": req.CorrelationID,
	})
	m.auditMesh(from, "submit", req.TargetAgentID, task.ID, string(task.Status), started, "")

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.runMeshTask(task, req)
	}()

	return m.signedTaskResponse(agenttask.Response{
		TaskID: task.ID,
		Status: task.Status,
	})
}

// runMeshTask executes an accepted task through the mesh run function and
// records the terminal state in the task store.
func (m *Mesh) runMeshTask(task MeshTaskSnapshot, req agenttask.Request) {
	started := time.Now()
	parent := m.ctx
	if parent == nil {
		parent = context.Background()
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = m.cfg.RemoteTimeout
	}
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	m.tasks.Start(task.ID, cancel)

	m.publishMeshEvent(runtimeevents.KindMeshTaskUpdate, map[string]any{
		"peer_id": task.Owner.String(),
		"task_id": task.ID,
		"status":  string(agenttask.StatusRunning),
	})

	var result *toolshared.ToolResult
	var usage *toolshared.RemoteUsage
	var runErr error
	scope := "mesh:" + task.ID
	if m.runFunc == nil {
		runErr = fmt.Errorf("remote agent execution is not configured")
	} else {
		// Resolve blob:// attachment refs into local media:// refs.
		var mediaRefs []string
		if len(req.Media) > 0 {
			mediaRefs, runErr = m.fetchInboundMedia(ctx, req.Media, scope)
		}
		if runErr == nil {
			result, usage, runErr = m.runFunc(ctx, agentrpc.Request{
				CorrelationID: task.ID,
				TargetAgentID: req.TargetAgentID,
				Model:         req.Model,
				SystemPrompt:  req.SystemPrompt,
				Timeout:       timeout,
				Tools:         toolNamesToRefs(req.Tools),
				Async:         true,
				Media:         mediaRefs,
				// Billed tasks are always metered — the charge receipt
				// carries the usage snapshot regardless of want_usage.
				WantUsage: req.WantUsage || task.Econ != nil,
			})
		}
	}
	chargeUsage := usage
	if !req.WantUsage {
		usage = nil
	}
	// Publish result artifacts as blob refs the caller can pull back, then
	// release the inbound media scope (blob files persist under their TTL).
	if runErr == nil {
		m.publishOutboundMedia(result)
	}
	m.releaseMediaScope(scope)

	status := agenttask.StatusDone
	errMsg := ""
	if runErr != nil {
		status = agenttask.StatusError
		errMsg = runErr.Error()
	}
	// Success-only billing: compute the signed charge on done and book it
	// receivable.
	var charge *econ.Charge
	if runErr == nil && task.Econ != nil {
		charge = m.econCharge(task.Econ, chargeUsage)
	}
	m.tasks.Finish(task.ID, status, result, errMsg, usage, charge)
	m.recordEconCharge(
		econ.DirectionReceivable, task.Owner.String(), task.ID, task.CorrID,
		charge, result)

	m.publishMeshEvent(runtimeevents.KindMeshTaskUpdate, map[string]any{
		"peer_id":  task.Owner.String(),
		"task_id":  task.ID,
		"agent_id": req.TargetAgentID,
		"status":   string(status),
		"error":    errMsg,
	})
	m.auditMeshUsage(task.Owner, "task.finish", req.TargetAgentID, task.ID, string(status), started, errMsg, usage)
}

func (m *Mesh) handleTaskStatus(from peer.ID, req agenttask.Request) agenttask.Response {
	task, ok := m.tasks.getOwned(req.TaskID, from)
	if !ok {
		return m.signedTaskResponse(agenttask.Response{
			TaskID: req.TaskID,
			Status: agenttask.StatusNotFound,
			Error:  "task not found",
		})
	}
	return m.signedTaskResponse(agenttask.Response{
		TaskID: task.ID,
		Status: task.Status,
		Charge: task.Charge,
		Error:  task.Err,
	})
}

func (m *Mesh) handleTaskResult(from peer.ID, req agenttask.Request) agenttask.Response {
	wait := req.Wait
	if wait > taskPollWait {
		wait = taskPollWait
	}
	task, ok := m.tasks.Wait(m.ctx, req.TaskID, from, wait)
	if !ok {
		return m.signedTaskResponse(agenttask.Response{
			TaskID: req.TaskID,
			Status: agenttask.StatusNotFound,
			Error:  "task not found",
		})
	}
	return m.signedTaskResponse(agenttask.Response{
		TaskID: task.ID,
		Status: task.Status,
		Result: task.Result,
		Usage:  task.Usage,
		Charge: task.Charge,
		Error:  task.Err,
	})
}

func (m *Mesh) handleTaskCancel(from peer.ID, req agenttask.Request) agenttask.Response {
	if !m.tasks.Cancel(req.TaskID, from) {
		return m.signedTaskResponse(agenttask.Response{
			TaskID: req.TaskID,
			Status: agenttask.StatusNotFound,
			Error:  "task not found",
		})
	}
	m.publishMeshEvent(runtimeevents.KindMeshTaskUpdate, map[string]any{
		"peer_id": from.String(),
		"task_id": req.TaskID,
		"status":  string(agenttask.StatusCancelled),
	})
	return m.signedTaskResponse(agenttask.Response{
		TaskID: req.TaskID,
		Status: agenttask.StatusCancelled,
	})
}

// --- Task request/response signing ---

func (m *Mesh) signTaskRequest(req *agenttask.Request) error {
	req.Signature = nil
	req.Timestamp = time.Now().Unix()
	if req.Nonce == "" {
		req.Nonce = newTaskNonce()
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("encode task request: %w", err)
	}
	req.Signature = identity.Sign(m.id.PrivateKey, payload)
	return nil
}

func (m *Mesh) verifyTaskRequest(from peer.ID, req agenttask.Request) error {
	if len(req.Signature) == 0 {
		return fmt.Errorf("missing signature")
	}
	sig := req.Signature
	req.Signature = nil

	payload, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("encode request: %w", err)
	}
	pub := m.host.Peerstore().PubKey(from)
	if pub == nil {
		return fmt.Errorf("no public key for peer %s", from)
	}
	ok, err := pub.Verify(payload, sig)
	if err != nil {
		return fmt.Errorf("verify request signature: %w", err)
	}
	if !ok {
		return fmt.Errorf("invalid request signature from peer %s", from)
	}
	return nil
}

func (m *Mesh) signedTaskResponse(resp agenttask.Response) agenttask.Response {
	resp.Signature = nil
	payload, err := json.Marshal(resp)
	if err != nil {
		return resp
	}
	resp.Signature = identity.Sign(m.id.PrivateKey, payload)
	return resp
}

func (m *Mesh) verifyTaskResponse(pid peer.ID, resp *agenttask.Response) error {
	if len(resp.Signature) == 0 {
		return fmt.Errorf("missing response signature")
	}
	sig := resp.Signature
	resp.Signature = nil
	defer func() { resp.Signature = sig }()

	payload, err := json.Marshal(resp)
	if err != nil {
		return fmt.Errorf("encode response: %w", err)
	}
	pub := m.host.Peerstore().PubKey(pid)
	if pub == nil {
		return fmt.Errorf("no public key for peer %s", pid)
	}
	ok, err := pub.Verify(payload, sig)
	if err != nil {
		return fmt.Errorf("verify response signature: %w", err)
	}
	if !ok {
		return fmt.Errorf("invalid response signature from peer %s", pid)
	}
	return nil
}

// callRemoteTask runs an async remote call over the task protocol: submit the
// task, then long-poll for its result. It returns ok=false when no peer
// advertises the task protocol so the caller can fall back to the synchronous
// agent protocol.
func (m *Mesh) callRemoteTask(
	ctx context.Context,
	pid peer.ID,
	call RemoteCall,
) (*toolshared.ToolResult, error, bool) {
	startKind, endKind := m.remoteAgentEventKinds(true)

	usedPeer, taskID, err := m.SubmitRemoteTaskWithPeer(ctx, pid, call)
	if err != nil {
		m.publishMeshEvent(endKind, map[string]any{
			"peer_id":  pid.String(),
			"agent_id": call.TargetAgentID,
			"async":    true,
			"error":    err.Error(),
		})
		// If no peer advertises the requested agent/op for async, or no peer
		// supports the asynchronous task protocol, fall back to the synchronous
		// agent protocol.
		if strings.Contains(err.Error(), "no trusted, connected peer") ||
			strings.Contains(err.Error(), "no peer supports the task protocol") {
			return nil, nil, false
		}
		return nil, err, true
	}

	m.publishMeshEvent(startKind, map[string]any{
		"peer_id":  usedPeer.String(),
		"agent_id": call.TargetAgentID,
		"async":    true,
		"protocol": string(agenttask.ProtocolID),
	})
	m.publishMeshEvent(runtimeevents.KindMeshTaskSubmit, map[string]any{
		"peer_id":  usedPeer.String(),
		"agent_id": call.TargetAgentID,
		"task_id":  taskID,
		"outgoing": true,
	})

	result, usage, err := m.pollRemoteTask(ctx, usedPeer, taskID)
	if usage != nil && call.UsageSink != nil {
		*call.UsageSink = *usage
	}
	m.publishMeshEvent(endKind, map[string]any{
		"peer_id":  usedPeer.String(),
		"agent_id": call.TargetAgentID,
		"task_id":  taskID,
		"async":    true,
		"error":    errString(err),
	})
	return result, err, true
}

// pollRemoteTask long-polls a remote task until it reaches a terminal state,
// the caller's context is canceled, or too many consecutive transport errors
// occur. On caller cancellation it makes a best-effort remote cancel.
func (m *Mesh) pollRemoteTask(
	ctx context.Context,
	pid peer.ID,
	taskID string,
) (*toolshared.ToolResult, *toolshared.RemoteUsage, error) {
	const maxConsecutiveFailures = 5
	failures := 0
	for {
		resp, err := m.RemoteTaskResult(ctx, pid, taskID, taskPollWait)
		if err != nil {
			if ctx.Err() != nil {
				cancelCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				_, _ = m.CancelRemoteTask(cancelCtx, pid, taskID)
				cancel()
				return nil, nil, ctx.Err()
			}
			// A charge-mismatch is an integrity failure, not a transport
			// wobble — do not keep polling for a verdict we've verified bad.
			if strings.Contains(err.Error(), econ.MismatchCharge) {
				return nil, nil, err
			}
			failures++
			if failures >= maxConsecutiveFailures {
				return nil, nil, fmt.Errorf("poll task %s: %w", taskID, err)
			}
			m.node.ForceReconnect(ctx, pid)
			select {
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			case <-time.After(time.Duration(failures) * 500 * time.Millisecond):
			}
			continue
		}
		failures = 0

		switch resp.Status {
		case agenttask.StatusDone:
			return resp.Result, resp.Usage, nil
		case agenttask.StatusError:
			return nil, nil, fmt.Errorf("remote task failed: %s", resp.Error)
		case agenttask.StatusCancelled:
			return nil, nil, fmt.Errorf("remote task %s was cancelled", taskID)
		case agenttask.StatusNotFound:
			return nil, nil, fmt.Errorf("remote task %s not found", taskID)
		case agenttask.StatusRejected:
			return nil, nil, fmt.Errorf("remote task rejected: %s", resp.Error)
		default:
			// accepted/running: keep polling.
		}
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func toolNamesToRefs(names []string) []agentrpc.ToolRef {
	if len(names) == 0 {
		return nil
	}
	refs := make([]agentrpc.ToolRef, 0, len(names))
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" {
			refs = append(refs, agentrpc.ToolRef{Name: n})
		}
	}
	return refs
}

// --- Caller side ---

// SubmitRemoteTask submits an asynchronous task to a trusted peer and returns
// the server-assigned task id. The preferred peer is tried first; if
// mesh.task_failover is enabled, failures fall back to the next-best capable
// peer.
func (m *Mesh) SubmitRemoteTask(ctx context.Context, preferred peer.ID, call RemoteCall) (string, error) {
	_, taskID, err := m.SubmitRemoteTaskWithPeer(ctx, preferred, call)
	return taskID, err
}

// SubmitRemoteTaskWithPeer is like SubmitRemoteTask but also returns the peer
// that accepted the task. It is useful when the caller needs to poll or cancel
// the task and failover may have routed it to a different peer.
func (m *Mesh) SubmitRemoteTaskWithPeer(
	ctx context.Context,
	preferred peer.ID,
	call RemoteCall,
) (peer.ID, string, error) {
	op := remoteCallOp(call)
	if _, ok := econ.ParseDecimal(call.MaxCost); call.MaxCost != "" && !ok {
		return "", "", fmt.Errorf("invalid max_cost %q: not a canonical decimal", call.MaxCost)
	}

	candidates := m.submitCandidates(preferred, call.TargetAgentID, op, call.Requires, call.MaxCost)
	if len(candidates) == 0 {
		return "", "", fmt.Errorf(
			"no trusted, connected peer advertises agent %q for op %q%s",
			call.TargetAgentID, op, reqSuffix(call.Requires))
	}

	maxAttempts := m.cfg.TaskRetries
	if maxAttempts <= 0 {
		maxAttempts = 3
	}
	corrID := newCorrelationID()

	var lastErr error
	var anySupported bool
	for i, c := range candidates {
		pid := c.PID
		// If failover is disabled, stop after the preferred peer (which is
		// always first in the list).
		if i > 0 && !m.cfg.TaskFailover {
			break
		}

		// Avoid spending the full task-RPC timeout on a peer that does not
		// advertise the task protocol. This is especially important during
		// failover, where older or partial-capability peers may otherwise
		// block every attempt.
		if !m.taskRPC.Supported(ctx, pid, 1*time.Second) {
			continue
		}
		anySupported = true

		for attempt := 0; attempt < maxAttempts; attempt++ {
			if attempt > 0 {
				m.node.ForceReconnect(ctx, pid)
				select {
				case <-ctx.Done():
					return "", "", ctx.Err()
				case <-time.After(250 * time.Millisecond):
				}
			}

			taskID, err := m.submitRemoteTask(ctx, pid, call, corrID)
			lastErr = err
			if err == nil {
				return pid, taskID, nil
			}
			// A capacity or lease-authority rejection is transient for the
			// callee, not a fault: skip the remaining same-peer attempts and
			// move on to the next ranked candidate (for no_lease, ultimately
			// the tasks-lease holder).
			if isCapacityRejection(err) || isNoLeaseRejection(err) {
				break
			}
			if !m.isFailoverRetryable(err) {
				break
			}
		}
	}

	if !anySupported {
		return "", "", fmt.Errorf(
			"no peer supports the task protocol for agent %q for op %q",
			call.TargetAgentID, op)
	}
	if lastErr != nil {
		return "", "", fmt.Errorf("all capable peers failed for agent %q: %w", call.TargetAgentID, lastErr)
	}
	return "", "", fmt.Errorf("all capable peers failed for agent %q", call.TargetAgentID)
}

// remoteCallOp returns the mesh op name for the call ("delegate" or "spawn").
func remoteCallOp(call RemoteCall) string {
	op := "delegate"
	if call.Async {
		op = "spawn"
	}
	return op
}

// submitCandidates returns the ranked list of peers able to run the given
// agent/op. If a preferred peer is provided, it is placed at the front of the
// list and excluded from the ranked candidates to avoid duplicates. Failover
// candidates are constrained to manifests satisfying req; the preferred peer
// is never filtered — an explicit peer is an explicit choice.
func (m *Mesh) submitCandidates(
	preferred peer.ID,
	agentID, op string,
	req Requirements,
	maxCost string,
) []RankedPeer {
	exclude := make(map[peer.ID]bool)
	if preferred != "" {
		exclude[preferred] = true
	}
	candidates := m.PickPeerRankedWithCost(agentID, op, req, exclude, maxCost)
	if preferred != "" {
		candidates = append([]RankedPeer{{PID: preferred}}, candidates...)
	}
	return candidates
}

// isCapacityRejection reports whether a submit error carries the callee's
// stable "capacity:" rejection class (surfaced as "task rejected: capacity:
// …"). A saturated peer may have room a moment later, so the class is
// deliberately not part of nonRetryable — it only steers the retry loop to
// the next candidate.
func isCapacityRejection(err error) bool {
	return err != nil && strings.Contains(err.Error(), "capacity:")
}

// isNoLeaseRejection reports whether a submit error carries the callee's
// stable "no_lease:" rejection class (A2 fencing, docs/design/
// lease-resume.md §10). Like capacity, the class steers the retry loop to
// the next candidate without being treated as a peer fault.
func isNoLeaseRejection(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no_lease:")
}

// isFailoverRetryable reports whether a failed submit/result/cancel is worth
// attempting again on the same peer. Context cancellation and local
// signing/caller errors, policy rejections, and explicit "not supported"
// responses are not worth retrying; transport and transient protocol failures
// may be.
func (m *Mesh) isFailoverRetryable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	msg := err.Error()
	nonRetryable := []string{
		"encode task request",
		"sign task request",
		"is not trusted",
		"system_prompt is required",
		"missing nonce/timestamp",
		"invalid request signature",
		"invalid request from peer",
		"replay check failed",
		"does not support",
		"forbidden",
		econ.RejectPriceFloor,
		econ.RejectEcon,
		"remote spawn is disabled",
		"remote delegate is disabled",
		"peer is not allowed to",
	}
	for _, s := range nonRetryable {
		if strings.Contains(msg, s) {
			return false
		}
	}
	return true
}

// submitRemoteTask submits with an explicit correlation id so that retries of
// the same logical call are deduplicated by the callee's task store.
func (m *Mesh) submitRemoteTask(ctx context.Context, pid peer.ID, call RemoteCall, corrID string) (string, error) {
	if !m.isTrusted(pid) {
		return "", fmt.Errorf("peer %s is not trusted", pid)
	}
	req := agenttask.Request{
		Op:            agenttask.OpSubmit,
		CorrelationID: corrID,
		TargetAgentID: call.TargetAgentID,
		Model:         call.Model,
		SystemPrompt:  call.SystemPrompt,
		Tools:         call.Tools,
		Timeout:       m.cfg.RemoteTimeout,
		// Negotiate usage reporting: only peers whose stored manifest
		// advertises allows.usage_report get want_usage.
		WantUsage: m.peerAllowsUsageReport(pid),
		// Negotiate paired-settlement terms: only peers whose manifest
		// advertises economy (with our economy enabled) get econ.
		Econ: m.econTermsFor(pid, call.MaxCost),
	}
	// Push local attachments to this peer; the signed request carries the
	// resulting blob refs bound to it.
	if len(call.Media) > 0 {
		refs, err := m.remoteMediaRefs(ctx, pid, call.Media)
		if err != nil {
			return "", err
		}
		req.Media = refs
	}
	if err := m.signTaskRequest(&req); err != nil {
		return "", err
	}
	start := time.Now()
	resp, err := m.taskRPC.Call(ctx, pid, req)
	latency := time.Since(start)
	if err != nil {
		m.recordPeerCall(pid, string(req.Op), false, latency, err)
		return "", err
	}
	if err := m.verifyTaskResponse(pid, &resp); err != nil {
		m.recordPeerCall(pid, string(req.Op), false, latency, err)
		return "", fmt.Errorf("verify response: %w", err)
	}
	if resp.Status == agenttask.StatusRejected {
		err := fmt.Errorf("task rejected: %s", resp.Error)
		m.recordPeerCall(pid, string(req.Op), false, latency, err)
		return "", err
	}
	if resp.TaskID == "" {
		err := fmt.Errorf("peer returned no task id")
		m.recordPeerCall(pid, string(req.Op), false, latency, err)
		return "", err
	}
	m.recordPeerCall(pid, string(req.Op), true, latency, nil)
	// Journal the negotiated terms so the result's charge can be verified
	// against what was actually sent.
	m.recordEconSent(resp.TaskID, req.Econ, corrID)
	return resp.TaskID, nil
}

// ActiveTaskCount returns the number of non-terminal remote tasks this node
// is executing. Used by swarm presence and claim load hints.
func (m *Mesh) ActiveTaskCount() int {
	if m.tasks == nil {
		return 0
	}
	return m.tasks.ActiveCount()
}

// RemoteTaskStatus fetches the current status of a task on a trusted peer.
func (m *Mesh) RemoteTaskStatus(ctx context.Context, pid peer.ID, taskID string) (agenttask.Response, error) {
	return m.taskCall(ctx, pid, agenttask.Request{Op: agenttask.OpStatus, TaskID: taskID})
}

// RemoteTaskResult fetches a task result, long-polling up to wait.
func (m *Mesh) RemoteTaskResult(
	ctx context.Context,
	pid peer.ID,
	taskID string,
	wait time.Duration,
) (agenttask.Response, error) {
	resp, err := m.taskCall(ctx, pid, agenttask.Request{
		Op: agenttask.OpResult, TaskID: taskID, Wait: wait,
	})
	if err != nil {
		return resp, err
	}
	// Verify the signed charge against the cached advert (and the terms we
	// sent, when they're still on record) before trusting the result.
	if resp.Status == agenttask.StatusDone {
		sent, verr := m.verifyTaskCharge(pid, taskID, resp.Charge)
		if verr != nil {
			m.recordPeerCall(pid, string(agenttask.OpResult), false, 0, verr)
			m.recordEconOutcome(pid.String(), OpEconCharge, OutcomeFailed,
				taskID, chargeOutcomeHash(resp.Charge))
			return resp, verr
		}
		// A verified charge is booked payable on the caller side.
		m.recordEconCharge(
			econ.DirectionPayable, pid.String(), taskID, sent.corrID,
			resp.Charge, resp.Result)
	}
	return resp, nil
}

// CancelRemoteTask asks a peer to cancel a running task.
func (m *Mesh) CancelRemoteTask(ctx context.Context, pid peer.ID, taskID string) (agenttask.Response, error) {
	return m.taskCall(ctx, pid, agenttask.Request{Op: agenttask.OpCancel, TaskID: taskID})
}

// ListRemoteTasks lists the tasks this node has submitted to a peer.
func (m *Mesh) ListRemoteTasks(ctx context.Context, pid peer.ID) ([]agenttask.TaskInfo, error) {
	resp, err := m.taskCall(ctx, pid, agenttask.Request{Op: agenttask.OpList})
	if err != nil {
		return nil, err
	}
	return resp.Tasks, nil
}

// taskCall signs, sends, and verifies a task-protocol request.
func (m *Mesh) taskCall(ctx context.Context, pid peer.ID, req agenttask.Request) (agenttask.Response, error) {
	if !m.isTrusted(pid) {
		return agenttask.Response{}, fmt.Errorf("peer %s is not trusted", pid)
	}
	if err := m.signTaskRequest(&req); err != nil {
		return agenttask.Response{}, err
	}
	// OpResult long-polls block for up to taskPollWait while the task runs.
	// That wait is task execution time, not peer responsiveness, so it is
	// not a useful latency sample. Pass zero to record outcome only.
	trackLatency := req.Op != agenttask.OpResult
	start := time.Now()
	resp, err := m.taskRPC.Call(ctx, pid, req)
	latency := time.Since(start)
	if !trackLatency {
		latency = 0
	}
	if err != nil {
		m.recordPeerCall(pid, string(req.Op), false, latency, err)
		return agenttask.Response{}, err
	}
	if err := m.verifyTaskResponse(pid, &resp); err != nil {
		m.recordPeerCall(pid, string(req.Op), false, latency, err)
		return agenttask.Response{}, fmt.Errorf("verify response: %w", err)
	}
	if resp.Status == agenttask.StatusRejected {
		err := fmt.Errorf("task request rejected: %s", resp.Error)
		m.recordPeerCall(pid, string(req.Op), false, latency, err)
		return resp, err
	}
	// Pull blob:// result artifacts into local media refs.
	if resp.Status == agenttask.StatusDone {
		m.localizeResultMedia(ctx, resp.Result, "mesh-result:"+req.TaskID)
	}
	m.recordPeerCall(pid, string(req.Op), true, latency, nil)
	return resp, nil
}
