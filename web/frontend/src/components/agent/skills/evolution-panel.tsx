import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import {
  IconCheck,
  IconPlayerPlay,
  IconRefresh,
  IconX,
} from "@tabler/icons-react"
import { useState } from "react"
import { toast } from "sonner"

import {
  acceptEvolutionDraft,
  getEvolutionActivity,
  getEvolutionDrafts,
  getEvolutionStatus,
  rejectEvolutionDraft,
  runEvolution,
  type EvolutionDraft,
} from "@/api/evolution"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card"
import { ScrollArea } from "@/components/ui/scroll-area"

const ACTIVITY_TAIL = 20

function draftBadgeVariant(status: string) {
  switch (status) {
    case "accepted":
      return "default" as const
    case "candidate":
      return "secondary" as const
    case "quarantined":
      return "destructive" as const
    default:
      return "outline" as const
  }
}

function DraftRow({
  draft,
  onAccept,
  onReject,
  busy,
}: {
  draft: EvolutionDraft
  onAccept: (id: string, force: boolean) => void
  onReject: (id: string) => void
  busy: boolean
}) {
  const reviewable = draft.status === "candidate" || draft.status === "quarantined"
  return (
    <div className="flex items-start justify-between gap-3 py-2">
      <div className="min-w-0 space-y-1">
        <div className="flex items-center gap-2">
          <span className="truncate text-sm font-medium">
            {draft.target_skill_name || draft.id}
          </span>
          <Badge variant={draftBadgeVariant(draft.status)}>{draft.status}</Badge>
          {draft.change_kind ? (
            <Badge variant="outline">{draft.change_kind}</Badge>
          ) : null}
        </div>
        {draft.human_summary ? (
          <p className="text-muted-foreground line-clamp-2 text-xs">
            {draft.human_summary}
          </p>
        ) : null}
        {draft.scan_findings && draft.scan_findings.length > 0 ? (
          <p className="text-destructive text-xs">
            {draft.scan_findings.join("; ")}
          </p>
        ) : null}
      </div>
      {reviewable ? (
        <div className="flex shrink-0 gap-1">
          <Button
            size="icon"
            variant="ghost"
            disabled={busy}
            title={
              draft.status === "quarantined"
                ? "Accept anyway (force)"
                : "Accept draft"
            }
            onClick={() => onAccept(draft.id, draft.status === "quarantined")}
          >
            <IconCheck className="size-4" />
          </Button>
          <Button
            size="icon"
            variant="ghost"
            disabled={busy}
            title="Reject draft"
            onClick={() => onReject(draft.id)}
          >
            <IconX className="size-4" />
          </Button>
        </div>
      ) : null}
    </div>
  )
}

/**
 * Evolution panel (Track 157): draft review queue + audit tail + run-now,
 * backed by the daemon's /evolution/* proxy. First-cut scope — lifecycle
 * board and per-workspace filtering are follow-ups.
 */
export function EvolutionPanel() {
  const queryClient = useQueryClient()
  const [showActivity, setShowActivity] = useState(false)

  const statusQuery = useQuery({
    queryKey: ["evolution", "status"],
    queryFn: getEvolutionStatus,
    refetchInterval: 30_000,
  })
  const draftsQuery = useQuery({
    queryKey: ["evolution", "drafts"],
    queryFn: () => getEvolutionDrafts(),
    refetchInterval: 30_000,
  })
  const activityQuery = useQuery({
    queryKey: ["evolution", "activity"],
    queryFn: () => getEvolutionActivity(ACTIVITY_TAIL),
    enabled: showActivity,
    refetchInterval: showActivity ? 15_000 : false,
  })

  const invalidate = () => {
    void queryClient.invalidateQueries({ queryKey: ["evolution"] })
    void queryClient.invalidateQueries({ queryKey: ["skills"] })
  }

  const runMutation = useMutation({
    mutationFn: runEvolution,
    onSuccess: () => {
      toast.success("Cold-path run finished")
      invalidate()
    },
    onError: (err) =>
      toast.error(err instanceof Error ? err.message : "Evolution run failed"),
  })

  const acceptMutation = useMutation({
    mutationFn: ({ id, force }: { id: string; force: boolean }) =>
      acceptEvolutionDraft(id, force),
    onSuccess: () => {
      toast.success("Draft accepted")
      invalidate()
    },
    onError: (err) =>
      toast.error(err instanceof Error ? err.message : "Accept failed"),
  })

  const rejectMutation = useMutation({
    mutationFn: (id: string) => rejectEvolutionDraft(id, "rejected via web UI"),
    onSuccess: () => {
      toast.success("Draft rejected")
      invalidate()
    },
    onError: (err) =>
      toast.error(err instanceof Error ? err.message : "Reject failed"),
  })

  const status = statusQuery.data
  const drafts = (draftsQuery.data?.drafts ?? []).filter(
    (d) => d.status === "candidate" || d.status === "quarantined",
  )
  const busy =
    runMutation.isPending || acceptMutation.isPending || rejectMutation.isPending

  // Hide entirely when evolution is disabled and no drafts exist.
  if (status && !status.enabled && drafts.length === 0) {
    return null
  }

  return (
    <Card>
      <CardHeader className="flex flex-row items-center justify-between space-y-0 pb-3">
        <div>
          <CardTitle className="text-base">Evolution</CardTitle>
          <CardDescription>
            {status
              ? `mode=${status.mode}${status.enabled ? "" : " (disabled)"}`
              : "Loading…"}
          </CardDescription>
        </div>
        <div className="flex gap-2">
          <Button
            variant="outline"
            size="sm"
            onClick={() => setShowActivity((v) => !v)}
          >
            Activity
          </Button>
          <Button
            variant="outline"
            size="sm"
            disabled={busy || status?.enabled === false}
            onClick={() => runMutation.mutate()}
          >
            <IconPlayerPlay className="size-4" />
            Run now
          </Button>
          <Button
            variant="ghost"
            size="icon"
            onClick={invalidate}
            title="Refresh"
          >
            <IconRefresh className="size-4" />
          </Button>
        </div>
      </CardHeader>
      <CardContent className="space-y-4">
        {draftsQuery.isLoading ? (
          <p className="text-muted-foreground text-sm">Loading drafts…</p>
        ) : drafts.length === 0 ? (
          <p className="text-muted-foreground text-sm">
            No drafts awaiting review.
          </p>
        ) : (
          <div className="divide-y">
            {drafts.map((d) => (
              <DraftRow
                key={d.id}
                draft={d}
                busy={busy}
                onAccept={(id, force) => acceptMutation.mutate({ id, force })}
                onReject={(id) => rejectMutation.mutate(id)}
              />
            ))}
          </div>
        )}

        {showActivity ? (
          <div className="space-y-2">
            <p className="text-muted-foreground text-xs font-medium uppercase tracking-wide">
              Audit tail
            </p>
            <ScrollArea className="h-48 rounded-md border">
              <div className="space-y-1 p-2">
                {(activityQuery.data?.activity ?? []).length === 0 ? (
                  <p className="text-muted-foreground p-2 text-sm">
                    No activity recorded yet.
                  </p>
                ) : (
                  (activityQuery.data?.activity ?? []).map((e, i) => (
                    <div
                      key={`${e.ts}-${i}`}
                      className="flex items-baseline gap-2 text-xs"
                    >
                      <span className="text-muted-foreground shrink-0">
                        {new Date(e.ts).toLocaleString()}
                      </span>
                      <Badge variant="outline" className="shrink-0">
                        {e.op}
                      </Badge>
                      <span className="truncate">{e.workspace}</span>
                    </div>
                  ))
                )}
              </div>
            </ScrollArea>
          </div>
        ) : null}
      </CardContent>
    </Card>
  )
}
