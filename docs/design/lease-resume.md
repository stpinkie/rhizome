# A2 Boot Authority — Lease, Fencing & Resume

> Status: **design complete** — all decisions locked, wire schemas specified.
> Ready for implementation per §13. Milestone: ROADMAP.md "two-node
> lease/resume demo". Classification: bucket A (ALIGNMENT.md A2).

## 1. Threat model & scope

Two (later N) honest nodes forming an authenticated mesh. One human operator;
no Byzantine adversary inside the trust boundary. Threats in scope:

- **Crash/kill of the lease-holder** — SIGKILL, power loss, network partition.
- **Zombie writer** — a partitioned or restarted node emitting writes signed
  with a stale epoch.
- **Clock skew** — bounded, unknown magnitude; no synchronized wall clocks
  assumed. HLC (§5) is the ordering primitive; wall time only drives lease
  expiry, which is safe under skew because expiry is conservative (TTL >>
  expected skew).

Out of scope (explicit non-goals):

- Byzantine fault tolerance. A node that holds a valid lease key and lies
  about its epoch is not defended against — the L1 nonce remains the final
  arbiter on the money path.
- Sybil/join authentication — handled by existing mesh identity + pairing.
- Multi-human or multi-tenant authority — one operator, one authority domain.

Honest-peer assumption means fencing can be cooperative-plus-cryptographic:
epochs are signed, rejection is deterministic, and self-fencing covers the
partitioned-minority case without needing a quorum.

## 2. State inventory & CAP table

`[DECIDED]` — scope is **all authoritative state**, with per-datatype leases.
Each datatype is an independent lease scope; a node may hold some scopes and
not others.

| Scope | Authoritative state | Policy | Rationale |
|---|---|---|---|
| `workspace` | Files under the agent workspace (`pkg/tools/fs` writes) | **Fence hard** + reconcile | Primary user state; content conflicts already handled by `pkg/rhizome/merge` three-way + git commits |
| `config` | `~/.rhizome` config mutations | **Fence hard** | Small, rare, must not fork |
| `signing` | `pkg/web3` pending-approval queue + `ExecuteApproved` | **Fence hard** | Money-adjacent; stale-epoch signing is the worst case. L1 nonce is final arbiter but we reject before broadcast |
| `tasks` | Mesh agent-task acceptance (`/rhizome/agent-task`) | **Fence hard** | `[DECIDED]` — tasks gated too: executor rejects tasks unless it holds the `tasks` lease (or the task's target scope) |
| `blackboard`/`swarm` | Swarm shared context, offers, runs | **Out of scope v1** | Ephemeral, swarm-scoped, already has its own coordinator epoch — do not double-lease |
| — (dropped) | `activity`, `chat` scopes | **Removed** | `activity` is a *derived projection* of already-fenced events — gating it would double-commit forensic data. `chat` sessions are per-device state pending the session-home model (§14). Neither is authoritative shared state in v1 |

"Fence hard" = only the current epoch-holder may commit writes; stale-epoch
writes are rejected on arrival and at self-check before signing.

## 3. Lease mechanics

- **Lease record** — signed statement `{scope, holder_peer_id, epoch,
  issued_htime, expires_at, prev_record_hash}` stored at
  `<RHIZOME_HOME>/lease/<scope>.json` `[DECIDED: separate state dir]`.
- **TTL + heartbeat** `[DECIDED]` — `mesh.lease.ttl = 10s`,
  `mesh.lease.heartbeat = 3s` for the demo. Holder renews every
  heartbeat; lease valid until `expires_at = last_renewal + ttl`.
  Takeover bound **N = 20s**, declared in the demo config — covers
  ttl + heartbeat + propagation slack with margin for LAN skew.
- **Acquisition** — a node may acquire an expired/unheld scope by issuing a
  new record with `epoch = last_seen_epoch + 1`, signed by its lease key,
  gossiped via the lease protocol. If two nodes campaign simultaneously,
  deterministic tie-break: higher epoch wins; equal epoch → lower peer ID
  wins. Both rules are computable by any observer, no coordinator needed.
- **Handoff requires no cooperation** — expiry is purely time-driven; the old
  holder's consent is never requested.
- **Self-fencing** — the holder tracks its own renewal success. After
  `ttl/2` without a successful renew it stops accepting local writes for
  that scope and stops signing (§4). A partitioned minority fences itself
  without needing to hear from the new holder.

## 4. Fencing epochs

- Every state write and every signing request carries
  `{scope, epoch, hlc, signature}` where the signature covers the payload
  plus those fields — a stripped or replayed envelope fails verification.
- **Rejection rule** — receiver rejects any write whose epoch is below the
  highest epoch it has accepted (or seen gossiped) for that scope. Equal
  epoch + different payload hash = fork evidence → reject and log.
- **Self-fencing on partition** — covered in §3: renewal failure halts local
  commit + signing for the scope even if the node still believes it holds
  the lease.
- **Epoch issuance** — monotonic per scope, incremented only on acquisition.
  Never reused, never decremented. Persisted in the lease record so a
  restarted node cannot roll back.

## 5. HLC timestamps at ingress

ingress-stamped hybrid logical clock per node:

- State: `{physical_ms, logical_counter, node_id}` persisted at
  `<RHIZOME_HOME>/lease/hlc.json` — survives restart.
- Update rule on local event: `physical = max(local_physical, last_physical,
  remote_physical_seen)`; `logical++` on tie; `node_id` breaks final ties.
- Every ingress write is stamped before fencing checks; the stamp rides the
  hash-chain entry so "who spoke first" is decidable post-hoc without
  synchronized clocks.
- Wall-clock skew bound: assumed << ttl/4 for the demo (LAN/NTP-grade). If
  skew exceeds that, lease expiry becomes the weak point — flagged as an
  honest limit, not solved here.

## 6. Signed hash-chained log

`[DECIDED]` — **Option B: one chain per lease scope.**

**Option A — one chain per node.** Every fenced write across scopes
  appends to a single chain in HLC order. Pro: total ordering, one
  reconciliation pass. Con: during a partition two nodes can each hold
  *different* scope leases and both append — the chain then has two
  legitimate appenders, weakening "appended only by the current
  lease-holder" to per-scope rather than per-chain.
- - **Option B — one chain per lease scope.** Each scope's log is appended
  only by that scope's current holder; partition divergence is naturally
  per-scope. Pro: preserves the single-appender invariant exactly; fencing
  epoch and chain position are 1:1. Con: N chains to store/reconcile;
  no cross-scope ordering (acceptable — scopes are independent datatypes).

Rationale: the milestone's criterion — "every accepted write appears in
exactly one hash-chain position" — is per-scope anyway, and Option B keeps
the cryptographic invariant clean under per-datatype failover.
Cross-scope ordering is not needed for correctness, only for forensics,
and HLC stamps preserve it observationally.

Chain entry: `{seq, hlc, scope, epoch, op, payload_hash, prev_hash,
signature}` — `prev_hash` links to the prior entry in the same scope chain;
`signature` by the scope-holder's lease key. Storage:
`<RHIZOME_HOME>/lease/logs/<scope>.jsonl` (append-only, fsync per append).

**Rotation `[DECIDED]`: configurable, audit-matching defaults.**
`mesh.lease.chain_max_bytes` (default 10 MiB) caps each segment;
`mesh.lease.chain_keep` (default 3) generations retained. Unlike the audit
log, rotation preserves chain continuity: each new segment's first entry
records `prev_segment_head` (hash of the last entry of the prior segment),
so verification walks the segment chain. Config knobs rather than constants
so the demo can exercise rotation with small values.

Reconciliation after heal: peers exchange chain heads via the lease
protocol; the follower verifies signatures + links, then appends any
missing entries **in `seq` order** — `seq` is the total order within a
scope (assigned contiguously by the appender), and a `seq` collision with
different content is `ErrFork` evidence, not something to be ordered
around. Entries claiming an epoch lower than the reconciled head are
dropped as stale — this is where fencing and the chain meet: the chain
is the evidence, the epoch is the verdict. HLC remains in every entry
for "who spoke first" forensics but is deliberately *not* the merge
key: under correct fencing there is exactly one appender sequence, so
seq ordering is total and unambiguous.

## 7. Wire protocol — `/rhizome/lease/1.0.0` `[DECIDED]`

New libp2p protocol (alongside `/rhizome/agent-task/1.0.0` etc.):

| Message | Direction | Purpose |
|---|---|---|
| `Acquire` | challenger → observers | New lease record claim (scope, epoch, expiry, sig) |
| `Renew` | holder → observers | Heartbeat extending `expires_at` |
| `Release` | holder → observers | Graceful voluntary release |
| `LeaseState` | any → any | Full current record for a scope (anti-entropy catch-up) |
| `ChainHead` / `ChainEntries` | any → any | Hash-chain head + missing-entry fetch for reconciliation |
| `ForwardWrite` | non-holder → holder | Surface write proxied to current holder (§8) — `[DECIDED]` dedicated stream on this protocol, not `/rhizome/agent/1.0.0` |

**Compatibility `[DECIDED]`: require upgrade.** Peers that cannot speak
`/rhizome/lease/1.0.0` are unsupported on a fenced mesh — no legacy bypass.
Mixed-version operation is out of scope for v1; the fork has ~zero external
consumers, so upgrade-all is the honest posture. Un-leased peers simply
never appear in lease gossip and their writes to fenced scopes have no
valid epoch → rejected by construction.

Records and chain heads gossip on mesh join and on change.

**Framing `[DECIDED]`: hybrid.** Two stream shapes on the one protocol ID:

- **Request/response** (agenttask-style, `stream.ReliableConn` frames):
  `Acquire`, `Release`, `ForwardWrite`, `ChainHead`, `ChainEntries` —
  connection-oriented ops, one request → one response per stream.
- **Gossip stream**: one long-lived multi-message stream per peer carrying
  steady-state `Renew` heartbeats and `LeaseState` anti-entropy broadcasts.
  Frames are self-describing (`{kind, payload}`); receivers must tolerate
  out-of-order and duplicate delivery — lease records are idempotent
  (highest epoch wins) and chain entries dedupe by hash.

**Signing canonicalization:** signed payloads (lease records, chain entries,
`ForwardWrite` envelopes) contain struct fields only — **no JSON maps**
(`encoding/json` map ordering is non-deterministic). Sign over the canonical
marshal of the struct; verifiers re-marshal and compare bytes before
checking the signature.

**Message schemas** (field-level, JSON over ReliableConn frames):

```go
// LeaseRecord — the signed authority statement, gossiped and persisted.
type LeaseRecord struct {
    Scope        string    `json:"scope"`          // "workspace", "config", …
    Holder       string    `json:"holder"`         // peer ID of epoch holder
    Epoch        uint64    `json:"epoch"`          // monotonic per scope
    IssuedAt     time.Time `json:"issued_at"`
    ExpiresAt    time.Time `json:"expires_at"`
    PrevRecord   string    `json:"prev_record"`    // hash of prior record, "" for genesis
    Signature    string    `json:"signature"`      // hex ed25519 over canonical record-minus-sig
}

// Acquire — request/response: claim an expired/unheld scope.
type Acquire struct {
    Record LeaseRecord `json:"record"`             // Epoch = last_seen + 1
}

// Renew — gossip stream: heartbeat extending ExpiresAt.
type Renew struct {
    Scope     string    `json:"scope"`
    Epoch     uint64    `json:"epoch"`
    ExpiresAt time.Time `json:"expires_at"`
    Signature string    `json:"signature"`         // over scope|epoch|expires_at
}

// Release — request/response: voluntary step-down.
type Release struct {
    Scope     string `json:"scope"`
    Epoch     uint64 `json:"epoch"`
    Signature string `json:"signature"`
}

// LeaseState — gossip + request/response: anti-entropy catch-up.
type LeaseState struct {
    Scope  string       `json:"scope"`
    Record *LeaseRecord `json:"record,omitempty"`  // nil = known-unheld
}

// ChainEntry — appended to <scope>.jsonl; also fetched via ChainEntries.
type ChainEntry struct {
    Seq           uint64    `json:"seq"`
    HLC           HLC       `json:"hlc"`            // {physical_ms, logical, node_id}
    Scope         string    `json:"scope"`
    Epoch         uint64    `json:"epoch"`
    Op            string    `json:"op"`            // "write", "config_set", "sign_request", …
    PayloadHash   string    `json:"payload_hash"`  // sha256 of canonical payload
    PrevHash      string    `json:"prev_hash"`
    PrevSegHead   string    `json:"prev_seg_head,omitempty"` // set on segment-first entries
    Signature     string    `json:"signature"`
}

// ChainHead / ChainEntries — reconciliation fetch.
type ChainHead struct {
    Scope     string `json:"scope"`
    SegHash   string `json:"seg_hash"`  // hash of newest segment's last entry
    SegCount  int    `json:"seg_count"`
}
type ChainEntries struct {
    Scope   string       `json:"scope"`
    Entries []ChainEntry `json:"entries"` // bounded batch; caller repeats until caught up
}

// ForwardWrite — non-holder → holder write proxy.
type ForwardWrite struct {
    Scope     string          `json:"scope"`
    Epoch     uint64          `json:"epoch"`      // sender's believed epoch; holder verifies
    Op        string          `json:"op"`
    Payload   json.RawMessage `json:"payload"`
    Signature string          `json:"signature"`  // by SENDER's lease key — proves origin, not authority
}
```

## 8. Ingress routing

- Every surface (CLI, channel, web UI/backend, gateway) resolves the current
  holder per scope from the local lease directory — the same replicated
  state the protocol maintains, so no extra lookup round-trip.
- **Holder local** → write proceeds through the normal path with
  `{scope, epoch, hlc}` stamped.
- **Non-holder** → surface forwards the write via `ForwardWrite` (dedicated
  lease-protocol stream `[DECIDED]`) to the holder; holder re-stamps hlc at
  *its* ingress (the authoritative stamp), verifies epoch, commits, returns
  result. If no reachable holder → surface returns "no lease-holder" —
  all scopes are fence-hard, so there is no local-append fallback in v1.
- **Stale holder after takeover** → its `ForwardWrite`s arrive with the old
  epoch → rejected; its own self-fencing should already have stopped it.

## 9. Signing identity `[DECIDED: domain-separated child key]`

SLIP-0010 only derives numeric child indices — it cannot express a named
`/lease` child. Instead: **HKDF-SHA256** with
`info = "rhizome-lease-key"` → 32-byte ed25519 seed → keypair. The HKDF
input is the node's **SLIP-0010 private key** (not the BIP39 seed — the
seed is shared across all node indices of a mnemonic, which would let
two nodes sign as each other; the per-node private key gives each node
index its own lease key). Domain-separated from the identity key and the
network key, deterministic across restarts, and requires no
mnemonic-path changes (`pkg/rhizome/lease.DeriveKey`). Same construction
reused for all scope lease keys (one key, scope is in the signed payload).

This also fills the A1 gap flagged in ALIGNMENT.md — the pattern generalizes
to `"rhizome-funds-key"`, `"rhizome-session-key"` later without new
machinery.

## 10. Mesh task gating `[DECIDED]`

`/rhizome/agent-task` submit/result paths gain a lease check:

- `task submit` is gated by the **single `tasks` lease scope**
  `[DECIDED]` — task admission is one authority gate; which capability
  runs doesn't change who should accept work. Per-capability scopes are a
  documented future extension if a real need appears (e.g. splitting
  `tasks.fs` from `tasks.web3` for heterogeneous nodes).
- Executor rejects with a new non-econ reject class (`no_lease`) when it
  does not hold the scope's current epoch — failover then proceeds to the
  next candidate exactly like `price_floor` did, minus the econ machinery
  (which stays quarantined behind `-tags economy`).
- Synchronous `delegate`/`route` get the same gate at dispatch.

## 11. Demo plan (success criteria mapping)

Scripted as `scripts/demo-lease.sh` (or `.ps1`), runnable on two machines
or two processes; config declares `ttl`, `heartbeat`, `N`.

1. **Setup** — node A and node B onboarded, peered, `lease` scopes all
   unheld. A campaigns and acquires all scopes (deterministic: first valid
   `Acquire` wins; B observes via gossip).
2. **Baseline write** — file write via surface on A; verify chain entry +
   epoch on both nodes after sync.
3. **Kill** — `kill -9` the A daemon mid-heartbeat.
4. **Takeover** — B's renewals to A fail; after `expires_at` B campaigns,
   `epoch+1`, acquires. Assert wall time ≤ N.
5. **Post-takeover write** — write on B succeeds at epoch+1; verify A's
   corpse cannot commit (process is dead — demonstrated trivially; the real
   test is step 6).
6. **Stale-epoch rejection** — craft/replay a write signed with epoch_old
   (test harness holds A's lease key or replays a captured envelope) →
   rejected on arrival at B, logged as fencing evidence. Also: restart A —
   it observes epoch_old < epoch_new, self-fences, refuses local writes for
   the scope until it re-acquires legitimately.
7. **Partition variant (optional)** — iptables-drop A↔B; B takes over;
   heal; verify chain reconciliation merges entries with no duplicate
   positions and no accepted divergent writes.

Recorded output committed alongside the script (per ROADMAP: "scripted and
repeatable, not a one-off").

## 12. Decisions log (all locked)

| # | Question | Decision |
|---|---|---|
| 1 | `activity`/`chat` scope type | **Full leases** — uniform mechanism; partition minority stalls (accepted, matches honest limits). Downgrade path: chain-only append documented in §2. |
| 2 | Chain granularity | **One chain per lease scope** (§6 Option B) — preserves single-appender invariant under per-datatype failover. |
| 3 | `ForwardWrite` transport | **Dedicated stream on `/rhizome/lease/1.0.0`** — self-contained, no coupling to agent-task semantics. |
| 4 | Mixed-version peers | **Require upgrade** — no legacy bypass; un-leased peers' writes fail epoch checks by construction. |
| 5 | Epoch naming | **Rename swarm's to `CoordinatorEpoch`** (JSON tag stays `epoch` for wire compat); lease side uses `Epoch` inside `pkg/rhizome/lease`. |
| 6 | Config surface | **`mesh.lease.*`** — groups with mesh coordination knobs: `mesh.lease.ttl`, `mesh.lease.heartbeat`, per-scope enable/ttl overrides. |
| 7 | Chain storage growth | **Mirror `mesh-activity.jsonl` rotation** — size-capped segments; each new segment records `prev_segment_head` so verification walks the segment chain. Thresholds configurable (`mesh.lease.chain_max_bytes` default 10 MiB, `chain_keep` default 3). |
| 8 | `tasks` scope granularity | **Single `tasks` lease** — one authority gate for task admission; per-capability scopes documented as future extension. |
| 9 | Wire framing | **Hybrid** — request/response streams for Acquire/Release/ForwardWrite/ChainHead/ChainEntries; one gossip stream per peer for Renew/LeaseState. Field schemas in §7. |
| 10 | Demo timing | **`ttl=10s`, `heartbeat=3s`, `N=20s`** — declared in demo config, not hardcoded. |
| 11 | Signing canonicalization | **Struct fields only, no JSON maps** in signed payloads; sign canonical marshal, verify by re-marshal-and-compare. |

All open decisions are now resolved; §7 carries field-level schemas. What
remains is pure implementation per §13.

## 13. Build order (proposal)

1. `pkg/rhizome/lease` — record types, HKDF lease key, HLC, chain
   append/verify (pure logic, no network). **DONE** (`be301c55`) —
   `LeaseRecord`/`AcceptRecord`, `DeriveKey`, `Clock`, `Store` with
   rotation + `AddRemote` merge; 13 unit tests green.
2. `/rhizome/lease/1.0.0` protocol + lease directory replication.
   **DONE** (`a27efa2f`) — `pkg/rhizome/leasenet`: transport
   (request/response + gossip), Manager (acquire/renew/release,
   gossip directory, chain replication), `AcceptRecord`/`AddRemote`
   funnel; 7 two-host integration tests green.
3. Fencing gate in `pkg/tools/fs`, `pkg/web3/pending.go`, config writes.
   **DONE** (`82f11306`) — `mesh.lease.*` config (disabled by default),
   `pkg/rhizome/leasegate` process-wide gate, daemon `startLeaseAuthority`,
   gates on workspace/signing/config writes, campaign-on-heartbeat
   failover (~TTL+heartbeat takeover bound).
4. Task gating in `agenttask`/`mesh` dispatch. **DONE** (`e63f7e91`) —
   `tasks` scope admission check, `no_lease:` reject class routed
   through the existing failover path.
5. Surface forwarding (`ForwardWrite`) in gateway/CLI. **DONE**
   (`39efd53c`) — `leasenet/forward.go`, holder-side epoch+sender-signature
   verification, executor registry; fs_write/config_save forwarded.
   Signing forwarding landed later (`03ae928c`): the full `PendingEntry`
   rides the payload, the holder mirrors it into its queue
   (`ExecuteForwarded`, idempotent via `ErrPendingIDExists`) and executes
   with seed-derived keys.
6. `swarm.Epoch` → `CoordinatorEpoch` rename (wire tag unchanged).
   **DONE** (`1577bcf7`).
7. Demo script + recorded run. **DONE** (`1e5cbc6d`) —
   `scripts/demo-lease.sh`: two daemons, kill -9 holder, takeover ~9s
   ≤ N=20s, epoch advancement, post-restart convergence, contiguous
   chain seqs — all checks passing. Caught and fixed two real bugs:
   `NewTransport` self-attach and daemon `transport.Start` goroutine.

## 14. Write-surface audit & session-home (v1 gap closure)

Audit of every local write surface against the four v1 scopes
(`workspace`, `config`, `signing`, `tasks`). "Gated" = calls
`leasegate.Check` (or the `tasks` admission check) before mutating.

### Gated — fence-hard

| Surface | Scope | Forward executor |
|---|---|---|
| `hostFs`/`sandboxFs` writes (`pkg/tools/fs`) | `workspace` | live — path+bytes applied on holder |
| `config.SaveConfig` → `.security.yml` | `config` | live — config JSON applied on holder |
| `PendingStore.ExecuteApproved` (`pkg/web3`) | `signing` | live — full `PendingEntry` mirrored + executed (`03ae928c`) |
| Agent-task submit/dispatch (`pkg/rhizome/mesh`) | `tasks` | n/a — admission gate, `no_lease:` failover class |

### Deliberately ungated — derived or local-only

| Surface | Why ungated |
|---|---|
| `mesh-activity.jsonl` | Derived projection of already-fenced `mesh.*`/`swarm.*`/`web3.*` events — gating would double-commit forensic data |
| `mesh-audit.jsonl` | Append-only forensic trail; local evidence, not shared authoritative state |
| `pkg/session` chat JSONL | Per-device session state — see session-home below |
| `<home>/blobs` blob store | Content-addressed; integrity is the hash, availability is per-node cache |
| `PendingStore.Submit`/`Resolve` | Queue admission, not execution — the money-moving act (`ExecuteApproved`) is gated; approve/reject are local policy decisions |
| `keys.json`, `node.json`, seed vault | Local secrets under `RHIZOME_HOME` — never shared state; seed-derived keys make holder execution possible without replication |
| Swarm blackboard/offers/runs | Declared out of v1 (§2) — own coordinator epoch already |

### Session-home model (implemented — `pkg/sessionhome`)

Chat/session state is per-device today, which is why the `chat` scope was
dropped. The session-home model gives each agent session a **pinned home
peer** that owns the authoritative history: all writes happen at home,
replicas keep a local copy fed by signed, hash-chained events plus
blob-stored `SessionBundle` snapshots, and reads serve a fresh local
replica or fail with a retryable error when freshness cannot be
established.

As built:

- **Scope**: JSONL-backed `session.SessionStore` sessions only
  (`pkg/sessionhome/wrapper.go` decorates each agent's store; ACP/SubTurn
  ephemeral sessions are out of scope).
- **Records & log**: `HomeRecord{session, home_peer, epoch, seq,
  snapshot_hash}` plus a per-session append-only `SessionEvent` log —
  each event hash-chains (`sha256` over canonical JSON, `prev_hash`
  link) so replicas detect gaps/forks. Persisted under
  `<RHIZOME_HOME>/session-home/` (`homes/`, `events/`, `replicas/`).
- **Transport**: signed `/rhizome/session-home/1.0.0` requests
  (`OpLookup/OpWrite/OpEvents/OpSnapshot/OpInterest/OpDelete/
  OpMigBegin/OpMigCommit/OpHome/OpPush`) with nonce+timestamp replay
  checks, trust gating, and rate limits — same pattern as the skill
  protocol. `SessionBundle` payloads move over `/rhizome/blob/1.0.0`.
- **Replica push**: after each home-side write the home fans the new
  `SessionEvent` out to registered replicas (`OpPush`, best-effort and
  async). Receivers verify the event hash and apply only an event that
  extends their cursor by exactly one seq in the same epoch — gaps,
  foreign epochs, and missing cursors fall back to `EnsureFresh` pull.
- **Single writer, pinned migration**: writes route to `HomePeer`; no
  auto-failover. `Migrate` runs a 3-phase pinned migration
  (`mig_begin` snapshot handoff → `mig_commit` home-change event fans
  out to replicas).
- **Reads**: `GetHistoryContext`/`GetSummaryContext` on the wrapper run
  `EnsureFresh` (event tail since the replica cursor, snapshot-first
  when the cursor predates retention) and return `ErrRetryable` when the
  home is unreachable — turn-critical paths in `pkg/agent` surface that
  as a retryable turn failure instead of silently reading stale state.
- **Config**: `mesh.session_home.enabled` (default on when mesh is on),
  `max_snapshot_bytes`, `event_retention`, `fetch_timeout`,
  `write_timeout`; capability advert `allows.session_home`.
- **Surfaces**: `rhizome mesh session list|get|history|migrate|delete`
  (daemon endpoints `/network/session-home/*`), the web backend proxies
  session detail/delete through the daemon when enabled so reads
  hit a fresh replica and deletes reach the home peer, and the Network
  page's Session Home panel (`/api/network/session-home*`) shows
  home/epoch/seq/replicas/health with migrate + snapshot actions.

### Signing replication notes (as built)

- `ExecuteApproved` marshals the full `PendingEntry` as the gate payload;
  `GateFor` forwards it to the `signing` holder; the holder's executor
  (`daemon/lease_signing.go`) calls `PendingStore.ExecuteForwarded`, which
  mirrors the entry (Submit → Resolve approve under
  `resolved_by="lease-forward:<peer>"`) then executes via the shared
  `executeEntry` core.
- **Idempotency**: replayed forwards hit `ErrPendingIDExists` and return
  the recorded outcome — the double-broadcast guard on the money path.
  A crash between approve and complete resumes on replay (entry still
  `StatusApproved`).
- **Keys**: web3 wallets derive from the BIP39 seed (WS2,
  `pkg/web3/bip32.go`, BIP44 `m/44'/60'/0'/0/<i>`) — same-mnemonic devices
  hold identical keys, so no secret crosses the wire.
- **Honest limits**: the sender asserts `StatusApproved` — approval
  trust is the honest-peer model, not cryptographic delegation. A
  daemonless CLI `ExecuteApproved` bypasses the gate entirely (the gate
  is process-wide in the daemon); mesh-enabled signing should go through
  the daemon surfaces.
