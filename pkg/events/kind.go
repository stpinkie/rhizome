package events

const (
	// KindAgentTurnStart is emitted when an agent turn starts.
	KindAgentTurnStart Kind = "agent.turn.start"
	// KindAgentTurnEnd is emitted when an agent turn ends.
	KindAgentTurnEnd Kind = "agent.turn.end"

	// KindAgentLLMRequest is emitted before an LLM request.
	KindAgentLLMRequest Kind = "agent.llm.request"
	// KindAgentLLMDelta is emitted for streaming LLM deltas.
	KindAgentLLMDelta Kind = "agent.llm.delta"
	// KindAgentLLMResponse is emitted after an LLM response.
	KindAgentLLMResponse Kind = "agent.llm.response"
	// KindAgentLLMRetry is emitted before retrying an LLM request.
	KindAgentLLMRetry Kind = "agent.llm.retry"

	// KindAgentContextCompress is emitted when agent context is compressed.
	KindAgentContextCompress Kind = "agent.context.compress"
	// KindAgentSessionSummarize is emitted when session summarization completes.
	KindAgentSessionSummarize Kind = "agent.session.summarize"

	// KindAgentToolExecStart is emitted before a tool executes.
	KindAgentToolExecStart Kind = "agent.tool.exec_start"
	// KindAgentToolExecEnd is emitted after a tool finishes.
	KindAgentToolExecEnd Kind = "agent.tool.exec_end"
	// KindAgentToolExecSkipped is emitted when a tool call is skipped.
	KindAgentToolExecSkipped Kind = "agent.tool.exec_skipped"

	// KindAgentSteeringInjected is emitted when steering is injected into context.
	KindAgentSteeringInjected Kind = "agent.steering.injected"
	// KindAgentFollowUpQueued is emitted when async follow-up input is queued.
	KindAgentFollowUpQueued Kind = "agent.follow_up.queued"
	// KindAgentInterruptReceived is emitted when a turn interrupt is accepted.
	KindAgentInterruptReceived Kind = "agent.interrupt.received"

	// KindAgentSubTurnSpawn is emitted when a sub-turn is spawned.
	KindAgentSubTurnSpawn Kind = "agent.subturn.spawn"
	// KindAgentSubTurnEnd is emitted when a sub-turn ends.
	KindAgentSubTurnEnd Kind = "agent.subturn.end"
	// KindAgentSubTurnResultDelivered is emitted when a sub-turn result is delivered.
	KindAgentSubTurnResultDelivered Kind = "agent.subturn.result_delivered"
	// KindAgentSubTurnOrphan is emitted when a sub-turn result cannot be delivered.
	KindAgentSubTurnOrphan Kind = "agent.subturn.orphan"
	// KindAgentError is emitted when agent execution reports an error.
	KindAgentError Kind = "agent.error"

	// KindChannelLifecycleStarted is emitted when a channel starts.
	KindChannelLifecycleStarted Kind = "channel.lifecycle.started"
	// KindChannelLifecycleInitialized is emitted when a channel is initialized.
	KindChannelLifecycleInitialized Kind = "channel.lifecycle.initialized"
	// KindChannelLifecycleStartFailed is emitted when a channel fails to start.
	KindChannelLifecycleStartFailed Kind = "channel.lifecycle.start_failed"
	// KindChannelLifecycleStopped is emitted when a channel stops.
	KindChannelLifecycleStopped Kind = "channel.lifecycle.stopped"
	// KindChannelWebhookRegistered is emitted when a channel webhook is registered.
	KindChannelWebhookRegistered Kind = "channel.webhook.registered"
	// KindChannelWebhookUnregistered is emitted when a channel webhook is unregistered.
	KindChannelWebhookUnregistered Kind = "channel.webhook.unregistered"
	// KindChannelMessageOutboundQueued is emitted when an outbound message is queued.
	KindChannelMessageOutboundQueued Kind = "channel.message.outbound_queued"
	// KindChannelMessageOutboundSent is emitted when an outbound channel message is sent.
	KindChannelMessageOutboundSent Kind = "channel.message.outbound_sent"
	// KindChannelMessageOutboundFailed is emitted when an outbound channel message fails.
	KindChannelMessageOutboundFailed Kind = "channel.message.outbound_failed"
	// KindChannelRateLimited is emitted when channel rate limiting blocks delivery.
	KindChannelRateLimited Kind = "channel.rate_limited"

	// KindBusPublishFailed is emitted when message bus publish fails.
	KindBusPublishFailed Kind = "bus.publish.failed"
	// KindBusMessageDropped is emitted when a message is dropped due to
	// backpressure (channel full for longer than the drop budget).
	KindBusMessageDropped Kind = "bus.message.dropped"
	// KindBusCloseStarted is emitted when message bus close starts.
	KindBusCloseStarted Kind = "bus.close.started"
	// KindBusCloseCompleted is emitted when message bus close completes.
	KindBusCloseCompleted Kind = "bus.close.completed"
	// KindBusCloseDrained is emitted when message bus close drains buffered messages.
	KindBusCloseDrained Kind = "bus.close.drained"

	// KindGatewayStart is emitted when gateway startup reaches runtime bootstrap.
	KindGatewayStart Kind = "gateway.start"
	// KindGatewayReady is emitted when gateway services are started and ready.
	KindGatewayReady Kind = "gateway.ready"
	// KindGatewayShutdown is emitted when gateway shutdown starts.
	KindGatewayShutdown Kind = "gateway.shutdown"
	// KindGatewayReloadStarted is emitted when gateway reload starts.
	KindGatewayReloadStarted Kind = "gateway.reload.started"
	// KindGatewayReloadCompleted is emitted when gateway reload completes.
	KindGatewayReloadCompleted Kind = "gateway.reload.completed"
	// KindGatewayReloadFailed is emitted when gateway reload fails.
	KindGatewayReloadFailed Kind = "gateway.reload.failed"

	// KindMCPServerConnected is emitted when an MCP server connects.
	KindMCPServerConnected Kind = "mcp.server.connected"
	// KindMCPServerConnecting is emitted before connecting to an MCP server.
	KindMCPServerConnecting Kind = "mcp.server.connecting"
	// KindMCPServerFailed is emitted when an MCP server fails.
	KindMCPServerFailed Kind = "mcp.server.failed"
	// KindMCPToolDiscovered is emitted when an MCP tool is discovered.
	KindMCPToolDiscovered Kind = "mcp.tool.discovered"
	// KindMCPToolCallStart is emitted when an MCP tool call starts.
	KindMCPToolCallStart Kind = "mcp.tool.call.start"
	// KindMCPToolCallEnd is emitted when an MCP tool call ends.
	KindMCPToolCallEnd Kind = "mcp.tool.call.end"

	// Mesh / P2P events

	// KindMeshPeerConnected is emitted when the local node connects to a peer.
	KindMeshPeerConnected Kind = "mesh.peer.connected"
	// KindMeshPeerDisconnected is emitted when the local node disconnects from a peer.
	KindMeshPeerDisconnected Kind = "mesh.peer.disconnected"
	// KindMeshCapabilityReceived is emitted when a capability announcement is received from a peer.
	KindMeshCapabilityReceived Kind = "mesh.cap.received"
	// KindMeshCapabilityQueried is emitted when a peer queries our capability.
	KindMeshCapabilityQueried Kind = "mesh.cap.queried"
	// KindMeshDHTBootstrapStart is emitted when the DHT bootstrap begins.
	KindMeshDHTBootstrapStart Kind = "mesh.dht.bootstrap.start"
	// KindMeshDHTBootstrapDone is emitted when the DHT bootstrap finishes.
	KindMeshDHTBootstrapDone Kind = "mesh.dht.bootstrap.done"
	// KindMeshDHTDiscovered is emitted when the DHT discovers a provider for the rendezvous.
	KindMeshDHTDiscovered Kind = "mesh.dht.discovered"
	// KindMeshDHTProvided is emitted when the node provides on a namespaced
	// rendezvous CID (e.g. the market tier) — distinct from the built-in
	// rendezvous provideLoop.
	KindMeshDHTProvided Kind = "mesh.dht.provided"
	// KindMeshRemoteDelegateStart is emitted when a remote delegate request begins.
	KindMeshRemoteDelegateStart Kind = "mesh.remote.delegate.start"
	// KindMeshRemoteDelegateEnd is emitted when a remote delegate request ends.
	KindMeshRemoteDelegateEnd Kind = "mesh.remote.delegate.end"
	// KindMeshRemoteSpawnStart is emitted when a remote spawn request begins.
	KindMeshRemoteSpawnStart Kind = "mesh.remote.spawn.start"
	// KindMeshRemoteSpawnEnd is emitted when a remote spawn request ends.
	KindMeshRemoteSpawnEnd Kind = "mesh.remote.spawn.end"
	// KindMeshTaskSubmit is emitted when an async mesh task is submitted to or
	// accepted from a peer over /rhizome/agent-task/1.0.0.
	KindMeshTaskSubmit Kind = "mesh.task.submit"
	// KindMeshTaskUpdate is emitted when a mesh task changes status
	// (running, done, error, cancelled).
	KindMeshTaskUpdate Kind = "mesh.task.update"
	// KindMeshReachabilityChanged is emitted when the node's detected NAT
	// reachability changes (public, private, unknown).
	KindMeshReachabilityChanged Kind = "mesh.reachability.changed"
	// KindMeshRelayReservation is emitted when the set of relayed
	// (/p2p-circuit) addresses advertised by this node changes.
	KindMeshRelayReservation Kind = "mesh.relay.reservation"
	// KindMeshRemoteAudit is emitted for every remote agent request outcome
	// (accepted, rejected, rate-limited, completed, failed).
	KindMeshRemoteAudit Kind = "mesh.remote.audit"
	// KindMeshEconCharge is emitted when a paired-settlement charge is
	// journaled to the bilateral ledger (payable on the caller, receivable
	// on the callee). Payload: direction, unit, amount, task_id,
	// correlation_id, entry_id, sheet_digest.
	KindMeshEconCharge Kind = "mesh.econ.charge"
	// KindMeshEconDispute is emitted when an operator disputes accrued
	// ledger entries. Payload: task_id, entry_ids, peer_id, reason.
	KindMeshEconDispute Kind = "mesh.econ.dispute"
	// KindMeshEconResolve is emitted when a dispute resolves — credit
	// re-accrues, drop writes off. Payload: task_id, entry_ids, action.
	KindMeshEconResolve Kind = "mesh.econ.resolve"
	// KindMeshEconSettle is emitted when ledger entries are settled.
	// Payload: peer_id, entry_ids, settle_id, backend, mark_only.
	KindMeshEconSettle Kind = "mesh.econ.settle"
	// KindMeshEconSettleDue is emitted when an accrued payable balance
	// crosses settle_threshold — the advisory "time to settle" signal
	// (settlement stays operator-initiated). Payload: peer_id, unit,
	// payable_accrued, settle_threshold.
	KindMeshEconSettleDue Kind = "mesh.econ.settle_due"
	// KindMeshEconOverdue is emitted when a payer's accrued receivable
	// sits over settle_threshold past settle_grace_period — a score
	// failure lands on the payer alongside the event. Payload: peer_id,
	// unit, receivable_accrued, settle_threshold, grace.
	KindMeshEconOverdue Kind = "mesh.econ.overdue"
	// KindMeshCapabilityUnsigned is emitted when a trusted peer sends an
	// unsigned capability manifest (rejected unless require_signed_caps is off).
	KindMeshCapabilityUnsigned Kind = "mesh.cap.unsigned"
	// KindMeshError is emitted when a mesh operation fails.
	KindMeshError Kind = "mesh.error"
	// KindMeshFanoutStart is emitted when a scatter-gather fan-out begins.
	KindMeshFanoutStart Kind = "mesh.fanout.start"
	// KindMeshFanoutEnd is emitted when a scatter-gather fan-out completes.
	KindMeshFanoutEnd Kind = "mesh.fanout.end"
	// KindMeshBlobPut is emitted when a blob is pushed to or received from a
	// peer over /rhizome/blob/1.0.0.
	KindMeshBlobPut Kind = "mesh.blob.put"
	// KindMeshBlobGet is emitted when a blob is fetched from or served to a
	// peer over /rhizome/blob/1.0.0.
	KindMeshBlobGet Kind = "mesh.blob.get"
	// KindMeshPairCreated is emitted when a pairing code/bundle is minted.
	KindMeshPairCreated Kind = "mesh.pair.created"
	// KindMeshPairAccepted is emitted when a pairing completes on either side.
	KindMeshPairAccepted Kind = "mesh.pair.accepted"
	// KindMeshPairFailed is emitted when a pairing attempt is rejected.
	KindMeshPairFailed Kind = "mesh.pair.failed"
	// KindMeshSkillPull is emitted when this node pulls a skill bundle from a
	// trusted peer over /rhizome/skill/1.0.0.
	KindMeshSkillPull Kind = "mesh.skill.pull"
	// KindMeshSkillPush is emitted when this node serves a skill bundle to a
	// trusted peer.
	KindMeshSkillPush Kind = "mesh.skill.push"
	// KindMeshSessionHomeWrite is emitted when a session-home write is
	// accepted or replicated.
	KindMeshSessionHomeWrite Kind = "mesh.session_home.write"
	// KindMeshSessionHomeRead is emitted when a session-home read serves or
	// fetches session state.
	KindMeshSessionHomeRead Kind = "mesh.session_home.read"
	// KindMeshSessionHomeMigrate is emitted when a session home migration
	// begins or commits.
	KindMeshSessionHomeMigrate Kind = "mesh.session_home.migrate"
	// KindMeshSessionHomeHome is emitted when a session home pointer changes.
	KindMeshSessionHomeHome Kind = "mesh.session_home.home"
	// KindMeshSessionHomeError is emitted when a session-home operation fails.
	KindMeshSessionHomeError Kind = "mesh.session_home.error"

	// Swarm events

	// KindSwarmJoined is emitted when the local node joins a swarm.
	KindSwarmJoined Kind = "swarm.joined"
	// KindSwarmLeft is emitted when the local node leaves a swarm.
	KindSwarmLeft Kind = "swarm.left"
	// KindSwarmMemberJoined is emitted when a peer is added to a swarm roster.
	KindSwarmMemberJoined Kind = "swarm.member.joined"
	// KindSwarmMemberLeft is emitted when a peer leaves a swarm roster.
	KindSwarmMemberLeft Kind = "swarm.member.left"
	// KindSwarmMemberExpired is emitted when a silent member is evicted from a
	// swarm roster after the presence expiry window.
	KindSwarmMemberExpired Kind = "swarm.member.expired"
	// KindSwarmOfferPublished is emitted when a task offer is broadcast to a swarm.
	KindSwarmOfferPublished Kind = "swarm.offer.published"
	// KindSwarmOfferAssigned is emitted when an offer is assigned to a claimer.
	KindSwarmOfferAssigned Kind = "swarm.offer.assigned"
	// KindSwarmOfferExpired is emitted when an offer closes without claims.
	KindSwarmOfferExpired Kind = "swarm.offer.expired"
	// KindSwarmOfferCancelled is emitted when an offer is cancelled.
	KindSwarmOfferCancelled Kind = "swarm.offer.cancelled"
	// KindSwarmOfferRetry is emitted when a failed/stalled offer re-opens.
	KindSwarmOfferRetry Kind = "swarm.offer.retry"
	// KindSwarmOfferDeadLetter is emitted when an offer exhausts retries.
	KindSwarmOfferDeadLetter Kind = "swarm.offer.dead_letter"
	// KindSwarmOfferDone is emitted when an assigned task completes.
	KindSwarmOfferDone Kind = "swarm.offer.done"
	// KindSwarmCoordinatorElected is emitted when a swarm coordinator changes.
	KindSwarmCoordinatorElected Kind = "swarm.coordinator.elected"
	// KindSwarmStateWritten is emitted when the coordinator writes shared state.
	KindSwarmStateWritten Kind = "swarm.state.written"
	// KindSwarmRunStart is emitted when a swarm goal orchestration starts.
	KindSwarmRunStart Kind = "swarm.run.start"
	// KindSwarmRunEnd is emitted when a swarm goal orchestration finishes.
	KindSwarmRunEnd Kind = "swarm.run.end"
	// KindSwarmRunSubtask is emitted on each subtask lifecycle transition
	// (offered/assigned/done/failed/skipped) during a swarm run.
	KindSwarmRunSubtask Kind = "swarm.run.subtask"
	// KindSwarmRunInterrupted is emitted at startup for each persisted run
	// still marked "running" — the daemon restarted mid-run.
	KindSwarmRunInterrupted Kind = "swarm.run.interrupted"
	// KindSwarmContextNote is emitted when a blackboard note is appended
	// (locally posted or received from a member).
	KindSwarmContextNote Kind = "swarm.context.note"
	// KindSwarmContextWritten is emitted when the curated context document is
	// replaced.
	KindSwarmContextWritten Kind = "swarm.context.written"
	// KindSwarmError is emitted when a swarm operation fails.
	KindSwarmError Kind = "swarm.error"
	// KindEvolutionRunStarted is emitted when a cold-path run begins.
	KindEvolutionRunStarted Kind = "evolution.run.started"
	// KindEvolutionRunFinished is emitted when a cold-path run ends.
	KindEvolutionRunFinished Kind = "evolution.run.finished"
	// KindEvolutionDraftCandidate is emitted when a draft enters candidate state.
	KindEvolutionDraftCandidate Kind = "evolution.draft.candidate"
	// KindEvolutionDraftQuarantined is emitted when a draft is quarantined.
	KindEvolutionDraftQuarantined Kind = "evolution.draft.quarantined"
	// KindEvolutionDraftAccepted is emitted when a draft is accepted/applied.
	KindEvolutionDraftAccepted Kind = "evolution.draft.accepted"
	// KindEvolutionDraftRejected is emitted when a draft is rejected.
	KindEvolutionDraftRejected Kind = "evolution.draft.rejected"
	// KindEvolutionSkillApplied is emitted when a draft's skill change lands.
	KindEvolutionSkillApplied Kind = "evolution.skill.applied"
	// KindEvolutionSkillRollback is emitted when a skill rollback completes.
	KindEvolutionSkillRollback Kind = "evolution.skill.rollback"
	// KindEvolutionSkillLifecycle is emitted on archive/restore transitions.
	KindEvolutionSkillLifecycle Kind = "evolution.skill.lifecycle"
)

var knownKinds = []Kind{
	KindAgentTurnStart,
	KindAgentTurnEnd,
	KindAgentLLMRequest,
	KindAgentLLMDelta,
	KindAgentLLMResponse,
	KindAgentLLMRetry,
	KindAgentContextCompress,
	KindAgentSessionSummarize,
	KindAgentToolExecStart,
	KindAgentToolExecEnd,
	KindAgentToolExecSkipped,
	KindAgentSteeringInjected,
	KindAgentFollowUpQueued,
	KindAgentInterruptReceived,
	KindAgentSubTurnSpawn,
	KindAgentSubTurnEnd,
	KindAgentSubTurnResultDelivered,
	KindAgentSubTurnOrphan,
	KindAgentError,
	KindChannelLifecycleStarted,
	KindChannelLifecycleInitialized,
	KindChannelLifecycleStartFailed,
	KindChannelLifecycleStopped,
	KindChannelWebhookRegistered,
	KindChannelWebhookUnregistered,
	KindChannelMessageOutboundQueued,
	KindChannelMessageOutboundSent,
	KindChannelMessageOutboundFailed,
	KindChannelRateLimited,
	KindBusPublishFailed,
	KindBusMessageDropped,
	KindBusCloseStarted,
	KindBusCloseCompleted,
	KindBusCloseDrained,
	KindGatewayStart,
	KindGatewayReady,
	KindGatewayShutdown,
	KindGatewayReloadStarted,
	KindGatewayReloadCompleted,
	KindGatewayReloadFailed,
	KindMCPServerConnected,
	KindMCPServerConnecting,
	KindMCPServerFailed,
	KindMCPToolDiscovered,
	KindMCPToolCallStart,
	KindMCPToolCallEnd,
	KindMeshPeerConnected,
	KindMeshPeerDisconnected,
	KindMeshCapabilityReceived,
	KindMeshCapabilityQueried,
	KindMeshDHTBootstrapStart,
	KindMeshDHTBootstrapDone,
	KindMeshDHTDiscovered,
	KindMeshDHTProvided,
	KindMeshRemoteDelegateStart,
	KindMeshRemoteDelegateEnd,
	KindMeshRemoteSpawnStart,
	KindMeshRemoteSpawnEnd,
	KindMeshTaskSubmit,
	KindMeshTaskUpdate,
	KindMeshReachabilityChanged,
	KindMeshRelayReservation,
	KindMeshRemoteAudit,
	KindMeshEconCharge,
	KindMeshEconDispute,
	KindMeshEconResolve,
	KindMeshEconSettle,
	KindMeshEconSettleDue,
	KindMeshEconOverdue,
	KindMeshCapabilityUnsigned,
	KindMeshError,
	KindMeshFanoutStart,
	KindMeshFanoutEnd,
	KindMeshBlobPut,
	KindMeshBlobGet,
	KindMeshPairCreated,
	KindMeshPairAccepted,
	KindMeshPairFailed,
	KindMeshSkillPull,
	KindMeshSkillPush,
	KindMeshSessionHomeWrite,
	KindMeshSessionHomeRead,
	KindMeshSessionHomeMigrate,
	KindMeshSessionHomeHome,
	KindMeshSessionHomeError,
	KindSwarmJoined,
	KindSwarmLeft,
	KindSwarmMemberJoined,
	KindSwarmMemberLeft,
	KindSwarmMemberExpired,
	KindSwarmOfferPublished,
	KindSwarmOfferAssigned,
	KindSwarmOfferExpired,
	KindSwarmOfferCancelled,
	KindSwarmOfferRetry,
	KindSwarmOfferDeadLetter,
	KindSwarmOfferDone,
	KindSwarmCoordinatorElected,
	KindSwarmStateWritten,
	KindSwarmRunStart,
	KindSwarmRunEnd,
	KindSwarmRunSubtask,
	KindSwarmRunInterrupted,
	KindSwarmContextNote,
	KindSwarmContextWritten,
	KindSwarmError,
	KindEvolutionRunStarted,
	KindEvolutionRunFinished,
	KindEvolutionDraftCandidate,
	KindEvolutionDraftQuarantined,
	KindEvolutionDraftAccepted,
	KindEvolutionDraftRejected,
	KindEvolutionSkillApplied,
	KindEvolutionSkillRollback,
	KindEvolutionSkillLifecycle,
}

// KnownKinds returns the runtime event kinds declared by this package.
func KnownKinds() []Kind {
	return append([]Kind(nil), knownKinds...)
}
