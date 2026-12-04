import { launcherFetch } from "@/api/http"

export interface NetworkPeerCapability {
  models?: string[]
  skills?: string[]
  agents?: string[]
  active_tasks?: number
  shareable_skills?: string[]
  agent_manifests?: Record<string, string>
  role?: string
}

export interface PeerConnInfo {
  remote_multiaddr: string
  direction: string
  transport: string
  stream_count: number
  opened_at?: string
}

export interface PeerOpStat {
  successes: number
  failures: number
  avg_latency_ns: number
}

export interface PeerOutcome {
  /** market_buy | market_sell | econ_charge | econ_settle | econ_dispute */
  op: string
  /** completed | failed | expired | disputed | resolved* | refunded | attested */
  outcome: string
  session_id?: string
  /** sha256 commitment to the settled value — never a raw amount. */
  value_hash?: string
  /** unix seconds */
  at: number
}

/** Per-unit accrued/settled sums in both directions (econ.UnitBalance). */
export interface EconUnitBalance {
  unit: string
  payable_accrued: string
  payable_settled: string
  receivable_accrued: string
  receivable_settled: string
}

/** Bilateral-economy split for one peer (econ.PeerSummary). */
export interface PeerEconSummary {
  /** receivable entries — charges this node billed the peer. */
  charges_issued: number
  /** payable entries — charges the peer billed this node. */
  charges_received: number
  settled: number
  disputed: number
  written_off?: number
  balances?: EconUnitBalance[]
  /** units over settle_threshold — advisory "time to settle". */
  over_threshold?: string[]
  /** units with accrued receivables stale past settle_grace_period. */
  overdue?: string[]
}

export interface PeerScoreView {
  successes: number
  failures: number
  avg_latency_ms: number
  last_error?: string
  score: number
  /** Read-time decay factor applied to score; <1 means evidence is stale. */
  decay?: number
  /** Per-operation success/failure/latency counters (delegate, spawn, …). */
  ops?: Record<string, PeerOpStat>
  /** Recent market-session + economy outcome reports. */
  outcomes?: PeerOutcome[]
  /** Bilateral-economy split for this peer (Track 146). */
  econ?: PeerEconSummary
}

export interface BandwidthView {
  total_in: number
  total_out: number
  rate_in: number
  rate_out: number
}

export interface NetworkPeer {
  peer_id: string
  addrs: string[]
  trusted: boolean
  capability?: NetworkPeerCapability
  conns?: PeerConnInfo[]
  latency_ms?: number
  score?: PeerScoreView
  last_seen?: string
  bandwidth?: BandwidthView
}

export interface DHTStatus {
  rendezvous: string
  rendezvous_cid: string
  mode: string
  routing_table_size: number
  bootstrap_peers: number
  discovered_peer_count: number
  has_provided: boolean
  has_discovered: boolean
  last_provide_time?: string
  last_discover_time?: string
}

export interface NetworkStatusResponse {
  name: string
  node_index: number
  peer_id: string
  identity: string
  reachability?: string
  addrs?: string[]
  relayed_addrs?: string[]
  peers?: NetworkPeer[]
  dht?: DHTStatus
  bandwidth?: BandwidthView
}

export interface SavedPeerCapability {
  models?: string[]
  skills?: string[]
  agents?: string[]
}

export interface SavedPeer {
  peer_id: string
  bootstrap_addrs: string[]
  trusted: boolean
  connected?: boolean
  capability?: SavedPeerCapability
}

export interface SavedPeersResponse {
  peer_id: string
  saved_peers: SavedPeer[]
}

export interface NetworkStatusOptions {
  bootstraps?: string[]
  timeout?: string
  listen?: string[]
  trust?: boolean
}

function buildQuery(options?: NetworkStatusOptions): string {
  const params = new URLSearchParams()
  if (options?.timeout) {
    params.set("timeout", options.timeout)
  }
  for (const b of options?.bootstraps ?? []) {
    if (b.trim() !== "") {
      params.append("bootstrap", b.trim())
    }
  }
  for (const l of options?.listen ?? []) {
    if (l.trim() !== "") {
      params.append("listen", l.trim())
    }
  }
  if (options?.trust) {
    params.set("trust", "true")
  }
  const query = params.toString()
  return query ? `?${query}` : ""
}

async function request<T>(path: string, options?: RequestInit): Promise<T> {
  const res = await launcherFetch(path, options)
  if (!res.ok) {
    throw new Error(await extractErrorMessage(res))
  }
  return res.json() as Promise<T>
}

export async function getNetworkStatus(
  options?: NetworkStatusOptions,
): Promise<NetworkStatusResponse> {
  return request<NetworkStatusResponse>(
    `/api/network/status${buildQuery(options)}`,
  )
}

export async function getNetworkSavedPeers(): Promise<SavedPeersResponse> {
  return request<SavedPeersResponse>(`/api/network/saved-peers`)
}

export async function untrustNetworkPeer(peerID: string): Promise<SavedPeer> {
  const params = new URLSearchParams({ action: "untrust", peer: peerID })
  return request<SavedPeer>(`/api/network/saved-peers?${params.toString()}`, {
    method: "POST",
  })
}

export async function removeNetworkPeer(peerID: string): Promise<void> {
  const params = new URLSearchParams({ peer: peerID })
  await request<void>(`/api/network/saved-peers?${params.toString()}`, {
    method: "DELETE",
  })
}

// --- Remote task operations (/api/network/tasks) ---

export interface MeshTaskInfo {
  task_id: string
  status: string
  agent_id?: string
  model?: string
  created_at?: string
  updated_at?: string
  error?: string
}

export interface MeshTaskListResponse {
  peer_id: string
  tasks?: MeshTaskInfo[]
}

export interface MeshTaskResultPayload {
  for_llm: string
  for_user?: string
  is_error?: boolean
}

export interface MeshTaskResponse {
  task_id?: string
  status: string
  result?: MeshTaskResultPayload
  tasks?: MeshTaskInfo[]
  error?: string
}

export interface MeshTaskSubmitRequest {
  peer: string
  agent_id?: string
  model?: string
  task: string
  tools?: string[]
}

export interface MeshTaskSubmitResponse {
  task_id: string
  peer_id: string
}

export async function listNetworkTasks(
  peer: string,
): Promise<MeshTaskListResponse> {
  const params = new URLSearchParams({ peer })
  return request<MeshTaskListResponse>(
    `/api/network/tasks?${params.toString()}`,
  )
}

export async function getNetworkTask(
  peer: string,
  task: string,
  wait?: string,
): Promise<MeshTaskResponse> {
  const params = new URLSearchParams({ peer, task })
  if (wait) {
    params.set("wait", wait)
  }
  return request<MeshTaskResponse>(`/api/network/tasks?${params.toString()}`)
}

export async function submitNetworkTask(
  body: MeshTaskSubmitRequest,
): Promise<MeshTaskSubmitResponse> {
  return request<MeshTaskSubmitResponse>(`/api/network/tasks`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  })
}

export async function cancelNetworkTask(
  peer: string,
  task: string,
): Promise<MeshTaskResponse> {
  const params = new URLSearchParams({ action: "cancel", peer, task })
  return request<MeshTaskResponse>(`/api/network/tasks?${params.toString()}`, {
    method: "POST",
  })
}

// --- Swarms (/api/network/swarms) ---

export interface SwarmMember {
  peer_id: string
  last_seen?: string
  source?: string
  cap_digest?: string
  active_tasks?: number
}

export interface SwarmInfo {
  id: string
  joined: boolean
  joined_at?: string
  coordinator?: string
  epoch?: number
  members?: SwarmMember[]
  last_state_write?: string
}

export interface SwarmStatusResponse {
  peer_id?: string
  swarms?: SwarmInfo[]
}

/** A single claim on a tracked offer, in the order the offerer ranked it. */
export interface SwarmClaim {
  claimant: string
  cap_digest?: string
  active_tasks: number
  score?: number
}

export interface SwarmOffer {
  offer_id: string
  swarm_id?: string
  agent_id?: string
  task?: string
  offerer?: string
  created_at?: string
  status: string
  task_id?: string
  assignee?: string
  error?: string
  claims?: SwarmClaim[]
}

export interface SwarmOffersResponse {
  swarm_id: string
  offers?: SwarmOffer[]
}

export interface SwarmRunSubtask {
  agent_id?: string
  task: string
  status: string
  peer_id?: string
  task_id?: string
  result?: string
  error?: string
}

export interface SwarmRunResult {
  run_id?: string
  swarm_id: string
  goal: string
  status?: string
  subtasks: SwarmRunSubtask[]
  summary: string
  duration_ms?: number
}

export interface SwarmRunRecord {
  run_id: string
  swarm_id: string
  goal: string
  status: string
  subtasks?: SwarmRunSubtask[]
  summary?: string
  started_at?: string
  finished_at?: string
  duration_ms?: number
  retry_of?: string
}

export interface SwarmRunsResponse {
  swarm_id: string
  runs?: SwarmRunRecord[]
}

export async function getSwarmRuns(swarm: string): Promise<SwarmRunsResponse> {
  return request<SwarmRunsResponse>(
    `/api/network/swarms/${encodeURIComponent(swarm)}/runs`,
  )
}

/** One member's answer in a swarm doctor/health report. */
export interface SwarmDoctorMember {
  peer_id: string
  reachable: boolean
  lists_us: boolean
  epoch?: number
  error?: string
}

/** Roster-convergence report — GET /network/swarms/<id>/health. */
export interface SwarmHealth {
  swarm_id: string
  self_id: string
  coordinator?: string
  coordinator_up: boolean
  queried: number
  reachable: number
  asymmetric?: string[]
  undiscovered?: string[]
  members?: SwarmDoctorMember[]
}

export async function getSwarmHealth(swarm: string): Promise<SwarmHealth> {
  return request<SwarmHealth>(
    `/api/network/swarms/${encodeURIComponent(swarm)}/health`,
  )
}

export async function createPairBundle(
  ttl?: string,
): Promise<{ bundle: string; ttl: string }> {
  return request(`/api/network/pair`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ ttl: ttl ?? "" }),
  })
}

export async function acceptPairBundle(
  bundle: string,
): Promise<{ peer_id: string; paired: boolean }> {
  return request(`/api/network/pair/accept`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ bundle }),
  })
}

export async function getSwarms(): Promise<SwarmStatusResponse> {
  return request<SwarmStatusResponse>(`/api/network/swarms`)
}

export async function swarmAction(
  swarm: string,
  action: "join" | "leave",
): Promise<{ warning?: string }> {
  return request(`/api/network/swarms`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ swarm, action }),
  })
}

export async function getSwarmOffers(
  swarm: string,
): Promise<SwarmOffersResponse> {
  return request<SwarmOffersResponse>(
    `/api/network/swarms/${encodeURIComponent(swarm)}/offers`,
  )
}

export async function submitSwarmOffer(
  swarm: string,
  body: { agent_id: string; model?: string; task: string; tools?: string[] },
): Promise<{ offer_id: string }> {
  return request(`/api/network/swarms/${encodeURIComponent(swarm)}/offers`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  })
}

export async function cancelSwarmOffer(
  swarm: string,
  offerID: string,
): Promise<{ offer_id: string; status: string }> {
  return request(
    `/api/network/swarms/${encodeURIComponent(swarm)}/offers/cancel`,
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ offer_id: offerID }),
    },
  )
}

export async function runSwarmGoal(
  swarm: string,
  goal: string,
  agentID?: string,
): Promise<SwarmRunResult> {
  return request<SwarmRunResult>(
    `/api/network/swarms/${encodeURIComponent(swarm)}/run`,
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ goal, agent_id: agentID }),
    },
  )
}

// --- Mesh audit trail (/api/network/audit) ---

export interface MeshAuditEntry {
  ts?: string
  peer_id?: string
  op?: string
  agent_id?: string
  ref?: string
  status?: string
  duration_ms?: number
  detail?: string
}

export interface MeshAuditResponse {
  entries: MeshAuditEntry[]
  count: number
}

export async function getNetworkAudit(tail = 50): Promise<MeshAuditResponse> {
  const params = new URLSearchParams({ tail: String(tail) })
  return request<MeshAuditResponse>(`/api/network/audit?${params.toString()}`)
}

// --- Mesh activity feed (/api/network/activity + /api/network/events SSE) ---

export interface MeshActivityEntry {
  time: string
  kind: string
  source?: string
  attrs?: Record<string, unknown>
}

export interface MeshActivityResponse {
  events?: MeshActivityEntry[]
}

/**
 * Filter for the activity feed — mirrors the daemon's /network/activity
 * query params (kind exact or "prefix.*", peer attrs-mention, swarm exact,
 * since as Go duration or RFC3339).
 */
export interface ActivityFilter {
  kind?: string
  peer?: string
  swarm?: string
  since?: string
}

export async function getNetworkActivity(
  tail = 50,
  filter?: ActivityFilter,
): Promise<MeshActivityResponse> {
  const params = new URLSearchParams({ tail: String(tail) })
  for (const key of ["kind", "peer", "swarm", "since"] as const) {
    const v = filter?.[key]?.trim()
    if (v) params.set(key, v)
  }
  return request<MeshActivityResponse>(
    `/api/network/activity?${params.toString()}`,
  )
}

/**
 * Correlation report assembled from the task store, swarm offers/runs,
 * activity feed, and audit tail. Matches a task, offer, or run id.
 */
export interface NetworkTraceReport {
  id: string
  /** MeshTaskSnapshot — serializes Go field names (no json tags). */
  task?: {
    ID: string
    CorrID?: string
    Owner?: string
    AgentID?: string
    Model?: string
    Status?: string
    Result?: unknown
    Err?: string
    CreatedAt?: string
    UpdatedAt?: string
  }
  offer?: Record<string, unknown>
  run?: Record<string, unknown>
  events?: MeshActivityEntry[]
  audit?: MeshAuditEntry[]
}

export async function getNetworkTrace(id: string): Promise<NetworkTraceReport> {
  return request<NetworkTraceReport>(
    `/api/network/trace?id=${encodeURIComponent(id)}`,
  )
}

/**
 * Open the unified mesh/swarm SSE event stream. Returns null when EventSource
 * is unavailable; the caller should fall back to polling getNetworkActivity.
 * Each `data:` frame is one runtime event ({kind, time, source, attrs}).
 */
export function openNetworkEventStream(
  onEvent: (entry: MeshActivityEntry) => void,
  onError?: () => void,
): EventSource | null {
  if (typeof EventSource === "undefined") return null
  const src = new EventSource("/api/network/events")
  src.onmessage = (msg) => {
    try {
      const raw = JSON.parse(msg.data) as {
        kind?: string
        time?: string
        source?: { component?: string; name?: string }
        attrs?: Record<string, unknown>
      }
      onEvent({
        time: raw.time ?? "",
        kind: raw.kind ?? "",
        source: raw.source
          ? [raw.source.component, raw.source.name].filter(Boolean).join("/")
          : undefined,
        attrs: raw.attrs,
      })
    } catch {
      // ignore malformed frames
    }
  }
  if (onError) src.onerror = onError
  return src
}

async function extractErrorMessage(res: Response): Promise<string> {
  try {
    const raw = await res.text()
    if (raw.trim() === "") {
      return `API error: ${res.status} ${res.statusText}`
    }
    try {
      const body = JSON.parse(raw) as {
        error?: string
        errors?: string[]
      }
      if (Array.isArray(body.errors) && body.errors.length > 0) {
        return body.errors.join("; ")
      }
      if (typeof body.error === "string" && body.error.trim() !== "") {
        return body.error
      }
    } catch {
      return raw.trim()
    }
  } catch {
    // ignore invalid body
  }
  return `API error: ${res.status} ${res.statusText}`
}

// --- Session home (mesh.session_home) ---

export interface SessionHomeRecord {
  session: { agent_id: string; session_key: string }
  home_peer: string
  epoch: number
  seq: number
  snapshot_hash?: string
  snapshot_seq?: number
  updated_at: string
  replicas?: string[]
  is_home: boolean
  health?: string
}

export interface SessionHomeStatus {
  enabled: boolean
  local_peer: string
  sessions: SessionHomeRecord[]
}

export interface SessionHomeEvent {
  session: { agent_id: string; session_key: string }
  epoch: number
  seq: number
  prev_hash?: string
  hash: string
  op: Record<string, unknown>
  author: string
  home_peer: string
  created_at: string
}

export async function getSessionHomeStatus(): Promise<SessionHomeStatus> {
  return request<SessionHomeStatus>(`/api/network/session-home`)
}

export async function getSessionHomeSession(
  agent: string,
  key: string,
): Promise<Record<string, unknown>> {
  const params = new URLSearchParams({ agent, key })
  return request<Record<string, unknown>>(
    `/api/network/session-home/session?${params.toString()}`,
  )
}

export async function getSessionHomeEvents(
  agent: string,
  key: string,
  since = 0,
): Promise<{
  events: SessionHomeEvent[]
  seq: number
  epoch: number
  bundle_ref?: string
}> {
  const params = new URLSearchParams({ agent, key, since: String(since) })
  return request(`/api/network/session-home/events?${params.toString()}`)
}

export async function migrateSessionHome(
  agent: string,
  key: string,
  target: string,
): Promise<Record<string, unknown>> {
  return request<Record<string, unknown>>(
    `/api/network/session-home/session/migrate`,
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ agent, key, target }),
    },
  )
}

export async function snapshotSessionHome(
  agent: string,
  key: string,
): Promise<Record<string, unknown>> {
  return request<Record<string, unknown>>(
    `/api/network/session-home/session/snapshot`,
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ agent, key }),
    },
  )
}
