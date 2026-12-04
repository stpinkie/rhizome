# Agent Self-Evolution Guide

Rhizome's evolution subsystem learns from completed agent turns and turns
repeated successful behavior into workspace skill improvements. This guide
covers operating it: configuration, the CLI, the daemon API, the web panel,
observability, and sharing evolved skills.

For the design rationale and safety model, see
[Agent Self-Evolution](../architecture/agent-self-evolution.md).

## Enablement

```json
"evolution": {
  "enabled": true,
  "mode": "draft",
  "cold_path_trigger": "after_turn"
}
```

| Mode | Behavior |
|------|----------|
| `observe` | Record learning data only. No drafts. |
| `draft` | Record + generate candidate drafts for review. |
| `apply` | Generate drafts and auto-apply accepted ones (bounded by `apply_max_per_day`; `apply_require_review` parks drafts for manual accept instead). |

`enabled: false` disables everything regardless of `mode`.

## CLI

All read verbs work daemonless off `evolution.state_dir`; mutations need
the daemon.

```bash
rhizome evolution status [--json]          # config + per-workspace counters + last runs
rhizome evolution run [--workspace|--agent|--all] [--dry-run]
rhizome evolution drafts [--state candidate|quarantined|accepted|rejected]
rhizome evolution draft show <id> [--diff]
rhizome evolution draft accept <id> [--force]   # quarantined requires --force
rhizome evolution draft reject <id> [reason]
rhizome evolution records [--kind task|pattern|feedback] [--limit N]
rhizome evolution skills [--workspace W]
rhizome evolution skills history <name>
rhizome evolution skills archive|restore <name>
rhizome evolution rollback <name> [--to <version>] [--dry-run]
rhizome evolution prune [--dry-run]
rhizome evolution feedback --signal good|bad [--record-id|--session-key] [reason]
rhizome evolution activity [--tail N] [--kind run.|draft.|skill.] [--json]
rhizome evolution share <name> [--allow-suspicious]
```

`evolution activity` reads the persisted audit trail
(`evolution-audit.jsonl` under the state dir) — it survives daemon
restarts, unlike `status`'s in-memory `last_runs`.

## Daemon API

```
GET  /evolution/status
GET  /evolution/drafts?workspace=&state=
GET  /evolution/records?workspace=&kind=&limit=
GET  /evolution/skills?workspace=
GET  /evolution/activity?workspace=&tail=&kind=
POST /evolution/run            {workspace|agent|all, dry_run}
POST /evolution/prune          {workspace|agent|all, dry_run}
POST /evolution/feedback       {workspace|agent, signal, record_id|session_key, reason?}
POST /evolution/drafts/<id>/accept   {workspace?, force?}
POST /evolution/drafts/<id>/reject   {workspace?, reason?}
POST /evolution/skills/<name>/rollback {workspace?, to?, dry_run?}
POST /evolution/skills/<name>/archive|restore {workspace?}
```

The web backend proxies these under `/api/evolution/*`; the Skills page
shows the review queue, run-now, and audit tail when evolution is enabled.

## Observability

Every lifecycle transition emits a runtime event **and** an audit entry:

- `evolution.run.started` / `evolution.run.finished` (with `run_id`, `duration_ms`, `error`)
- `evolution.draft.candidate` / `.quarantined` / `.accepted` / `.rejected`
- `evolution.skill.applied` / `.rollback` / `.lifecycle`

Events publish on the agent loop's runtime event bus (component
`evolution`); the audit trail appends JSONL to
`<state_dir>/evolution-audit.jsonl`, rotated at 10 MB keeping 3 archives.
`GET /evolution/activity` and `rhizome evolution activity` read it back.

## Sharing evolved skills

`rhizome evolution share <name>` is the operator-reviewed export path:

1. Requires the skill to carry `.evolution-origin.json` (written by every
   committed apply — records `draft_id`, `source_pattern_id`, `review`).
2. Re-scans the directory with the guard; suspicious content refuses
   unless `--allow-suspicious`.
3. Adds the name to `mesh.skill_share` (persisted to config; a running
   daemon picks it up on restart).

The marker travels inside the skill bundle, so a peer that
`rhizome mesh skill pull`s the skill keeps its evolution provenance —
`PullSkillResult.evolution_draft_id`, the web skills API
(`origin_kind: "evolution"`), and `agentmanifest`'s `evolved_skills`
summary (count + digest, never names) all surface it.

**Honest limits:** sharing is operator-reviewed export, not mesh-endorsed
content. The receiving peer's own guard scan still runs on pull; the
origin marker is provenance metadata, not a safety attestation.
