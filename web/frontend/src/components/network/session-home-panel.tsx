import { IconCamera, IconRefresh } from "@tabler/icons-react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { useTranslation } from "react-i18next"

import {
  type SavedPeer,
  getSessionHomeStatus,
  migrateSessionHome,
  snapshotSessionHome,
} from "@/api/network"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"

const queryKey = ["network", "session-home"]

interface SessionHomePanelProps {
  peers: SavedPeer[]
}

function shortPeer(id: string): string {
  return id.length > 18 ? `${id.slice(0, 10)}…${id.slice(-6)}` : id
}

export function SessionHomePanel({ peers }: SessionHomePanelProps) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const [targets, setTargets] = useState<Record<string, string>>({})

  const query = useQuery({
    queryKey,
    queryFn: getSessionHomeStatus,
    refetchInterval: 15000,
    retry: 1,
  })

  const refresh = () => void queryClient.invalidateQueries({ queryKey })

  const migrate = useMutation({
    mutationFn: ({
      agent,
      key,
      target,
    }: {
      agent: string
      key: string
      target: string
    }) => migrateSessionHome(agent, key, target),
    onSettled: refresh,
  })

  const snapshot = useMutation({
    mutationFn: ({ agent, key }: { agent: string; key: string }) =>
      snapshotSessionHome(agent, key),
    onSettled: refresh,
  })

  const data = query.data
  const sessions = data?.sessions ?? []
  const peerChoices = peers
    .map((p) => p.peer_id)
    .filter((id) => id !== "" && id !== data?.local_peer)

  return (
    <Card>
      <CardHeader className="flex-row items-start justify-between gap-4">
        <div>
          <CardTitle>
            {t("pages.network.session_home", "Session Home")}
          </CardTitle>
          <CardDescription>
            {data?.enabled === false
              ? t(
                  "pages.network.session_home_disabled",
                  "Session-home routing is disabled.",
                )
              : t(
                  "pages.network.session_home_desc",
                  "Replicated session state — home peer, epoch, and replica freshness.",
                )}
            {data?.local_peer ? ` · ${shortPeer(data.local_peer)}` : ""}
          </CardDescription>
        </div>
        <Button
          variant="outline"
          size="sm"
          onClick={refresh}
          disabled={query.isFetching}
        >
          <IconRefresh
            className={`size-4 ${query.isFetching ? "animate-spin" : ""}`}
          />
        </Button>
      </CardHeader>
      <CardContent>
        {query.isLoading ? (
          <div className="space-y-3">
            <Skeleton className="h-8 w-full" />
            <Skeleton className="h-8 w-full" />
          </div>
        ) : query.isError ? (
          <div className="text-muted-foreground py-6 text-center text-sm">
            {t(
              "pages.network.session_home_unavailable",
              "Session-home status unavailable (daemon required).",
            )}
          </div>
        ) : sessions.length === 0 ? (
          <div className="text-muted-foreground py-6 text-center text-sm">
            {t(
              "pages.network.session_home_empty",
              "No replicated sessions yet.",
            )}
          </div>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-sm">
              <thead>
                <tr className="text-muted-foreground border-b text-left">
                  <th className="py-2 pr-4 font-medium">
                    {t("pages.network.session", "Session")}
                  </th>
                  <th className="py-2 pr-4 font-medium">
                    {t("pages.network.home", "Home")}
                  </th>
                  <th className="py-2 pr-4 font-medium">
                    {t("pages.network.epoch_seq", "Epoch/Seq")}
                  </th>
                  <th className="py-2 pr-4 font-medium">
                    {t("pages.network.replicas", "Replicas")}
                  </th>
                  <th className="py-2 pr-4 font-medium">
                    {t("pages.network.health", "Health")}
                  </th>
                  <th className="py-2 font-medium" />
                </tr>
              </thead>
              <tbody>
                {sessions.map((s) => {
                  const rowKey = `${s.session.agent_id}:${s.session.session_key}`
                  const target = targets[rowKey] ?? peerChoices[0] ?? ""
                  return (
                    <tr key={rowKey} className="border-b last:border-0">
                      <td className="py-2 pr-4">
                        <div className="font-medium">
                          {s.session.agent_id || "—"}
                        </div>
                        <div className="text-muted-foreground font-mono text-xs">
                          {s.session.session_key.length > 16
                            ? `${s.session.session_key.slice(0, 12)}…`
                            : s.session.session_key}
                        </div>
                      </td>
                      <td className="py-2 pr-4">
                        <div className="flex items-center gap-2">
                          <span className="font-mono text-xs">
                            {shortPeer(s.home_peer)}
                          </span>
                          {s.is_home && (
                            <Badge variant="default" className="text-xs">
                              {t("pages.network.home_here", "here")}
                            </Badge>
                          )}
                        </div>
                      </td>
                      <td className="py-2 pr-4 font-mono text-xs">
                        {s.epoch}/{s.seq}
                      </td>
                      <td className="py-2 pr-4 text-xs">
                        {s.replicas?.length
                          ? s.replicas.map(shortPeer).join(", ")
                          : "—"}
                      </td>
                      <td className="py-2 pr-4">
                        {s.health ? (
                          <Badge
                            variant="destructive"
                            className="text-xs"
                            title={s.health}
                          >
                            {t("pages.network.unhealthy", "unhealthy")}
                          </Badge>
                        ) : (
                          <Badge variant="secondary" className="text-xs">
                            {t("pages.network.ok", "ok")}
                          </Badge>
                        )}
                      </td>
                      <td className="py-2">
                        <div className="flex items-center gap-1">
                          {peerChoices.length > 0 && (
                            <>
                              <Select
                                value={target}
                                onValueChange={(v) =>
                                  setTargets((prev) => ({
                                    ...prev,
                                    [rowKey]: v,
                                  }))
                                }
                              >
                                <SelectTrigger className="h-7 w-32 text-xs">
                                  <SelectValue
                                    placeholder={t(
                                      "pages.network.migrate_to",
                                      "migrate to…",
                                    )}
                                  />
                                </SelectTrigger>
                                <SelectContent>
                                  {peerChoices.map((p) => (
                                    <SelectItem key={p} value={p}>
                                      {shortPeer(p)}
                                    </SelectItem>
                                  ))}
                                </SelectContent>
                              </Select>
                              <Button
                                variant="ghost"
                                size="sm"
                                className="h-7 px-2 text-xs"
                                disabled={migrate.isPending || !target}
                                onClick={() =>
                                  migrate.mutate({
                                    agent: s.session.agent_id,
                                    key: s.session.session_key,
                                    target,
                                  })
                                }
                              >
                                {t("pages.network.migrate", "Migrate")}
                              </Button>
                            </>
                          )}
                          <Button
                            variant="ghost"
                            size="sm"
                            className="h-7 px-2 text-xs"
                            disabled={snapshot.isPending}
                            onClick={() =>
                              snapshot.mutate({
                                agent: s.session.agent_id,
                                key: s.session.session_key,
                              })
                            }
                          >
                            <IconCamera className="size-3" />
                            {t("pages.network.snapshot", "Snapshot")}
                          </Button>
                        </div>
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
            {(migrate.isError || snapshot.isError) && (
              <p className="text-destructive mt-2 text-xs">
                {((migrate.error ?? snapshot.error) as Error)?.message}
              </p>
            )}
          </div>
        )}
      </CardContent>
    </Card>
  )
}
