# Rhizome Roadmap

> **Vision**: a private, per-user agent mesh — one human, their devices,
> their state, their money. Self-hosted, physically held.
>
> Work classification lives in [ALIGNMENT.md](ALIGNMENT.md): bucket A is
> built here, bucket B (cross-user economy) is parked on the
> `archive/pre-alignment` branch, bucket C is inherited harness utility.
> Sprint-level open items live in [.todo.md](.todo.md).

## The milestone: two-node lease/resume demo — **PROVEN**

**Boot authority (ALIGNMENT.md A2) was the research question the
project turned on.** It is now demonstrated end to end on real
hardware: `scripts/demo-lease.sh` runs two daemons, kills the
lease-holder with SIGKILL, and asserts takeover within N=20s
(observed ~9s), epoch advancement, stale-epoch fencing after restart,
and contiguous hash-chains — all checks passing. Design:
[docs/design/lease-resume.md](docs/design/lease-resume.md); build
landed on `aligned` (§13 steps 1–7, commits `be301c55`..`1e5cbc6d`).

Caveats carried forward from the honest-limits section below and the
design doc: the demo proves two-node honest-peer fencing only (not
BFT); `mesh.lease.enabled` defaults off; the demo runs two processes on
one host. V1 gaps are now closed: signing forwards end-to-end (full
`PendingEntry` replicated; holder mirrors + executes with seed-derived
keys — commits through `ca931bd3`), `activity`/`chat` scopes dropped,
stale-epoch forwards retry once after a record refresh. Remaining honest
limits: daemonless CLI bypasses the process-wide gate; approval trust
(sender asserts `StatusApproved`) is honest-peer, not delegation.

### What gets built

- **Lease**: TTL + heartbeat + automatic acquisition. Expiry is
  time-driven; handoff requires no cooperation from the old holder.
- **Fencing epochs**: every state write and every signing request carries
  its epoch; stale-epoch writes are rejected on arrival. A partitioned
  holder stops signing on its own (self-fencing).
- **HLC timestamps at ingress**: "who spoke first" without synchronized
  wall clocks.
- **Ingress routing**: all surfaces forward to the current lease-holder —
  one voice, no arbitration.
- **Per-datatype CAP policy**: money fences hard; conversational state
  chooses availability and reconciles via hash-chain after partition
  heals.
- **Signed hash-chained log**: appended only by the current
  lease-holder — `pkg/rhizome/lease` `Store` (per-scope JSONL chains,
  segment rotation, `AddRemote` merge).

### Success criteria — the demo

Two physical nodes (or two processes on separate machines) run the mesh.
One holds the lease and accepts writes from a surface (CLI, channel, or
web UI).

1. **Kill the lease-holder** (SIGKILL, not graceful shutdown).
2. **The other node takes over the lease within N seconds** — N is
   declared in the demo script/config, not hardcoded in prose.
3. **No divergent writes**: every accepted write appears in exactly one
   hash-chain position; post-heal reconciliation produces a single
   consistent log on both nodes.
4. **The dead holder's stale-epoch write is rejected**: after takeover,
   a write carrying the old epoch (replayed or emitted by a zombie
   process) is refused on arrival — demonstrated, not asserted.

The demo is scripted and repeatable (`scripts/` + recorded output), not
a one-off manual exercise.

### Honest limits

This milestone proves fencing and failover for a **two-node, honest-peer**
mesh over an authenticated channel. It is not Byzantine fault tolerance:
clock skew is bounded by assumption, a partitioned minority may stall
writes until healing, and money-path fencing still relies on the L1
nonce as final arbiter. Claims beyond that scope are out of bounds until
the design says otherwise.

## Session-home model — **BUILT** (PR #114, merged via `aligned`)

Chat/session state is per-device today (why the `chat` lease scope was
dropped). The session-home model gives each JSONL-backed agent session a
**pinned home peer** owning authoritative history: all writes route to
home over signed, hash-chained `SessionEvent`s
(`/rhizome/session-home/1.0.0`), replicas catch up via event tails or
`SessionBundle` snapshots over the blob protocol, and reads serve a fresh
replica or fail retryably. "Follow chat" is `rhizome mesh session
migrate` — a pinned 3-phase home migration, no auto-failover. Surfaces:
`rhizome mesh session` CLI, `/network/session-home/*` daemon endpoints,
web backend proxy. Design + as-built notes:
`docs/design/lease-resume.md` §14; implementation `pkg/sessionhome`.

Honest limits carried forward: single-writer at the pinned home only;
scope is `session.SessionStore` JSONL sessions (ACP/SubTurn ephemeral
sessions unchanged); replicas learn a remote home only via migration or
a `home` event — first contact defaults to local-home; replica interest
push is best-effort (pull catch-up always works).

## v0.18.0 — agent self-evolution — **SHIPPED** (Tracks 148–157; 158 pending tag)

Per-turn learning records → clustered patterns → LLM skill drafts →
guarded apply with provenance, rollback, retention, and feedback —
plus observability (`evolution.*` events + audit trail), evolved-skill
mesh sharing with manifest summaries, and a first-cut web review panel.
Operator docs: `docs/guides/evolution.md`,
`docs/operations/evolution-review.md`; release notes
`docs/release-notes/v0.18.0.md`.

## v0.19.0 — AIEOS depth — **SHIPPED** (Tracks 159–167; 168 cut; tag pending go-ahead)

Signed agent-manifest depth: posture `claims` (tools/sandbox/evolution/
policy_digest) from real config, receiver-enforced lifecycle (monotonic
revision, `mesh.manifest_ttl`, revocation tombstones), `mesh manifest`
verbs with `agent@peer` addressing, claim-gated dispatch
(`--require-claim`, `acl[].require_claims` → `claim_mismatch`), signed
attestation receipts (`mesh attest`, endorsement→peer-score seeding,
`draft accept --attest` provenance), and the canonical spec at
`docs/specs/agent-manifest.md`. Operator guide:
`docs/guides/mesh-manifests.md`.

## v0.20.0 — Module Ecosystem — **IN PROGRESS** (Tracks 170–181; 180-web cut; tag pending go-ahead)

The catalog becomes an ecosystem: `module update`/`rollback` + keep-2
retention, catalog schema **v6** `provides` agent-facing surfaces
(`openai_compatible`/`openai_audio`/`acp_agent`/`mcp_server`) resolved
via `module://<id>` (opt-in `module_autostart`), npm-pack installs,
generated config surfaces (owned `agents.list[]`/`tools.mcp` entries,
fail-closed on conflict), new tenants (`whisper-cpp`, `gemini-cli`,
`mcp-filesystem`, llama.cpp provides), federated signed indexes on both
the module catalog (`module_index.indexes[]`) and the market index
(`market_indexes[]`), the normative spec at
`docs/specs/module-catalog.md` + author guide, and advisory module-smoke
CI. Normative spec + author guide: `docs/specs/module-catalog.md`,
`docs/guides/module-authors.md`; operator docs updated in
`docs/guides/modules.md`, `local-inference.md`, `external-agents.md`;
release notes `docs/release-notes/v0.20.0.md`.
