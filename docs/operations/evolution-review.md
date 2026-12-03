# Evolution Review Operations

Operator workflow for reviewing, applying, and rolling back evolved
skills. Pair with [the evolution guide](../guides/evolution.md) for CLI
and API reference.

## The review queue

Drafts land in `candidate` or `quarantined` state:

- **candidate** — passed the review scan; safe to accept.
- **quarantined** — guard/secret/structure findings or an apply failure.
  Requires `accept --force` (or the web UI's force-accept) to override;
  the override is recorded in the audit trail and draft notes.

```bash
rhizome evolution drafts --state quarantined
rhizome evolution draft show <id> --diff
rhizome evolution draft accept <id>
rhizome evolution draft reject <id> "reason"
```

A `reject` is terminal — the draft keeps occupying its source-pattern
slot so the cold path will not silently regenerate what you refused.

## Apply modes and budgets

- `mode: draft` never writes skills — review is entirely manual.
- `mode: apply` + `apply_require_review: true` (default) parks drafts as
  candidates for manual accept.
- `apply_require_review: false` auto-applies within
  `apply_max_per_day` (default 3 per rolling 24h); `protected_skills`
  names skills the cold path must never touch.

## Rollback

Every apply snapshots the pre-apply content (timestamped backup +
per-version snapshot under the evolution `backups/` dir, bounded by
`evolution.backup_keep`, default 5).

```bash
rhizome evolution skills history <name>          # version/rollback ledger
rhizome evolution rollback <name> --dry-run      # resolve target, no writes
rhizome evolution rollback <name>                  # newest pre-apply backup
rhizome evolution rollback <name> --to <version>   # named version snapshot
```

Rollback re-validates restored content through the same gate as an
apply, snapshots the current content first (rollback is itself
undoable), reconciles `.evolution-origin.json` provenance, and appends a
`Rollback: true` version-history entry.

## Retention

`evolution.retention_task_records_days` (90) and
`retention_drafts_days` (30) prune expired records via `RunLifecycleOnce`
or `rhizome evolution prune [--dry-run]`. Settled drafts and accepted
history are never pruned.

## Audit and events

`evolution-audit.jsonl` (10 MB × 3 rotation) records every transition —
runs, draft decisions, applies, rollbacks, lifecycle changes — with
workspace, op, and attrs. Query it:

```bash
rhizome evolution activity --tail 50
rhizome evolution activity --kind draft.quarantined
curl -H "Authorization: Bearer $TOKEN" \
  "$DAEMON/evolution/activity?tail=50&kind=skill."
```

Runtime events (`evolution.*` kinds) also publish on the agent loop's
event bus for subscribers.

## Failure modes worth knowing

- **Apply failed → quarantined**: the draft's skill write or provenance
  write failed; the skill file was rolled back. Read `scan_findings`
  for the error, fix the cause (permissions, disk), then force-accept
  or reject.
- **Stale candidate**: a candidate whose source pattern is no longer
  ready is skipped on refresh; it stays until pruned by retention.
- **Shared state_dir**: one `evolution.state_dir` serves all workspaces;
  records carry `workspace_id` for filtering — always pass `--workspace`
  when names collide.
