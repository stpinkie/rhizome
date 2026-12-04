# Rhizome — ALIGNMENT.md

> **Status:** VERIFIED skeleton. Prepared 2026-11-25, verified against the
> repo on 2026-11-26 at `834c005d` (`main` == `archive/pre-alignment` ==
> `v0.17-pre-alignment`). Every classification below was checked against
> the actual tree, git history vs `upstream/main`, and the import graph.
> Bucket assignments are owner decisions; status markers are code facts.
>
> **Identity rule:** this document uses project name/handle only. No personal
> names, ever, anywhere in this repo's files or commits.

**Status marker legend (bucket A only):**
`[EXISTS]` shipped and verified in tree · `[PARTIAL]` exists but incomplete
vs the design · `[NOT BUILT]` no code yet.

## 0. The design sentence

**Rhizome is a private, per-user agent mesh: one human, their devices, their
state, their money — self-hosted, physically held, the antithesis of
cloud-hosted AI agents.**

Every task traces back to this sentence. If it doesn't, it's bucket B work
pretending to be core.

## 1. How to use this document

- Read this file **before** touching any prompt or task.
- Classify the task's subsystem against buckets A / B / C below.
- **Bucket B = refuse and redirect** to the parked branch. No exceptions
  without an owner decision made in prose.
- **Counterparty-class questions** ("is this for anyone?", "should we build
  X market feature?") are answered by the **owner in prose, before any agent
  work starts** — never by the track loop, never by a megaplan, never by
  "the PR looked fine."
- **Cut lines are declared before work begins**, not discovered after.

## 2. Bucket A — CORE (build here)

### A1. Mesh core

- libp2p mesh transport — NAT traversal + relay; **no public-internet
  exposure required** for any component. **[EXISTS]** —
  `pkg/rhizome/network`, `pkg/rhizome/p2putil`; NAT traversal (v0.5.0),
  relay, DHT; worker-node tier limits public roles.
- Signed identity: BIP39 master seed → HD derivation. **[PARTIAL]** —
  `pkg/rhizome/identity` does BIP39 → single SLIP-0010 path
  `m/44'/123456'/0'/<nodeIndex>'` + HKDF-derived network key. Funds keys
  are now mnemonic-derived: the BIP39 seed is stored AEAD-encrypted in a
  seed vault (`pkg/rhizome/identity/seed.go`, KeyProvider keyring/scrypt)
  and web3 wallets derive BIP44 `m/44'/60'/0'/0/<i>` secp256k1 keys from
  it (`pkg/web3/bip32.go`) — same-mnemonic devices share wallets with no
  secret replication. Domain-separated multi-path derivation is now
  **[EXISTS]** — `identity.DerivePurpose` derives purpose keys under
  `m/44'/coin'/purpose'/index'` (session/commit/channel), leaving the
  node path stable. The key that syncs state
  must never be the key that spends — funds keys derive from the seed,
  not the node/lease keys.
- State sync: git-style merge, blob dedup. **[EXISTS]** —
  `pkg/rhizome/sync` (go-git packfile transport, deterministic commits),
  `pkg/rhizome/merge` (diff3 three-way), `pkg/rhizome/blob` (offset-resume,
  dedup, `.partial-<hash>` staging). Signed manifests for *state*:
  **[EXISTS]** — agent manifests are signed (`pkg/rhizome/agentmanifest`)
  and workspace commits now carry node-signed manifests
  (`pkg/rhizome/sync/manifest.go`, PurposeCommit-derived key: commit +
  tree hashes, parents, timestamp).
- Signed **hash-chained log** — appended only by the current lease-holder.
  **[EXISTS]** — `pkg/rhizome/lease` `Store`: per-scope JSONL chains,
  prev-hash links, size-capped segment rotation, `AddRemote` merge,
  link verification at open. Appended via the A2 fence gate.
- Skill/module distribution, signed module catalogs. **[EXISTS]** — mesh
  skill share over `/rhizome/skill/1.0.0`, signed curated skill index
  (`pkg/sigverify`, Track 90), signed module catalog + remote index +
  `module verify` (`pkg/modules`).

### A2. Boot authority — *the milestone-critical piece — PROVEN*

All items **[EXISTS]** — design: [docs/design/lease-resume.md](docs/design/lease-resume.md);
build landed on `aligned` (§13 steps 1–7, commits `be301c55`..`1e5cbc6d`).
Demo: `scripts/demo-lease.sh` — two daemons, SIGKILL the holder, takeover
~9s ≤ N=20s, epoch advancement, stale-epoch fencing after restart,
contiguous chains. `mesh.lease.enabled` defaults **off**.

- **Lease:** TTL + heartbeat + automatic acquisition. Expiry is
  time-driven; handoff requires no cooperation from the old holder.
  **[EXISTS]** — `pkg/rhizome/leasenet` (`/rhizome/lease/1.0.0`,
  gossip directory, `renewAll` campaigns all unheld scopes each
  heartbeat → automatic failover).
- **Fencing epochs:** every state write and every signing request carries
  its epoch; stale-epoch writes are rejected on arrival. Self-fencing on
  partition: a holder that cannot renew stops signing on its own.
  **[EXISTS]** — `pkg/rhizome/leasegate` gates workspace/signing/config
  writes and `tasks` admission (`no_lease:` failover class);
  `ChainEntry{epoch, hlc, payload-hash}` commits each accepted write.
- **HLC timestamps at ingress:** answers "who spoke first" without
  synchronized wall clocks. **[EXISTS]** — `pkg/rhizome/lease` `Clock`,
  persisted, restart-safe.
- **Ingress routing:** all surfaces (phone, laptop, old phone) forward to
  the current lease-holder — one voice, arbitration unnecessary.
  **[PARTIAL]** — `ForwardWrite` implemented end-to-end for `fs_write`,
  `config_save`, and **signing** (full `PendingEntry` rides the payload;
  holder mirrors it into its queue — `ExecuteForwarded`, idempotent via
  `ErrPendingIDExists` — and executes with seed-derived keys; result
  returns over the wire). Stale-epoch rejects trigger a record refresh +
  single retry. Remaining gap: daemonless CLI surfaces bypass the
  process-wide gate (documented honest limit).
- **Per-datatype CAP policy:** money = fence hard (L1 nonce is the final
  arbiter); conversational state = choose availability, reconcile via
  hash-chain after partition heals. **[EXISTS]** — four scopes
  (`workspace`, `config`, `signing`, `tasks`) take full leases;
  `activity`/`chat` were dropped (activity is a derived projection of
  fenced events; chat sessions are per-device state replicated by the
  session-home model — `pkg/sessionhome`, lease-resume §14, merged via
  PR #114). Per-scope TTL/enable overrides under `mesh.lease.*`.
- Honest limits (unchanged): two-node honest-peer fencing, not BFT;
  bounded clock skew by assumption; `swarm`/`blackboard` state out of
  v1 scope. `swarm.Epoch` renamed `CoordinatorEpoch` to disambiguate.

### A3. Inference mesh (GPU serving)

- A GPU node serves a llama.cpp **API** across the mesh — no weight
  distribution, no firewall holes (libp2p transport only). **[EXISTS]** —
  `llama-cpp`/`llama-cpp-vulkan` catalog modules (ondemand, digest-pinned
  weights, `module start`); mesh-hop serving is test-covered
  (`TestMeshHopInferenceServing`: delegate → serving peer → stub
  llama.cpp endpoint → usage report back).
- Discovery via existing DHT + capability manifests. **[EXISTS]**.
  Auth via signed capability tokens. **[PARTIAL→groundwork]** —
  `InferenceToken` (pkg/rhizome/mesh/capability_token.go) mints/verifies
  short-lived per-inference grants (issuer/subject/model/expiry);
  module bridge tokens + mesh trust exist; tokens are not yet required
  on the serving path.
- **Metering, not billing** — usage counters for a trusted private fleet.
  **[EXISTS]** — `want_usage`/`usage` wire fields (Track 94). The paired
  economy that also meters is bucket B (parked) — do not conflate.

### A4. Optional Ethereum module — install on demand

- **Nimbus Light Proxy** light client. **[EXISTS]** — `nimbus-verified-proxy`
  (P2P light-client sync default), `helios`, `ethereum-rpc` catalog
  tenants. Core mesh builds/runs/tests with the module absent — the module
  is opt-in. Full archival node = config option.
- **Wallet: hot by design** — an agent that spends, not cold storage.
  **[PARTIAL]** — hot key store exists (`pkg/web3/keys.go`: OS keyring /
  scrypt-sealed `keys.json`, per-entry AEAD, pending-approval queue,
  allowlists + spend caps — v0.12.0 Tracks 77–79); funds keys derive
  from the seed vault (A1). Seed-at-rest is now **[EXISTS]** at the
  software tier — BIP39 seed AEAD-sealed via `KeyProvider`
  (`pkg/rhizome/identity/seed.go`). Two-tier design partially closed:
  **[NOT BUILT]** remains TEE/TPM enclave sealing (StrongBox / Secure
  Enclave / TPM 2.0) as the future hardening tier.
- **Transaction lifecycle:**
  1. compose + sign **locally** — transaction intent never gossiped.
     **[EXISTS]** for agent sends (`web3_send`/`web3_sign` → pending queue).
  2. verify inclusion via light client + confirmation threshold.
     **[PARTIAL]** — `waitConfirmed`/`confDepth` polling exists
     (`pkg/settlement/rpc.go`, `pkg/web3/watch.go`); state-trie proof
     verification landed (`pkg/web3/proof.go`, eth_getProof walk) but
     receipt/payload inclusion and send-time wiring remain.
  3. timeout → recompute gas, resubmit **same nonce** — thermostat, never
     RBF war. **[EXISTS]** — `PendingReconciler` re-broadcasts stored
     signed bytes (`raw_tx`) on a 2m/8-attempt thermostat
     (`pkg/web3/reconcile.go`); gas is fixed at signing, so resubmission
     is byte-identical same-nonce.
  4. reconcile pending txs against receipts. **[EXISTS]** — the
     reconciler sweeps every `StatusSent` entry each tick, stamping
     `confirmed_at`/`confirmed_block` from receipts and resubmitting
     dropped broadcasts.
- `web3_*` agent tools — all 18 inventoried and tagged **A4** (reads,
  contract call/send, ERC-20/721, ENS, watch, gated send/sign/approve,
  wallet/pending/status). `pkg/web3` library stays A4; bucket-B packages
  depend on it, never the reverse.
- **Signing only by the lease-holder** (epoch-checked). **[EXISTS]** —
  the `signing` scope gate routes `ExecuteApproved` through
  `leasegate.Check`; non-holders forward the full pending entry to the
  holder, which mirrors + executes it (`ExecuteForwarded`) and returns
  the outcome. Honest-peer note: the sender asserts `StatusApproved` —
  approval trust, not cryptographic delegation; daemonless CLI bypasses
  the gate (documented).

### A5. Mesh collaboration — *verified EXISTS, was unnamed until 2026-11-26*

- Swarm mode: offer/claim queue, coordinator election, DAG orchestration,
  `swarm run`, gossipsub option. **[EXISTS]** — `pkg/rhizome/swarm`
  (v0.7.0, deepened v0.15.0 Tracks 113–117).
- Shared blackboard. **[EXISTS]** — `pkg/rhizome/blackboard` (v0.9.0).
- Signed agent manifests (AIEOS artifact). **[EXISTS]** —
  `pkg/rhizome/agentmanifest` (v0.9.0 Track 58); claims/lifecycle/
  attestation depth planned v0.19.0 Tracks 159–169.
- Trust pairing, task protocols, peer adverts. **[EXISTS]** —
  `pkg/rhizome/{pair,agenttask,agentrpc,peeradverts}` over
  `/rhizome/{pair,agent-task,agent,skill}/1.0.0`.
- Stream mux. **[EXISTS]** — `pkg/rhizome/stream`.
- **Entanglement warning:** `econ` wire fields (`econ`/`charge`,
  `max_price`, `Claim.Quote`) are woven through `agenttask`, `agentrpc`,
  `swarm/queue.go`, and `mesh/{mesh,task,taskstore,fanout}.go` — see §3
  before touching any of it.

### A6. Agent runtime, surfaces & interop — *verified EXISTS, was unnamed until 2026-11-26*

- Self-evolution (`pkg/evolution`). **[EXISTS]** — **upstream-origin**
  (ships in PicoClaw; `git log upstream/main -- pkg/evolution` is non-empty).
  Rhizome extends it: v0.18.0 Tracks 148–154 shipped (verbs + daemon API,
  draft-review hardening, rollback, apply-policy, lifecycle, feedback);
  155–158 open. Owner classified **bucket A** 2026-11-26.
- ACP — server (`rhizome acp`) + client (`agents.list[].acp`) +
  `acp.remote` over `/rhizome/acp/1.0.0`. **[EXISTS]** — `pkg/acp`,
  **fork-built, not inherited** (no `pkg/acp` on `upstream/main`).
- Browser automation. **[EXISTS]** — `pkg/browser` + `pkg/browser/cdp`,
  **fork-built** (v0.7.1 Tracks 31–32).
- Companion module system. **[EXISTS]** — `pkg/modules` (catalog,
  checksum pins, signed catalog, supervision, bridge); lifecycle/
  `provides`/federation depth planned v0.20.0–v0.21.0.
- `rhizome mcp serve` — MCP-server exposure of allowlisted tools.
  **[EXISTS]** — fork-added surface on inherited `pkg/mcp`.

## 3. Bucket B — PARKED (cross-user economy; NOT deleted)

**Location:** `archive/pre-alignment` branch (history intact — not erased,
just not stood on). **Status: quarantined on `aligned`** — the INERT
strategy landed: B packages carry `//go:build economy`, mesh econ runtime
is stubbed under `!economy` (`MeshEconomyConfig.Enabled` forced false),
wire/persisted fields (`econ`, `charge`, `max_cost`, `econ_sig`) stay in
the schema always-empty, and `pkg/rhizome/econ` remains compiled as dead
code. Default build `go build -tags goolm,stdjson ./...` is green and
inert; `-tags economy` restores full function. `main` still has B live —
the quarantine reaches it at §8 step 5.

- Open agent work market: escrow Solidity contracts, Kleros adapter,
  settlement rail, paired credit ledgers, market DHT + signed curated
  index, reputation, TEE attestations, market web3 wallet, graduation
  megaplan tracks.
- **Why parked:** the mesh is **private to each user**. There is no second
  player; the counterparty was always the owner's own fleet. The economy
  answers a question this design doesn't ask.
- **Revisit condition:** only if the owner changes the design sentence, in
  prose, explicitly.
- Side effect: v0.16.0's graduation gate was blocked on a funded Sepolia
  deployer key — **parking the market makes that blocker moot.**

### B quarantine map (verified 2026-11-26)

**B cluster (self-contained, safe to delete/tag):**
`pkg/settlement`, `pkg/rhizome/econ`, `pkg/rhizome/econweb3`,
`pkg/marketindex`, `cmd/rhizome-market`, `cmd/rhizome/internal/market`,
`cmd/rhizome/internal/network/economy.go`, `pkg/gateway/networkecon.go`,
`web/backend/api/{market.go,network_economy.go}`.

**Shared dependency (do NOT quarantine):** `pkg/web3` + `pkg/tools/web3`
stay A4 — B packages import ~60 `web3.*` symbols including the shared
pending-approval queue (`pending.go`/`policy.go` serve both agent sends
and market settlement txs).

**Entanglement — the four surgical risk points, in order:**

1. **Wire/store schema:** `econ`/`charge`/`max_cost`/`max_price` fields on
   `/rhizome/agent-task`, `/rhizome/agent`, swarm offers, and persisted
   `taskstore` records (`Econ`, `Charge` fields). Fields are `omitempty`
   and manifest-negotiated (Track 139 pinned unnegotiated bytes
   identical), so removal is *probably* wire-safe — but taskstore record
   schema + `PeerScore.Outcomes` (`market_buy`/`market_sell` labels,
   Track 124) need explicit migration/drop decisions.
2. **`pkg/modules` embedded catalog:** full `rhizome-market` spec at
   `catalog.go:731–901` — must be excised or the build breaks.
3. **`pkg/config` schema:** `MeshEconomyConfig`/`EconAdvert`/
   `EconPriceSheet` types are referenced by `pair` bundles
   (`economy`+`econ_sig` fields), `peeradverts`, and `mesh` — config
   surgery, not just package deletion.
4. **Core-file weave:** `mesh/{mesh,task,taskstore,fanout}.go` call
   `econ.Negotiate`/`econTermsFor`/`econCharge`/`verifyCharge` on every
   agent call; `swarm/queue.go`, `agenttask`, `agentrpc` carry econ wire
   fields. Dedicated econ files (`mesh/econ*.go`) are cleanly removable;
   the woven call sites are the work.

## 4. Bucket C — HARNESS UTILITY (renamed from "INHERITED", 2026-11-26)

The harness Rhizome runs on, not what Rhizome is. **Rule: maintain for
security only. No new surface area.**

Verified contents (corrected — the old list misfiled fork-built ACP and
browser, and overstated/understated counts):

- **Channels:** 21 packages under `pkg/channels/` (incl. webhook variants,
  `pico`, `maixcam`, `mqtt`) — upstream.
- **Providers:** 45 catalog options in `pkg/providers` — upstream.
- **MCP** (`pkg/mcp` upstream; the `mcp serve` surface is fork-added —
  see A6), **skills** registries (`pkg/skills` upstream base + fork signed
  index), **seahorse** memory/context engine, **session/state/memory**
  stack — upstream.
- **Web UI** (`web/` upstream base, heavily extended by fork features —
  Market/Evolution panels are B/A surface riding on C chassis).
- **Android** = cross-compile targets in `Makefile` + Termux docs —
  **not an app**; no Android project exists in-repo.
- **Fork-added but harness-class:** `pkg/guard`, `pkg/redact`,
  `pkg/sigverify`, `pkg/workspace-plain` — security/signing plumbing;
  maintained for security, no new features.
- **Moved out:** `pkg/acp`, `pkg/browser`, `pkg/evolution` → bucket A
  (A6); `pkg/web3`, `pkg/tools/web3` → A4; market/econ/settlement/index →
  bucket B.
- Known cost: upstream dormant since 2026-08-19 (`upstream/main` tip
  `bbf6893c`) + a competing maintained fork → fork tax accepted, but no
  feature chasing.

## 5. Unclassified — owner decides, agent must not

- **Any subsystem not named in this document** → the agent flags it for
  classification rather than assuming it belongs somewhere.
- As of 2026-11-26 every fork-only `pkg/` directory is classified (A or
  B or C above); `pkg/evolution` was the last open item — resolved to A.

## 6. Process rules (learned the hard way — this repo's own history)

1. **Human-gate:** direction and counterparty questions are answered by the
   owner before any prompt exists. The track loop structurally cannot
   answer them — that is how the September drift happened.
2. **Cut lines + never-cut list** declared before each wave of work.
3. **Honest-limits section** required per subsystem: what it does NOT do.
4. **One milestone at a time.** The two-node lease/resume milestone is
   **PROVEN** (`scripts/demo-lease.sh`, commits `be301c55`..`1e5cbc6d`):
   SIGKILL → takeover ~9s ≤ N=20s, epoch fencing, contiguous chains —
   two processes on one host. Remaining stretch: the same demo across
   two machines over the open internet (NAT traversal path already
   exists; untested for lease traffic).
5. README describes bucket A only. No inherited marketing drift (upstream
   star counts, upstream feature lists).
6. Planning documents are human-questioned before, not reviewed after.

## 7. Current release state (verified 2026-11-26 @ `834c005d`)

- `v0.14.0` tagged 2026-10-01; `v0.15.0` + `v0.17.0` code-complete but
  untagged; `v0.16.0` half-done (Tracks 123–135 shipped; 132 Sepolia E2E +
  136 docs/release open — graduation gate now moot per §3).
- `archive/pre-alignment` branch + `v0.17-pre-alignment` tag exist at
  `834c005d` — §8 step 1 done ahead of schedule.
- `.todo.md`: tracks planned through 193 (v0.21.0) + v0.22.0 queue →
  reclassify every track per buckets; **delete bucket B tracks**; freeze
  bucket C except security.
- Build bar: `go build -tags goolm,stdjson ./...` clean + relevant test
  slice green.

## 8. VCS plan — no rewind

1. ~~`git branch archive/pre-alignment main && git tag v0.17-pre-alignment`~~
   — **DONE** (both exist at `834c005d`).
2. `git switch -c aligned` — the new line starts here. **DONE**.
3. ~~On `aligned`: quarantine bucket B~~ — **DONE** via the `economy`
   build tag (INERT strategy; entanglement points resolved by keeping
   wire schema + `pkg/rhizome/econ` compiled and gating runtime behind
   `!economy` stubs). Build + vet + affected tests green under both
   tag sets.
4. Trim `.todo.md` to bucket A — **DONE** (B sections collapsed to
   parked notes; Tracks 132/136 kept as parked open items). README
   rewritten bucket-A-only and `ROADMAP.md` reduced to the single
   two-node lease/resume milestone — **DONE** (`df37c235`).
5. Only after green: `git push origin aligned:main` — fast-forward, since
   `main` never moved. (Fork: 1 star, zero external consumers — repointing
   costs nobody anything.)
