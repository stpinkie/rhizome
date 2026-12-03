import { launcherFetch } from "@/api/http"

// Client for the daemon's /evolution/* surface, proxied by the web backend
// under /api/evolution/*. All endpoints require a running daemon.

export interface EvolutionWorkspaceStatus {
  workspace: string
  task_records?: number
  unclustered_tasks?: number
  pattern_records?: number
  ready_patterns?: number
  drafts?: Record<string, number>
  skills?: Record<string, number>
  error?: string
}

export interface EvolutionStatus {
  enabled: boolean
  mode: string
  cold_path_trigger?: string
  state_dir?: string
  workspaces?: EvolutionWorkspaceStatus[]
  last_runs?: Record<string, unknown>
  recent_runs?: EvolutionAuditEntry[]
}

export interface EvolutionDraft {
  id: string
  workspace_id?: string
  created_at?: string
  source_record_id?: string
  target_skill_name?: string
  change_kind?: string
  human_summary?: string
  status: string
  review_notes?: string[]
  scan_findings?: string[]
}

export interface EvolutionAuditEntry {
  ts: string
  workspace: string
  op: string
  attrs?: Record<string, unknown>
}

async function request<T>(path: string, options?: RequestInit): Promise<T> {
  const res = await launcherFetch(path, options)
  if (!res.ok) {
    let message = `Request failed (${res.status})`
    try {
      const body = (await res.json()) as { error?: string }
      if (body.error) message = body.error
    } catch {
      // keep status message
    }
    throw new Error(message)
  }
  return res.json() as Promise<T>
}

export async function getEvolutionStatus(): Promise<EvolutionStatus> {
  return request<EvolutionStatus>("/api/evolution/status")
}

export async function getEvolutionDrafts(
  state?: string,
): Promise<{ drafts: EvolutionDraft[] }> {
  const params = state ? `?state=${encodeURIComponent(state)}` : ""
  return request(`/api/evolution/drafts${params}`)
}

export async function getEvolutionActivity(
  tail = 30,
): Promise<{ activity: EvolutionAuditEntry[] }> {
  return request(`/api/evolution/activity?tail=${tail}`)
}

export async function runEvolutionDryRun(): Promise<unknown> {
  return request("/api/evolution/run", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ dry_run: true }),
  })
}

export async function runEvolution(): Promise<unknown> {
  return request("/api/evolution/run", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({}),
  })
}

export async function acceptEvolutionDraft(
  id: string,
  force = false,
): Promise<unknown> {
  return request(`/api/evolution/drafts/${encodeURIComponent(id)}/accept`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ force }),
  })
}

export async function rejectEvolutionDraft(
  id: string,
  reason?: string,
): Promise<unknown> {
  return request(`/api/evolution/drafts/${encodeURIComponent(id)}/reject`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ reason: reason ?? "" }),
  })
}
