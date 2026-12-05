# Agent Notes for Rhizome

This is a hard fork/rebrand of PicoClaw. Module path: `github.com/stpinkie/rhizome`.

- Remotes: `origin` = `github.com/stpinkie/rhizome` (canonical repo — all PRs,
  issues, releases live here); `upstream` = `github.com/sipeed/picoclaw` (the
  project this forked from — sync only, **never open PRs against it**). `gh`
  resolves the base repo to upstream when both remotes exist, so always pass
  `--repo stpinkie/rhizome` to `gh` commands (`gh pr create`, `gh pr view`,
  `gh issue`, …), or run `gh repo set-default stpinkie/rhizome` once per clone.

> **Bucket alignment:** see `ALIGNMENT.md` (verified 2026-11-26). Sections
> tagged **[A]**/**[A1]**–**[A6]** are core build surface; **[B]** is parked
> cross-user economy — document it, don't build on it; untagged sections are
> harness utility (inherited PicoClaw base — security maintenance only).

## Build & Test

- Always build/test with the tags used in `Makefile`:

```powershell
$env:CGO_ENABLED='0'
go build -tags goolm,stdjson ./...
# -p 1 runs packages sequentially, avoiding libp2p/mDNS port and scheduler
# contention that can make the full suite flaky on local Windows runners.
go test -p 1 -tags goolm,stdjson ./...
```

- Some packages (e.g. `maunium.net/go/mautrix/crypto/libolm`) require CGO unless the `goolm` build tag is set. The `stdjson` tag selects the standard `encoding/json` fallback.
- Bucket-B quarantine (ALIGNMENT.md §3): the cross-user economy (market, settlement, paired billing) compiles only under `-tags economy` and is inert by default — `MeshEconomyConfig.Enabled` is forced false, mesh econ runtime is stubbed, and wire fields (`econ`/`charge`/`max_cost`) stay in the schema always-empty. Verify both: `go build -tags goolm,stdjson ./...` and `go build -tags "goolm,stdjson,economy" ./...`.
- Lint with `make lint` (golangci-lint with the build tags + `scripts/lint-docs.sh`), or directly:

```powershell
golangci-lint run --build-tags goolm,stdjson ./...
```

Use golangci-lint v2.13.2 (the version pinned in `.github/workflows/pr.yml`); older releases do not know linters such as `exhaustruct_v5` referenced in `.golangci.yaml`.
- Windows-specific: `CGO_ENABLED=0` avoids MinGW linker issues when the user home path contains spaces.
- Cache / scratch locations: keep Go caches and temp off the system volume and on a large scratch drive — never `C:\`. The exact path is machine-local; export these before heavy gates (example: a `D:` scratch drive — adapt to what the machine offers):

```powershell
$env:GOCACHE='D:\DevScratch\rhizome-gocache'
$env:GOMODCACHE='D:\DevScratch\rhizome-gomodcache'
$env:TEMP='D:\DevScratch\tmp'
$env:TMP='D:\DevScratch\tmp'
```

  Ambient temp-root overrides (a user-level `TMPDIR`/`TEMP` pointing at a
  small or exotic volume) are a known flake source — the suite writes
  per-test fixtures under it; check `go env GOTMPDIR`/`$env:TEMP` when a
  test reports missing files under an unfamiliar root.
- golangci-lint install: `go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.13.2` with the resulting `GOBIN` on `PATH` (a scratch `GOBIN` works too — keep it stable across sessions so `make lint` finds it).

### Fresh machine checklist

Minimal toolchain to build/test/lint the repo on a new box:

- **Go** — any recent stable; `go.mod` (`go 1.26.6`) drives the toolchain
  via `GOTOOLCHAIN=auto`, so the pinned toolchain downloads on first use.
- **golangci-lint v2.13.2** — `go install` per above; `make lint` also runs
  `scripts/lint-docs.sh` (needs `bash`).
- **Node 22 + pnpm 10.33.0** — only for `web/` (`make -C web build-frontend`,
  `make -C web test`).
- **Docker** — only for `scripts/run-integration-tests.sh` and release
  smoke; unit/build gates never need it.
- **Android NDK r26c** — only for `make build-android-bundle`; not needed
  for day-to-day dev.
- Give the checkout a volume with headroom: the full suite plus caches
  write several GB of temp/artifacts. Keep caches + temp off the OS
  volume (see above) — the repo has no other machine coupling.
- The node identity, config, and ledgers live in `~/.rhizome`
  (`RHIZOME_HOME`) — outside the repo. Copy it to preserve identity, or
  onboard fresh on the new machine.

### Writing networked tests

Any test that calls `network.NewNode` must isolate itself — parallel test
binaries otherwise share the LAN and can cross-connect:

- Identity: `testutil.NewIdentity(t)` (fresh random Ed25519). Never reuse
  the shared `abandon…about` mnemonic for a networked node — two processes
  holding the same key authenticate as the same peer.
- Config: set `DisableMDNS: true` and `DisableNATPortMap: true` (mDNS
  cross-discovers foreign test nodes; NAT-PMP/UPnP/SSDP probe the LAN for
  the process lifetime and just burn CPU on loopback).
- Wire peers explicitly via `BootstrapPeers` — the tests' connectivity is
  intentional, not ambient.
- `TestMDNSDiscoversPeer` (`pkg/rhizome/network/host_test.go`) covers the
  real discovery path under a per-run `MDNSServiceName`.
- `scripts/flake-hunt.sh [RUNS]` (`.ps1` on Windows) repeats the networked
  packages under default `-p` parallelism and reports per-test pass rates;
  `pr.yml`'s `test-parallel` job is the same signal, non-blocking, per PR.
- `.github/workflows/integration.yml` runs `scripts/integration-mesh.sh` +
  `scripts/integration-swarm.sh` weekly (Mondays 08:00 UTC, after
  release-smoke) and on `workflow_dispatch`; advisory (`continue-on-error`),
  logs upload as artifacts on every run.
- **Flake promotion criteria** — a flake stops being advisory once it's
  recurring: the same test failing `test-parallel` on two or more PRs in a
  week, or the same integration script failing two consecutive weekly runs,
  converts to a tracked item in `.todo.md` (or a GitHub issue) that must be
  reproduced via `flake-hunt` and either fixed or explicitly quarantined
  before the next sprint closes. One-off failures stay advisory.

## Validation on resource-constrained Linux VMs

The full release gate (`go build ./...`, `go test ./...`, `golangci-lint ./...`,
`make build-all`) needs a runner with ≥ 10 GB free disk and ≥ 4 GB of memory
for `CGO_ENABLED=1` race builds.

For small Linux VMs with only ~4 GB of root-FS and ~2 GB of memory, use the
reduced validation path instead:

```bash
bash ./scripts/validate-small-vm.sh
```

This builds the `cmd/rhizome` binary, runs `go vet`/`go test` on
`pkg/evolution`, `pkg/rhizome`, `pkg/media`, and `pkg/tools/fs`, runs
`make lint-slim`, then builds the core cross-compile targets. It frees the Go
build cache and cross-compile binaries when it detects it is on the small
overlay, and reuses the cache when `GOCACHE`/`GOMODCACHE` are placed on a large
host mount. `GOTMPDIR` and `TMPDIR` are also redirected under `GOCACHE` so Go's
`$WORK` directories and test temp files stay off the overlay. It is a
pre-flight subset, not a replacement for the full release gate.

If the host provides a large mount (for example `/var/lib/docker/rhizome-cache/`),
use it for caches and build output:

```bash
export GOCACHE=/var/lib/docker/rhizome-cache/gocache
export GOMODCACHE=/var/lib/docker/rhizome-cache/gomodcache
export RHIZOME_BUILD_DIR=/var/lib/docker/rhizome-cache/build
export RHIZOME_BUILD_CLEAN=0
bash ./scripts/validate-small-vm.sh
```

This keeps the 4 GB overlay from filling and makes the cross-compile phase
much faster because the Go build cache is reused across targets.

## Cutting a Release

1. Push a `v*` tag — either `gh workflow run create-tag.yml -f tag=vX.Y.Z`
   or `git push origin vX.Y.Z`. Both paths run `release.yml`: a manual tag
   push fires it directly; `create-tag.yml` dispatches it explicitly because
   `GITHUB_TOKEN` pushes never trigger `push` events.
2. `release.yml` (GoReleaser, ~2–3 h) publishes the GitHub release with all
   platform assets, GHCR images (`ghcr.io/<owner>/rhizome:<tag>` + `:latest`
   and the `-launcher` variants), the Android universal zip, and deb/rpm
   packages. `vX.Y.Z-suffix` tags are marked pre-release automatically
   (`prerelease: auto` in `.goreleaser.yaml`); `workflow_dispatch` runs can
   still force draft/prerelease via inputs.
3. Verify: the release page has all archives, `docker pull
   ghcr.io/<owner>/rhizome:vX.Y.Z` works, and `rhizome version` inside an
   artifact reports the tag.

Registry & secrets posture:

- **GHCR is canonical** — works via `GITHUB_TOKEN` on every run.
- **Docker Hub** images are only pushed when `DOCKERHUB_USERNAME`/
  `DOCKERHUB_TOKEN` secrets exist; otherwise `docker.io` targets are
  stripped from the run (`release.yml` and `nightly.yml` share the pattern).
- **macOS** binaries ship unsigned until `MACOS_SIGN_*`/`MACOS_NOTARY_*`
  secrets exist (`notarize.macos` in `.goreleaser.yaml` is env-gated).
- **Tags `v0.4.2`–`v0.9.0` have no published artifacts** — no backfill, by
  decision; `v0.9.1` is the first tag released by the current pipeline.

Anti-rot:

- `pr.yml` runs `goreleaser check` on every PR.
- `release-smoke.yml` builds the full matrix weekly
  (`goreleaser build --snapshot --clean`, Mondays 06:00 UTC, no publish,
  no NDK).
- GoReleaser is pinned to `~> v2.18` in all three workflows — bump
  deliberately, after a green smoke run.
- `nightly.yml` is manual-only (cron commented); it runs without Docker Hub
  creds and publishes `nightly`/`nightly-launcher` GHCR images but no
  GitHub release.

## Rhizome P2P Commands — **[A5]** (carries parked-economy fields; see ALIGNMENT §3)

- `rhizome network onboard` — create a node identity from a BIP39 mnemonic (now supports `--generate` and `--encrypt {keyring|passphrase|none}`).
- `rhizome network status` — show the saved node identity (`--json` for machine-readable output).
  - `rhizome network status --peers` — start a temporary node and show connected peers with capabilities.
  - `rhizome network status --dht` — start a temporary node and show public DHT status.
- `rhizome mesh status` — shortcut for `rhizome network status --peers --dht`.
- `rhizome mesh peers` — shortcut for `rhizome network status --peers`.
- `rhizome network ping <multiaddr>` — start a temporary libp2p host and ping a peer.
- `rhizome network peers` — list trusted peers from config.
- `rhizome network saved-peers [--json]` — list all saved peers (trusted + bootstrap) merged by peer id.
- `rhizome network trust <peer-id>` / `rhizome network untrust <peer-id>` — manage the mesh trusted peers list.
- `rhizome network remove <peer-id>` — remove a peer from both `mesh.trusted_peers` and matching `mesh.bootstrap_peers`.
- `rhizome network delegate <peer-multiaddr> <agent-id> <task>` — synchronously delegate a task to a remote peer agent. `--max-cost <decimal>` binds the request's `econ.max_charge` (capped by `mesh.economy.max_cost_per_task`); an over-priced peer may `price_floor:`-reject and failover proceeds.
- `rhizome network spawn <peer-multiaddr> <agent-id> <task>` — asynchronously spawn a task on a remote peer agent. Accepts the same `--max-cost` cap as `delegate`.
- `rhizome network task submit|status|result|cancel|list <peer-multiaddr> …` — manage asynchronous remote tasks over `/rhizome/agent-task/1.0.0`. `task submit <peer-multiaddr> <agent-id> <task>` submits and returns the task id (`--max-cost`, `--attach`). The same commands are mirrored under `rhizome mesh task`.
- Remote-task usage reporting (v0.13.0): peers advertising `allows.usage_report` in their capability manifest get `want_usage` on delegate/spawn/task-submit and return a summed `usage` report (`llm_calls`, `prompt_tokens`, `completion_tokens`, `total_tokens`, `duration_ms`) on the response/result. Unnegotiated calls send and receive today's wire bytes exactly; external ACP agents report no usage. `delegate`, `route`, `scatter`, and `task result` print a `Usage:` line when present; usage also lands in `mesh-tasks.jsonl`, `mesh-audit.jsonl`, and `mesh peer <id>` recent-task detail.
- `rhizome network route <agent-id> <task>` / `rhizome mesh route` — pick the best connected, trusted peer for an agent id (capability + load aware, via `Mesh.PickPeerWith`) and dispatch the task. `--sync` delegates synchronously; `--wait <dur>` long-polls the result after submitting. `--require-model <m>` / `--require-skill <s>` (repeatable, any-of per class) restrict the pick — and failover candidates — to manifests advertising them; peers need `mesh.advertise_models` / `mesh.advertise_skills` (or `mesh.skill_share`) on for requirement-filtered routing to see them. `--max-cost <decimal>` drops candidates whose advertised `min_charge` exceeds the resolved cap before a request is sent.
- `--require-claim <k=v>` (repeatable, all-of exact-match; v0.19.0 Tracks 163-164) on `delegate`/`spawn`/`task submit`/`route`/`scatter` — filters `PickPeer` candidates (and failover candidates) by the target agent manifest's posture claims (`tools`/`sandbox`/`evolution`/`policy_digest`); explicit-peer commands verify the dialed peer up front. Inbound, `mesh.acl[].require_claims` admits a caller when any advertised manifest satisfies every pair, else rejects `claim_mismatch:` (audited).
- `rhizome mesh manifest list|show|verify|revoke` (v0.19.0 Track 162) — inspect/revoke signed agent identity manifests (`agent@peer` addressing; daemon endpoints `/network/manifests*`). Manifests carry claims + lifecycle (`revision`/`expires_at`/`supersedes`, `mesh.manifest_ttl` default 24h, revocation tombstones at `agents/<id>.revoked.json`); receivers drop expired/revoked/stale-revision manifests. Canonical spec: `docs/specs/agent-manifest.md`.
- `rhizome mesh attest endorse|list|show|verify` (v0.19.0 Tracks 165-166) — signed attestation receipts (`endorsement`/`review` over `sha256:` subjects) riding capability announces, trusted-peer ingest only, bounded trail `agents/attestations/` (`mesh.attest_max` 512). Consumers: endorsements seed peer scores (`source:attested`, capped, half-life decayed); `evolution draft accept --attest` mints a `review` receipt linked as `review_attestation_id` in `.evolution-origin.json`. `mesh.require_inference_token` gates inbound remote calls on `InferenceToken` grants (`Mesh.MintCallToken`).
- `rhizome network audit` / `rhizome mesh audit` — print the tail of the local mesh audit trail (`~/.rhizome/mesh-audit.jsonl`); `--tail N`, `--json`.
- `rhizome mesh activity [--tail N] [--kind <kind|prefix.*>] [--peer <id>] [--swarm <id>] [--since <dur|rfc3339>] [--json]` — recent `mesh.*`/`swarm.*` runtime events (daemon required; proxies `GET /network/activity`). The feed persists to `mesh-activity.jsonl` (rotated like the audit trail) when `mesh.activity_log` is on (default), so `--since` reads back across restarts. `rhizome mesh peer <id>` — live detail for a connected peer: connections (transport/direction/streams), score + evidence decay + per-op counters (`ops` on the JSON view) + market/econ outcomes (`outcomes` — op/outcome/session_id/value_hash refs; no raw amounts) + the economy split (`econ` — charges issued/received, settled/disputed counts, per-unit balances, `over_threshold`/`overdue` flags), capabilities, manifest fingerprints, recent tasks (daemon required). Peer scores halve per idle `mesh.score_half_life` (default `168h`, `0` disables). Market outcomes reach the store via the module bridge's non-splice `peer_score` action (v0.16.0 Track 124): modules declaring `bridge_actions: ["peer_score"]` in their `ModuleSpec` report `{peer, op, outcome, ref, value_hash}` on one bounded JSON request/response line; the daemon validates (`market_buy`/`market_sell` ops, known outcome labels, bounded refs) and writes `PeerScore.Outcomes` + `OpStats` counters — raw payment amounts never persist (`value_hash` is a sha256 commitment over `amount|token|task_hash`). `bridge_actions`-only modules mint bridge tokens and receive env injection just like `protocols`-declaring modules.
- `rhizome mesh trace <task-id>` / `rhizome swarm trace <offer-id|run-id>` — correlate an id across the task store, swarm offers/runs, the activity feed, and `mesh-audit.jsonl` (daemon required; `GET /network/trace?task=|offer=|run=|id=`).
 - `rhizome mesh skill list <peer-id>` / `rhizome mesh skill pull <peer-id> <name>` / `rhizome mesh skill push <peer-id> <name>` - mesh skill distribution over `/rhizome/skill/1.0.0`: peers advertise skills from the `mesh.skill_share` allowlist (default deny-all); `pull` fetches a zip bundle over the blob protocol, guard-scans it (`pkg/guard`), and installs to `~/.rhizome/skills/<name>` with `.skill-origin.json` `origin_kind: "mesh"` + `mesh:<peer-id>` provenance (web UI shows a violet Mesh badge). `push` is a consentful trigger — a signed `offer` op asks the peer to run the normal pull path on its side (the same allowlist/trust/guard checks apply; offering a skill not in the local allowlist fails fast). Daemon endpoints `GET /network/skills?peer=<id>`, `POST /network/skills/pull`, and `POST /network/skills/push`; `mesh.skill.pull/push` events + audit.
- `rhizome mesh blobs [--json]` — daemonless listing of the local blob store (`<RHIZOME_HOME>/blobs`): hash, name, size, owner, stored/expires times, and `.partial-<hash>` entries staged by resumable transfers. Blob get/put resume across dropped streams: the receiver stages to `.partial-<hash>`, the next attempt requests only the tail via a signed `offset` on the put/get handshake, and a peer that already holds the hash skips streaming entirely (`Offset == Size` on the put handshake). Pre-resume peers answer `offset=0`, which restarts the transfer cleanly.
 - `rhizome mesh session list|show|events|delete|migrate|snapshot` — session-home surface (`pkg/sessionhome`, design §14 of `docs/design/lease-resume.md`): each JSONL-backed agent session has a pinned home peer owning authoritative history; writes route to home over signed `/rhizome/session-home/1.0.0` events (hash-chained `SessionEvent` log under `<RHIZOME_HOME>/session-home/`), replicas catch up via event tails or `SessionBundle` snapshots over the blob protocol, and reads serve a fresh replica or fail retryably. `list` shows home/epoch/seq per session; `show <agent> <key>` shows the home record + replica cursor; `events <agent> <key> [--since] [--limit]` dumps the event tail; `migrate <agent> <key> <peer>` runs the pinned 3-phase home migration; `delete`/`snapshot` remove or re-snapshot at home. Most endpoints also accept `key` alone (agent resolved across records). Daemon endpoints `/network/session-home/*`; the web backend proxies session detail/delete through them when `mesh.session_home.enabled`.
- `rhizome network pair --create [--ttl 15m]` / `--accept <bundle>` - trust pairing over `/rhizome/pair/1.0.0`: mints a single-use, signed bundle (peer id + addrs + code + expiry) to share out of band; accepting verifies signatures, connects, and both sides persist `mesh.trusted_peers` + `mesh.bootstrap_peers`. When the inviter runs `mesh.economy`, the bundle echoes the advertised terms (`economy` + separate `econ_sig` over a digest-bound invite payload — pre-economy joiners still verify `sig`) and `--accept` prints the counterparty's price sheet/payout with a billing opt-in hint (print-only, no config write). Daemon endpoints `POST /network/pair` and `POST /network/pair/accept`; launcher proxies `/api/network/pair*`; Network page has a Pair panel. `mesh.pair.*` events; codes persist at `<RHIZOME_HOME>/pair-codes.json`.
- `rhizome network scatter <agent-id> <task>` / `rhizome mesh scatter` — fan a task out to up to `--n` capable trusted peers and aggregate results (`--strategy first|quorum|all`, `--k`, `--wait`). `--require-model`/`--require-skill`/`--max-cost` restrict branch peers the same way as `route`.
- `rhizome swarm join|leave <id>` — persist a swarm membership in `swarm.memberships` (effective on next daemon start).
- `rhizome swarm list|status|members <id>` — inspect configured memberships and the saved roster (`~/.rhizome/swarms.json`); `status` adds live coordinator/epoch/`last_state_write` when the daemon answers. `rhizome swarm doctor <id>` queries every known member and diffs rosters (daemon required).
- `rhizome swarm offer <swarm> <agent-id> <task>` / `rhizome swarm offers <swarm>` — publish/track/cancel work-queue offers on the running daemon (`--cancel <offer-id>`, `--require-agent/--require-model/--require-skill` for capability-aware claims, `--max-price <decimal>` to skip claims quoting above the cap).
- `rhizome swarm run <swarm> <goal>` — decompose a goal into dependency-aware subtasks (DAG waves, `depends_on`), dispatch them over the work queue with retries, aggregate results, and persist run records to `<RHIZOME_HOME>/swarm-runs.jsonl` (bounded). `rhizome swarm runs <swarm>` / `rhizome swarm run-status <swarm> <run-id>` inspect recorded runs; `rhizome swarm run-cancel <swarm> <run-id>` cancels a run's pending/in-flight offers; `rhizome swarm run-retry <swarm> <run-id>` re-offers failed/expired/dead_letter/timeout subtasks whose dependencies resolved done (new run record linked by `retry_of`). Runs still marked `running` at daemon start are swept to `interrupted` (`swarm.run.interrupted` event), and non-terminal published offers persist to `<RHIZOME_HOME>/swarm-offers.jsonl` and re-drive with `attempt++` (TTL-elapsed land `expired`); `swarm.run.subtask` events stream per-subtask lifecycle (daemon required).
- `rhizome swarm context <swarm>` — read a swarm's shared context: the coordinator-curated `context.md` plus recent member notes (`--since <rfc3339>` filters notes, `--set <file>` replaces the curated document — coordinator only). `rhizome swarm note <swarm> <content>` posts a note to the local member's shard and broadcasts it (`--kind`, `--key`, `--ttl`). Daemon required.
- `rhizome sync status|log|commit|pull|push` — manage the workspace git repo. `sync status` shows HEAD, branch, workspace state, conflicts, last error, and per-peer heads (`--json` for machine-readable).
- `rhizome evolution status|run|drafts|draft|records|skills` (v0.18.0, Track 149) — operator surface for agent self-evolution. `status` shows mode/trigger/per-workspace counts + last cold-path activity (`--json`); `run [--workspace|--agent|--all] [--dry-run]` triggers the cold path (`--dry-run` previews counts, no writes); `drafts [--state]` + `draft show <id> [--diff]`; `draft accept <id> [--force]` (full applier path; quarantined needs `--force`) / `draft reject <id> [reason]` (terminal `rejected` status blocks re-drafting); `records [--kind task|pattern|feedback] [--limit]`; `skills` lists `SkillProfile`s. `rollback <skill> [--to <version>] [--dry-run]` (v0.18.0, Track 151) restores the newest pre-apply backup or a named version snapshot — re-validated through `validateAppliedSkillBody`, current skill snapshotted first so rollback is undoable, `SkillVersionEntry{Rollback:true}` appended; `skills history <name>` shows the version/rollback ledger; `skills archive|restore <name>` (Track 153); `prune [--dry-run]` (Track 153); `feedback --signal good|bad` (Track 154); `activity [--tail N] [--kind <op-prefix>] [--json]` reads the persisted `evolution-audit.jsonl` trail daemonless (Track 155 — every lifecycle transition also emits an `evolution.*` runtime event); `share <name> [--allow-suspicious]` guard re-scans an evolved skill and adds it to `mesh.skill_share` — the `.evolution-origin.json` marker rides inside the bundle so pulled skills keep provenance (`evolution_draft_id` on pull, `origin_kind:"evolution"` in the web skills API, `evolved_skills` count+digest in agent manifests) (Track 156). `evolution.backup_keep` (default 5) bounds timestamped + per-version snapshots per skill, pruned-target errors carry an archived-path hint. Reads are daemonless off `evolution.state_dir`; `run`/`accept`/`reject`/`rollback`/`archive`/`restore`/`prune`/`feedback` require the daemon (`GET /evolution/{status,drafts,records,skills,activity}`, `POST /evolution/{run,prune,feedback,drafts/<id>/accept,drafts/<id>/reject,skills/<name>/rollback,skills/<name>/archive,skills/<name>/restore}`; launcher proxies `/api/evolution/*`; the Skills page carries an evolution review panel).
- `rhizome daemon` — start a long-running P2P node, workspace syncer, agent gateway, and (when enabled) the decentralised mesh.
  - `--no-dht` disables public DHT discovery.
  - `--no-gateway` starts the P2P node and syncer without the HTTP gateway.
  - `--sync-commit-interval` and `--sync-announce-interval` tune auto-sync.

## Companion Modules — **[A6]** (`rhizome-market` tenant is **[B parked]**; `llama-cpp` is **[A3]**)

`pkg/modules` is the sidecar module system (v0.10.0): catalog-driven binaries
installed under `<RHIZOME_HOME>/modules/<id>/<version>/`, verified against a
catalog-pinned sha256/sha512 digest at install time, and supervised by the
daemon. Modules extend Rhizome without
growing the base binary. Kinds: `daemon` (supervised, restart-on-exit with
backoff), `ondemand` (`module start` launches once — exit is final, no
restart supervision), `config` (endpoint descriptor,
no process). `nimbus-verified-proxy` (status-im/nimbus-eth1 verified
Ethereum RPC) is the first daemon-kind entry — fields `execution_api_url`,
`trusted_block_root` (required; URLs are secrets), `p2p` (default true:
light-client sync over the beacon P2P network), `beacon_api_url` (optional
REST supplement; required when `p2p=false`), `network`, `listen_url`,
`p2p_tcp_port`/`p2p_udp_port`/`p2p_max_peers`. `ethereum-rpc` is the first
config-kind entry. Track 71 (v0.11.0) added `helios` (a16z/helios Ethereum
light client — linux/darwin, env-var config behind the `ethereum`
subcommand) and `ipfs-kubo` (IPFS node — all platforms; `.zip` extraction,
`ipfs init` behind `init_marker`, `ipfs config Addresses.*` per launch via
`setup_args`, `IPFS_PATH`/`repo_dir` under the module dir via the
`{module_dir}` placeholder; catalog schema v2). Track 109 (v0.14.0) added
`llama-cpp` + `llama-cpp-vulkan` (ondemand `llama-server` — schema v5:
`binary_path(s)` layout-preserving extraction, arch aliases, digest-pinned
`fetch` for GGUF weights outside the version dir, `Split` args). `rhizome-market`
(first-party market module, `cmd/rhizome-market`; `kind:daemon`,
`protocols:["/rhizome/acp/1.0.0"]`, github-release on this repo — the
entry's `releases:[]` is intentionally uninstallable until the first
digest pin) self-reads `modules.rhizome-market.fields`/`.secrets` (no
Arg/Env mappings — secrets never enter argv/env), serves the loopback API
(`api.addr` + `bridge-token` bearer) that `rhizome market` dials, accepts
bridged ACP streams (`bridge.addr` + token-verified hello), and writes
`advert.json` (merged into the signed manifest when `serve_enabled`,
omitted on invalid serving config, removed on shutdown) +
`market-audit.jsonl`. Track 102 added the sell-side: bridged peers open
escrowed sessions via `_rhizome.session_open` (`{session_id, task_hash,
offer_id, buyer, terms}` — session_id is the escrow clone), gated by
`SettlementRail.VerifyLock` (balance/liveness/`details`==task_hash)
before any spawn; `session/new` then runs the offer's `agent_binding` via
`acp.SpawnBound` (deny-all handler, scratch cwd, forced no-egress —
`sandbox`|`container` only; `exec` can't enforce it and is refused),
single-prompt forwards, and mints an Ed25519-signed `_rhizome.receipt`
persisted under `receipts/`. Tracks 103–104 made the buy-side real:
`/v1/find`/`buy`/`dispute`/`refund`/`release` over async `purchases/<id>.json`
records, `settlement_signer=approval|direct|wallet`, chain pinning +
`escrow_allow_mainnet`, and an `eth_getLogs` escrow watcher per purchase.
`acp.server.remote` and market serving are mutually exclusive — the bridge
claims `/rhizome/acp/1.0.0` once. Track 110 added optional `serve_https_listen`
TLS/wss transport:
`wss://` upgrades at `/rhizome/acp` carry raw ACP ndjson through the same
gate (peer label `https:<ip>`); the advert's `endpoints` +
`tls_fingerprint` let mesh-less buyers dial directly with TOFU pinning.
Track 128 added session-drawdown settlement: `escrow_settlement=drawdown`
(rhizome rail or fixture only — Smart Invoice has no amount-based release)
funds one budgeted session (`session_budget`, decimal) that repeated buys
draw down via `release(sessionId, amount)`; `draw_interval` (seconds, 0 =
unpaced) spaces on-chain draws. The buyer-side `drawdowns/<sid>.json`
ledger reserves headroom at acquire, stamps tx on release, rolls back on
failure, and sweeps expired sessions (drawdown `withdraw` fires at the
deadline — the contract disables seller `claim` on budget sessions).
Wire additions: `terms.drawdown` + `task_nonce` (the buyer's purchase id —
seller session keys are `escrow#nonce` composites so one escrow serves
many tasks; receipts still bind the bare escrow id).
Track 130 added portable signed reputation: `market attest issue`
mints a buyer-signed completion claim (`{provider_peer_id, session_id,
outcome, terms_hash, task_hash, issued_at, buyer_peer_id, signature}`,
Ed25519 over signature-stripped canonical JSON — strictly opt-in, never
automatic), `attest verify` runs sig→peer→terms chain (honest partial:
`terms_match` absent with no local record), and `attest register`
stores a received claim (sig-verified first, deduped on
`(session,buyer)`, newest-64 bound in `attestations.json`); the newest
32 ride `advert.json.attestations` (trimmed further at the advert byte
bound) → the curator's `attestations[]` index slot. Issuance also lands
on the seller's peer record via `peer_score` as neutral `attested` —
additive evidence that moves no counters (doc: `docs/guides/market.md`
→ *Portable attestations*). Track 131 added the TEE posture claim:
emit-when-set `attestation {kind, report_url?, evidence_hash?}` on
`advert.json` — `kind` from the `/dev/tdx_guest`/`sev-guest`/`tee0`
probe or `tee_kind` override (`none` suppresses; `tee_report_url` /
`tee_evidence_hash` carry the pointers); self-attested, buyers weight
it. Buys snapshot it onto `purchase.tee_attestation` so `market
session` shows what was claimed. Design + verification roadmap:
`docs/design/tee-attestation.md` — no attested execution. Track 134
hardened the sell side: `activate` refuses any runtime that can't
enforce no-egress (paid serving is `sandbox`|`container` only —
`acp.SpawnBound` likewise fails closed on `NoEgress`+`exec` instead of
silently dropping the flag; the `isolationStartWith` seam proves
`NetMode:none` reaches the launcher). Every gate refusal lands a
`market.gate.reject` audit event (`code`/`peer`/`session_id`), and
`market.gate.open`/`session.active`/`session.end` carry `session_id` +
`escrow_id` + `terms_hash` (the evidence bundle's keccak commitment);
`session.active` snapshots serve-time `tee_kind`. Serving adverts
declare the enforced posture in `serving {no_egress, max_sessions,
per_peer_cap, open_rate_per_minute}` beside `attestation`. Track 135
surfaced the market in the web UI: the module's `GET /v1/sessions`
returns buy-side `sessions` + live `sell_sessions` + `disputes` +
`spend` in one body, and the launcher proxies it at
`GET /api/market/sessions` (loopback-only `api.addr` — a non-loopback
addr is refused before the bearer is sent; `{installed:false}` + empty
arrays when the module is absent, 503 when down). The Network page's
Market panel renders all four; peer detail shows market outcomes off
`PeerScoreView.outcomes` (`market_buy`/`market_sell`, `value_hash`
commitments — never raw amounts).

v0.20.0 (Module Ecosystem, Tracks 170–181) added lifecycle + agent surfaces:
`module update`/`rollback` with keep-2 retention (`installed_versions`/
`latest_version`/`update_available` on Info; managed methods only —
`github-release`/`npm`), `install.method "npm"` (`npm pack` → pinned
`dist.integrity` sha512 → extract under `<id>/<version>/`; needs node),
and catalog schema **v6** `provides` declarations
(`openai_compatible`/`openai_audio`/`acp_agent`/`mcp_server` — consumers
resolve by type, never module id; unknown types ignored). `api_base:
"module://<id>"` resolves through `providers.ResolveProvideAPIBase` —
disabled/stopped module is an error naming it, `module_autostart`
(default off) opts into starting ondemand modules; `acp_agent`/
`mcp_server` provides materialize daemon-owned generated `agents.list[]`/
`tools.mcp` entries (fail closed on same-id conflict; `env_secrets`
resolve via `acp.SetEnvSecretResolver`). Tenants: `whisper-cpp`
(`provides openai_audio`, digest-pinned `fetch` weights), `gemini-cli`
(npm-packed `acp_agent`), `mcp-filesystem` (npm-packed `mcp_server`),
llama.cpp entries declare `provides openai_compatible`. Federation:
`module_index.indexes[] {name,url,pubkey}` (singular `url` back-compat;
inline pubkey required for non-first-party; merge embedded > indexes
first-wins; per-index verified caches; `module index list|refresh`;
daemon `GET /modules/indexes` + `POST /modules/indexes
{"action":"refresh","index":"name"}` under the reserved `indexes` id).
Market side (economy tag): `market_indexes[]` JSON field
`{name,url,pubkey}` pluralizes `market_index_*` — per-endpoint signed
fetch/merge/dedup by provider peer id, `unvetted` on non-first-party
rows. Spec: `docs/specs/module-catalog.md`; author guide:
`docs/guides/module-authors.md`; smoke CI: `module-smoke.yml`
(advisory, weekly).

- `rhizome module list` — catalog modules with kind/status/enabled (`--json`).
- `rhizome module status <id>` — detail: version, pid, restarts, missing fields, health.
- `rhizome module install <id> [--version v]` — download, sha256-verify, extract.
- `rhizome module uninstall <id>` — remove the module directory.
- `rhizome module update [<id>|--all] [--check] [--version v]` — newest catalog pin → install → flip `current` → restart-if-running (managed methods; daemonless for stopped modules).
- `rhizome module rollback <id>` — flip `current` to the previous retained version.
- `rhizome module index list|refresh [name]` — federated catalog indexes + verified-cache state/refresh.
- `rhizome module enable|disable <id>` — set `modules.<id>.enabled` (daemon-kind modules autostart with the daemon).
- `rhizome module start|stop|restart <id>` — lifecycle via the running daemon (daemon required).
- `rhizome module logs <id> [--tail N]` — bounded stdout/stderr logs under the module dir.
- `rhizome module set <id> key=value…` — write `modules.<id>.fields`; `--secret` writes `.secrets` (`.security.yml`, never config.json).
- `rhizome module validate` — check the `modules` config section against the catalog.
- `rhizome module verify <id>` — re-hash the installed binary against its install-time sha256 record (drift detection; daemonless).
- `rhizome module catalog [--out f] [--sign-with-env VAR]` — emit the embedded catalog as canonical `catalog.json` (+ `.sig`); `rhizome module catalog-keygen` (hidden) generates a signing keypair.
- `rhizome market find|buy|sessions|session|receipt|dispute|attest|escalate|evidence|refund|release` (v0.14.0, Track 99 stubs; real since 102/103; Track 104 wallet signing) — thin verbs over the `rhizome-market` module's loopback API (`<module_dir>/api.addr` + `bridge-token` bearer); absent → "rhizome-market module not installed". `buy` is asynchronous — returns a `purchases/<id>.json` record; `buy --confirm <review_id>` replays a pending review; `session`/`receipt` take a purchase id or escrow session id. Settlement signing modes: `approval` (default, queues into `web3-pending.json`), `direct` (unlocked endpoints), `wallet` (local key-signing, autonomous — needs `buyer_address` in the web3 wallet store). Serving modules advertise via `<module_dir>/advert.json` (≤16 KiB JSON, gated on `serve_enabled`), merged into the signed capability manifest as `module_adverts` + `allows.market_serve`; the daemon also journals every peer's adverts to `<RHIZOME_HOME>/peer-adverts.json` for direct-peer `find`. When `modules.rhizome-market.fields.market_index_url` is set (HTTPS; `market_index_pubkey` pins a non-release curator key), `find` resolves the signed curated index first — `index.json` + `index.json.sig` over the `pkg/marketindex` schema (envelope `{v, updated_at, signer?, seq?, expires_at?}`, entries `{peer_id, multiaddr|addrs[], advert, attestations[]}`; 1 MiB/500-entry bounds). `seq` regressions refuse + stale-serve (`market.index.seq_regressed`), `expires_at` past serves stale-marked, `signer` must equal the verifying key; publish tooling is `go run ./scripts/marketindex {validate|bump|sign}` (the `stpinkie/rhizome-market-index` CI recipe lives in `docs/operations/market-index-signing.md`). `market_dht` (default off; needs the host's `dht.enabled`) opts into the unvetted DHT rendezvous tier (v0.16.0 Track 126): the module announces/queries `rhizome-market-v1` through the bridge's `dht_provide`/`dht_find` actions (`ns` prefix-locked to `rhizome-market-*`, ≤64 chars, 15 s bound), the daemon maps ns→sha256 raw CID via `Discovery.ProvideNS`/`FindProvidersNS`, sellers re-provide on the advert tick at 10 min cadence, and `find` merges index → DHT → journal deduped by peer id — every DHT-sourced row carries `source:"dht"` + `unvetted:true` (journaled offer detail fills in when held; a DHT-only peer emits a reachability row on empty queries). DHT failures audit-log `market.dht.*` and degrade to lower tiers, never fail the find.

Daemon endpoints (bearer auth): `GET /modules`, `GET /modules/<id>`,
`GET /modules/<id>/logs?tail=N`, `POST /modules/<id>` `{action,
version}` (actions include `verify`, `update`, `rollback`),
`PUT /modules/<id>/fields`, `PUT /modules/<id>/secrets`,
`GET /modules/indexes`, `POST /modules/indexes` `{action:"refresh",
index}` (reserved `indexes` id — catalog federation, not a module).
Launcher mirrors them under `/api/modules*` with a local fallback for
reads/config/install/verify when no daemon runs. Events: `module.installed`,
`module.uninstalled`, `module.started`, `module.stopped`, `module.crashed`,
`module.enabled`, `module.disabled`, `module.verify.*`, `module.catalog.*`.
`module-state.json` persists pid/restarts/last-exit so status works
daemonless. Security: HTTPS-only downloads, mandatory per-platform digest
(sha256 or sha512 — nimbus publishes sha512), no user-supplied URLs, module
dirs `0700`.

Release signatures (v0.13.0, Track 95 — catalog schema v3): a release may
declare `signature {kind, url, key}` — `minisign`, `cosign-blob`, or `gpg`.
`installRelease` still enforces the pinned digest as the floor; a declared
signature is then fetched over HTTPS and verified against the downloaded
archive with the catalog-pinned key (inline in the catalog — a remotely
fetched key would inherit only TLS trust). Missing signature is fine;
declared-but-unverifiable is fatal before extraction. Surveyed tenants
(nimbus v0.4.1, helios 0.11.1, kubo v0.43.1) publish no sigs today, so the
mechanism is pinned by signed fixtures in `track95_test.go`; the schema
emits `catalog_version` 3 only when a signature is actually declared.
`docs/design/llama-cpp-module.md` records the (unscheduled) llama.cpp
module design: layout-preserving extraction, digest-pinned model weights,
ondemand shape, GPU field sketch.

Module wire protocols (v0.14.0, Track 98 — catalog schema v4): a spec may
declare `protocols` — libp2p protocol ids the daemon bridges to the module
process. `pkg/modules/bridge.go` runs a dedicated loopback listener (not
the gateway mux, so it works under `--no-gateway`): outbound module dials
send one JSON hello line `{token, action:"dial", peer, protocol}` then raw
bytes splice onto a fresh peer stream; inbound peer streams on a claimed
protocol are gated on `mesh.trusted_peers` (untrusted reset pre-handshake),
then the daemon dials the module's own listener published at
`<module_dir>/bridge.addr`, sends `{token, action:"accept", peer,
protocol}`, and splices. Per-module bearer tokens live at
`<module_dir>/bridge-token` (0600, minted at install, rotated on
reinstall); the supervisor injects `RHIZOME_BRIDGE_ADDR`,
`RHIZOME_BRIDGE_TOKEN`, and `RHIZOME_MODULE_DIR` into protocol-declaring
modules only. Validation refuses malformed ids, dupes, static collisions
with core protocols, mux-registered collisions (skipped at bridge start),
and cross-module claims of the same protocol while both are enabled.
`/rhizome/acp/1.0.0` is intentionally not statically refused — the bridge
resolves it dynamically so a module can declare it when core is not
serving. Catalog emits `catalog_version` 4 only when a module actually
declares protocols.

Remote index (v0.11.0, Track 70): `module_index = {enabled, url}` is a
sibling of `modules` (a key inside `modules` would decode as a module id).
When enabled, `<url>/catalog.json` + `.sig` (Ed25519 over the served bytes,
verified against the baked-in `sigverify.ReleasePubKeyB64`) merge into the
catalog — embedded entries win id collisions; unsigned/bad-sig content is
refused outright; verified catalogs cache under
`<RHIZOME_HOME>/catalog-cache/` (1 h TTL, stale-serve on fetch failure
only). Releases sign via the `MODULE_CATALOG_SIGNING_KEY` secret; see
`docs/operations/module-catalog-signing.md`.

## Curated Skills Index (v0.13.0, Track 90) — **[A1]**

The first-party `rhizome` skills registry (`pkg/skills/rhizome_registry.go`,
enabled by default) serves a signed curated index: `<base_url>/index.json`
+ `index.json.sig`, verified with the same Ed25519 release key as the
module catalog (`pkg/sigverify`, private half in
`MODULE_CATALOG_SIGNING_KEY`). Unsigned/bad-sig/malformed indexes are
refused outright — signature/schema failures never fall back; fetch
failures may serve the last verified cache under
`<RHIZOME_HOME>/skills-index-cache/` (1 h TTL). Default `base_url` is the
repo's `releases/latest/download` — `release.yml` emits and signs
`index.json{,.sig}` from the embedded `pkg/skills/curated_index.json`
via `rhizome skills index --out … --sign-with-env …` (daemonless, skips
config load). Entries `{slug, display_name, summary, version,
source.github, sha256?}` install through the existing GitHub installer
(`owner/repo[@ref][/path]` or URL); optional `sha256` pins the repo's
auto-generated `.tar.gz` archive (immutable refs only). Installs record
`origin_kind: "curated"` (teal Hub badge; CLI/agent/web install paths all
map via `skills.OriginKindForRegistry`). Events:
`skill.index.merged|rejected|stale` on the runtime bus
(`RegistryManager.SetEventBus`, wired in `agent_init.go`). See
`docs/operations/skill-index-signing.md`.

## Web3 Read Tools (v0.11.0, Track 68) — **[A4]**

`pkg/web3` is a dependency-free Ethereum JSON-RPC layer; the `web3_*`
agent tools live in `pkg/tools/web3` and are **disabled by default**
(`tools.web3.enabled`). `web3_rpc` passthrough stays read-only via a
hard-coded method allowlist (`eth_call`, `eth_get*`, `net_*`, `web3_*`;
`eth_accounts` is deliberately excluded) — the signing path added in
v0.12.0 lives in separate, double-gated tools (see next section).

Endpoint resolution (`pkg/web3/endpoint.go`, `Provider`) is
operator-config only — tools never accept URLs:

1. `tools.web3.endpoint` (+ `tools.web3.api_key` Bearer, a SecureString →
   `.security.yml` + `SensitiveDataReplacer`)
2. `modules.ethereum-rpc` `fields.endpoint_url` (+ secret `api_key`)
3. Running `nimbus-verified-proxy` `listen_url`, probed via `eth_chainId`
   (probe doubles as the running+healthy check — works daemonless)

Results cache for 30 s. `tools.web3.chain_ids` (decimal list) hard-fails
on chain mismatch; `max_log_range` (default 10000) caps `web3_logs` block
width (tag bounds resolve to concrete numbers first); `allow_private_endpoints`
(default **false** — fail closed) at false routes through
`utils.CreateSafeHTTPClient`'s safe-dial SSRF guard; nimbus on loopback
needs the explicit opt-in. Transport errors are unwrapped of `url.Error`
so endpoint URLs (which can embed path keys) never reach tool output.
Guide: `docs/guides/web3.md`.

## Web3 Wallet & Signing (v0.12.0, Track 77) — **[A4]**

`pkg/web3` also holds the write side: secp256k1 wallet keystore
(`keys.go` — XChaCha20-Poly1305 per key on new writes, per-entry `cipher`
marker; legacy AES-256-GCM entries read transparently and re-seal on the
next `addKey` write — downgraded binaries cannot open migrated entries;
OS keyring master key, scrypt fallback via
`RHIZOME_WALLET_PASSPHRASE`, `RHIZOME_WALLET_KEYSOURCE` override), minimal
ABI/RLP codecs, EIP-1559+legacy tx signing (`tx.go`), EIP-191 message
signing, a policy engine (`policy.go` — from/contract/method allowlists,
per-tx and per-UTC-day wei caps) with an append-only spend ledger at
`<RHIZOME_HOME>/web3-ledger.jsonl`, and a durable pending-approval queue
(`pending.go` — `<RHIZOME_HOME>/web3/web3-pending.json`, bounded 100,
15 min TTL, expiry denies).

Signing is **double-gated**: `tools.web3.enabled` and
`tools.web3.signing.enabled` (both default false). `web3_send`/`web3_sign`/
`web3_approve` (in `pkg/tools/web3/signing.go`) never sign inline — they
evaluate policy, run the `ApproveTool` hook veto pass (normalized
`Web3ApprovalAction`, adapted in `pkg/agent/web3_hooks.go`), then enqueue a
`PendingEntry`; a human resolves it, and `PendingStore.ExecuteApproved`
signs+broadcasts (chain re-verified against the live endpoint at execution).
`web3_wallet`/`web3_pending`/`web3_send_status` are read-only under the
outer gate. Key material never appears in tool output, API responses, or UI.

- `rhizome wallet create|import|list|reveal` — daemonless keystore ops;
  `reveal` needs `--confirm` (+ `--show` for unmasked output).
- `rhizome web3 pending|approve <id>|reject <id>` — queue ops; proxies to
  the daemon when live, resolves locally otherwise.
- Daemon endpoints (bearer auth): `GET /web3/pending[/<id>]`,
  `GET /web3/wallet`, `POST /web3/approvals/<id>` `{action}`. Launcher
  mirrors them under `/api/web3/*` with daemonless fallback. The dashboard
  `/web3` page lists the wallet and resolves approvals; a sidebar badge
  shows the pending count. Events: `web3.pending`, `web3.approved`,
  `web3.rejected`, `web3.sent`, `web3.done`, `web3.failed` (surfaced in the
  mesh activity feed).

## Web3 Contracts & ENS (v0.12.0, Track 78) — **[A4]**

Contract interaction builds on the signing stack — still no go-ethereum,
everything runs through the minimal ABI codec and the human-approval queue.

- **ABI registry** (`pkg/web3/abireg.go`): `<RHIZOME_HOME>/web3/abi/<label>.json`
  — `{label, address?, chain_ids?, abi, added_at}`, dir `0700`, ≤200 files,
  ≤512 KiB each, labels `^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`. CLI:
  `rhizome web3 abi add <label> <file> [--address 0x…] [--chain-ids 1,11155111]`
  | `list` | `show` | `remove`.
- **Resolution** (`pkg/web3/resolve.go`): contract args resolve 0x literal →
  registry label → ENS name (in that order). Literal addresses pick up a
  registered ABI via `ByAddress`. `chain_ids` on an entry gates resolution
  to the live endpoint chain.
- **Tools** (`pkg/tools/web3/contract.go`): `web3_contract_call` (read-only
  `eth_call`, decodes outputs, not gated), `web3_contract_send` (policy +
  durable approval; pending `kind:"contract"` carries `selector` and a
  `label.method(args)` summary), `web3_erc20` (`info|balance|allowance` read;
  `transfer|approve` write — `amount` is decimals-aware token units or
  `amount_units` raw base units, `"unlimited"` = uint256 max),
  `web3_erc721` (`name|symbol|ownerOf|balanceOf|tokenURI` read;
  `transferFrom|safeTransferFrom` write), `web3_ens` (`name` forward /
  `address` reverse). ERC helpers ship embedded minimal ABIs — no registry
  entry needed.
- **Policy**: `allow_contracts` accepts registry labels (matched against the
  bound address); `allow_methods` accepts raw `0x` selectors or
  `label:method` / `0xaddr:method` — a bound label scopes the method to that
  contract. Unresolvable entries never match.
- **ENS** (`pkg/web3/ens.go`): canonical registry→resolver→record two-hop
  via `eth_call` (registry `0x00000000000C2E4eC4a74a1268e2c4358E8D1170` on
  mainnet/sepolia/holesky/hoodi; other chains fail clearly). Namehash is
  computed locally. CLI: `rhizome web3 ens <name> [--reverse 0x…]`.
- Events: `web3.contract.call`, `web3.contract.send`,
  `web3.contract.rejected` — picked up by the activity feed's `web3.*`
  prefix.

## Web3 Wallet Ops, Watches & Channel Approvals (v0.12.0, Track 79) — **[A4]**

- **Wallet CLI**: `rhizome wallet set-default <address>` | `rename
  <address> <label>` | `remove <address>` (with `--confirm`; the default
  signer is what tools use when `from` is omitted). `GET /web3/wallet`
  accepts `?balances=true` → per-address `balance_wei`; the launcher
  proxy preserves query strings and mirrors the behavior daemonless, and
  the dashboard `/web3` page shows ETH balances.
- **Log watches** (`pkg/web3/watch.go`): `tools.web3.watches[]` =
  `{name, contract, topics?, interval_seconds?}` — contract resolves
  0x/label/ENS at daemon start; daemon-side poller emits `web3.event`
  runtime events (block/tx/index/topics/data), cursors persist to
  `<RHIZOME_HOME>/web3/watches.json` so restarts resume rather than
  replay. Bounds: ≤8 watches, 30s floor / 60s default interval, range
  capped by `max_log_range`, ≤50 logs per tick, first-run lookback 500
  blocks. `tools.web3.watch_confirmations` delays emission until logs
  are N blocks deep (default 0 = at head; cap 64). The `web3_watch`
  agent tool lists/adds/removes watches — writes persist via
  `SaveConfig` and take effect on daemon restart; watch lifecycle is
  tied to daemon start/stop (`Web3WatchCancel`).
- **Channel approvals**: `tools.web3.approval_channels` scopes where
  `/web3 pending|approve <id>|reject <id>` builtin commands work —
  entries are `"channel"` or `"channel:chat_id"`; empty (default)
  disables channel approvals entirely. Resolutions go through the same
  durable pending store, recorded `resolved_by` `"channel:<chan>:<chat>"`,
  and emit the same `web3.approved`/`rejected`/`sent`/`failed` events as
  CLI/UI. Commands reply "unavailable" from non-allowlisted scopes —
  the allowlist is checked per-message inside the handlers
  (`pkg/commands/cmd_web3.go`), and the runtime callbacks are only wired
  when `tools.web3.enabled` + a non-empty allowlist.

## Settlement Rail (v0.14.0, Track 101) — **[B parked]**

`pkg/settlement` is the market's escrow abstraction (survey:
`docs/design/escrow-survey.md`). `Rail` (alias `SettlementRail`) =
`Open/VerifyLock/Release/ReleasePartial/Claim/Dispute/Resolve`;
`RailConfig.Kind` selects the rail (`escrow_rail` field:
`smart_invoice` default, `rhizome` = the graduated contract). Session-id
convention differs per rail: Smart Invoice uses the per-session escrow
clone address (`PredictEscrowAddr`/`CorrelationSalt`), the graduated
rail uses a bytes32 session key (`GraduatedSessionID` =
keccak256(correlationID)) and shares one contract deployment.

- **RPCRail** — Smart Invoice on `pkg/web3` (`Sender` seam; `DirectSender`
  for unlocked/test endpoints, `WalletSender` in Track 104). `Open` =
  `createDeterministic` (salt = keccak256(correlationID)) + ERC-20
  `transfer`; `VerifyLock` is pure `eth_call` (exists, live, unlocked,
  unfunded, terms match) — Track 102's pre-spend gate. `Claim` has no
  unilateral seller-pull on Smart Invoice: it maps to provider `lock()`
  → arbiter `resolve()` — see the survey's mapping table.
  `ReleasePartial` returns `ErrNotSupported` (SI releases are
  milestone-indexed, not amount-based).
- **GraduatedRail** (Track 127; drawdown flag added Track 128) —
  `contracts/RhizomeEscrow.sol`, a single session-keyed deployment:
  `open` (ERC-20 `approve` + `transferFrom` funding; the `drawdown`
  flag marks budget sessions), amount-based `release` partials, native
  seller `claim` after the dispute deadline (disabled on drawdown
  sessions — the remainder is unspent budget, the buyer's), buyer
  `withdraw` after deadline + CLAIM_GRACE (14 d; deadline-only under
  drawdown), arbiter `resolve` (awards must consume the balance
  exactly), ERC-1497 `Evidence`/`MetaEvidence` + `Ruling` hooks.
  Per-session arbiter (`escrow_arbiter`) so an ERC-792 adapter can
  occupy the slot without a redeploy — Track 129's
  `contracts/RhizomeKlerosAdapter.sol` does exactly that when
  `escrow_arbiter=kleros:<court>` + `escrow_arbiter_adapter` are set:
  `dispute` auto-submits the ERC-1497 bundle (`_rhizome.receipt` +
  `terms_hash`) then pays `arbitrationCost` to mint a Kleros dispute
  (best-effort, `market escalate` retries); the arbitrator's `rule()`
  callback maps ruling 1/2/0 → buyer/seller/even-split at
  `escrow.resolve`. `VerifyLock` under drawdown
  checks `released + draw ≤ budget` rather than exact amount + zero
  released. The escrow watcher filters contract-address + `sessionId`
  topic under this rail. Deploy runbook, multisig-arbiter governance,
  and the security-review checklist: `docs/operations/escrow-deploy.md`;
  dispute filing/evidence/timeline/fees: `docs/operations/dispute-desk.md`.
- **MockRail** — deterministic in-memory fixture for 102/103 (`NowFunc`
  clock seam, contract-faithful resolve fee = balance/20).
- **FakeChain** — `httptest` JSON-RPC emulating the factory, per-session
  escrow state machine (real guards: `NotClient`/`NotParty`/
  `ResolutionMismatch`/`Terminated`), ERC-20 ledgers with
  `approve`/`allowance`/`transferFrom`, and graduated-mode session state
  (`NewFakeGraduatedChain`, `gradSession` snapshot); `Advance` drives
  block time.
- **`ConfigFromFields`** resolves module `escrow_{rail,chain_id,contract,
  token,arbiter,dispute_window}` → `RailConfig` (unset contract ⇒ nil =
  fixture-default posture); wrapped-native resolves only for
  `smart_invoice` (the graduated contract is ERC-20-only); bundled ABIs
  live in `pkg/settlement/abi.go` (Sepolia factory `0x8227…17c20`) and
  `abi_graduated.go`.

## ACP (Agent Client Protocol) — **[A6]** (fork-built, not inherited)

`rhizome acp [--agent <id>]` serves ACP over stdio (Zed/JetBrains drive
Rhizome as an editor agent). `pkg/acp` contains all
`github.com/coder/acp-go-sdk` usage. Architecture:

- **stdout is protocol-only.** `main()` skips the banner/TZ prints under
  `stdioProtocolCommand()`; the command calls `logger.DisableConsole()`
  *before* `LoadConfig` (config warnings go through the stdout-bound
  console writer). Diagnostics: `RHIZOME_LOG_FILE` or slog→stderr.
- **Sessions** map to `agent:<agent-id>:acp:<session-id>` (legacy explicit
  key so `resolveScopeKey` preserves it) and prompts run through
  `AgentLoop.ProcessInbound` on channel `acp`, chatID = sessionId.
- **Streaming** uses the `bus.Streamer` delegate seam (`Server` implements
  `bus.StreamDelegate` for channel `acp` only). The command force-enables
  `ModelList[].Streaming.Enabled` and injects a process-local
  `Channels["acp"]` entry — no global `acp` channel type is registered.
  Non-streaming providers degrade to a single final chunk.
- **Tool calls** → `tool_call`/`tool_call_update` notifications from
  `agent.tool.exec_*` runtime events, correlated by `CallID` (`tc.ID`)
  carried on the exec payloads.
- **Permissions**: `acp.server.permission_policy` = `prompt` (default:
  `session/request_permission` per tool call, `*_always` cached per
  session, failures deny) | `allow` | `deny`.
- **Session persistence** (v0.12.0): `acp-sessions.json` under
  `RHIZOME_HOME` records `session_id → {agent_id, session_key, cwd,
  allow_always, deny_always}` (0600, atomic, 256-entry FIFO). When the
  store opens, `initialize` advertises `loadSession` and `session/load`
  re-registers the session, replays `SessionStore.GetHistory` as
  `session/update` chunks (newest 200, user/assistant text only), and
  restores cached always-decisions. `--agent` pins refuse loads bound to
  other agents.
- **MCP passthrough**: `session/new` + `session/load` `mcpServers` stdio
  entries spawn per-session `pkg/mcp` managers (max 4 servers, 30 s
  connect bound, `env_only` so children get a minimal base + declared env
  only — never the daemon env). Tools register on the agent's registry as
  `mcp_acp-<sid8>-<server>_<tool>` wrapped in `SessionScoper` +
  `ToolChatID` guards: only the owning session sees or can execute them,
  and `ToolRegistry.Unregister` + manager `Close` run on session close /
  server shutdown. http/sse/acp entries are refused per-entry.
- See `docs/guides/acp.md` for Zed `agent_servers` / JetBrains setup.
- **Remote serving** (v0.14.0 Track 98): `acp.server.remote=true` also
  serves ACP over `/rhizome/acp/1.0.0` to trusted mesh peers — requires
  `mesh.enabled`; the stream handler resets untrusted peers before any
  ACP bytes. `RemoteMux` multiplexes connections onto the shared agent
  loop: one `Server` per connection (own session table, own permission
  wiring through a session→conn resolver hook), sharing `acp-sessions.json`
  and `SelectableModels`. Under `--no-gateway` a headless stack
  (`NewHeadlessStack`: own loop + bus + session store) backs the mux.
  `bus.AddStreamDelegate` is additive so the mux's delegate composes with
  the channel manager's instead of replacing it.

### ACP client (external agents)

`agents.list[].acp = {command, args, env, cwd}` binds an external ACP
agent (`gemini --acp`, `claude-code acp`, …) to a routable agent id; the
alternative `acp.remote = <peer-id|multiaddr>` binds an agent served by a
trusted mesh peer's `acp.server.remote` instead of a subprocess:

- `AgentInstance.ACP` marks the binding; `pkg/acp.ClientManager` lazily
  spawns the child process (plain `exec.Command` — NOT `pkg/isolation`;
  trust posture documented in the guide), handshakes `initialize`
  (`fs:{read,write}` + `terminal` per `acp.client.terminal_policy`), and
  runs one `session/new` + `session/prompt` per delegation, accumulating
  `session/update` chunks.
- Spawner chain in `pkg/gateway`: `RemoteSpawner` → `acp.Spawner` → local
  `AgentLoopSpawner`. `hasLocal(id)` is true for ACP ids (registry
  membership) so they never route off-box. Without mesh, `acp.Spawner` is
  installed directly.
- Remote peers delegating into an ACP id go through
  `AgentLoop.SetExternalAgentRunner` (`ClientManager.RunRemote`) —
  `ProcessRemoteDispatch` bypasses the spawner chain, so the seam lives
  on the loop.
- `acp_run` tool invokes an ACP id explicitly (`tools.ACPInvoker`
  interface keeps the SDK out of pkg/tools).
- `acp.client.permission_policy` = `deny` (default) | `allow-read-only` |
  `allow` answers the external agent's `session/request_permission`;
  `fs/*` requests are served through the workspace sandbox
  (`restrict_to_workspace` + `tools.allow_*_paths`).
  `authMethods` advertised at initialize → clear error.
- `acp.client.terminal_policy` = `deny` (default) | `allow` (v0.12.0):
  when `allow`, `terminal/*` requests bridge onto a private
  `tools.SessionManager` under a dedicated `ExecTool` — same deny
  patterns, workspace-restricted cwd, and bounded output buffers as the
  exec tool; terminal ids are bound to the requesting session id and
  killed when the agent process drops. When `deny`, the capability is
  not advertised and methods return method-not-found.
- Registry is resolved lazily (`func() *AgentRegistry`) in both the
  manager and spawner — reload swaps the registry pointer.
- **Remote bindings** (v0.14.0 Track 98): `acp.remote` takes a peer id or
  multiaddr; `ClientManager.RemoteDialer` is a `func(ctx, agentID,
  remote) (io.ReadWriteCloser, error)` seam the gateway fills with a
  trust-gated `OpenProtocolStream` — `pkg/acp` itself stays libp2p-free.
  Trust is enforced in the dialer (`mesh.IsTrusted` before any stream
  opens); `session/new` sends `cwd="."` unless `acp.cwd` is set. A remote
  binding without a dialer (mesh off) fails with a descriptive error at
  first use.

## Web Backend Network API — **[A5]** (economy/market endpoints are **[B parked]**)

The web console (the launcher) exposes authenticated JSON endpoints that wrap `rhizome network status` so the dashboard can display live mesh/DHT status:

- `GET /api/network/peers` — start a temporary libp2p node and return connected peers with trust status and advertised capabilities.
  - Query parameters: `bootstrap` (repeatable), `timeout` (e.g. `10s`), `listen` (repeatable).
- `GET /api/network/dht` — start a temporary libp2p node and return the DHT status snapshot.
  - Query parameters: `bootstrap` (repeatable), `timeout` (e.g. `10s`), `listen` (repeatable).
- `GET /api/network/saved-peers` — list persistent mesh peers from `mesh.trusted_peers` and `mesh.bootstrap_peers`, merged by peer id and augmented with live connection/capability status when the daemon is running.
- `POST /api/network/saved-peers?action=untrust&peer=<peer-id>` — remove the peer from runtime trust and `mesh.trusted_peers`.
- `DELETE /api/network/saved-peers?peer=<peer-id>` — remove the peer from runtime trust, `mesh.trusted_peers`, and any matching `mesh.bootstrap_peers`.
- `GET /api/network/tasks?peer=<id>[&task=<id>][&wait=<dur>]` — list remote tasks on a peer, or fetch status/result of one task. Proxies the daemon's `GET /network/tasks`; falls back to `rhizome network task …` using the peer's saved bootstrap address.
- `POST /api/network/tasks` — submit a remote task (`{"peer","agent_id","model","task","tools"}`); daemon required.
- `POST /api/network/tasks?action=cancel&peer=<id>&task=<id>` — cancel a running remote task.
- `GET /api/network/tasks/events?peer=<id>` — Server-Sent Event stream of `mesh.task.submit` and `mesh.task.update` events. Proxies the daemon's `GET /network/tasks/events`; requires a running daemon.
- `GET /api/network/audit?tail=N` — tail of the daemon's mesh audit trail; falls back to reading `mesh-audit.jsonl` under `RHIZOME_HOME` directly.
- `GET /api/network/activity?tail=N[&kind=<kind|prefix.*>][&peer=<id>][&swarm=<id>][&since=<dur|rfc3339>]` — the daemon's `mesh.*`/`swarm.*` activity feed, warm-loaded from `mesh-activity.jsonl`; daemon required, no offline fallback.
- `GET /api/network/trace?task=|offer=|run=|id=` — the daemon's cross-store correlation report (task snapshot, offer, run record, matching activity + audit lines); daemon required.
- `GET /api/network/events` — SSE stream of all `mesh.*`/`swarm.*` runtime events; proxies the daemon's `GET /network/events`, daemon required.

Remote task state is also persisted to `<RHIZOME_HOME>/mesh-tasks.jsonl` so in-flight tasks are cleanly marked as `error: daemon restarted` after an unclean daemon shutdown.

The dashboard has a **Network** page (`/network`) that visualizes these endpoints: it shows connected peers with trust/capability/transport badges, score tooltips, and a per-peer detail drawer (connections, latency, score + decay notice + per-op breakdown, bandwidth, manifest fingerprints); a DHT status snapshot; a Saved Peers panel with Untrust/Remove actions; optional bootstrap overrides; a Remote Tasks panel (peer picker, submit form, live status, cancel, result viewer); a Mesh Activity panel (kind/peer/swarm/since filter bar, SSE on `/api/network/events` with 10 s polling fallback); and a Mesh Audit Log panel. The status query auto-refreshes every 60 seconds.

Both endpoints require a valid node identity and use the launcher's `RHIZOME_HOME` and `RHIZOME_CONFIG` automatically. Results are cached for 5 seconds to avoid spawning multiple overlapping nodes.

## Key Packages

- `pkg/browser` — pluggable browser-automation backends (catalog, `AgentBrowserDriver` CLI wrapper, endpoint resolvers, session manager, Cloudflare REST); `pkg/tools/browser` exposes the eight `browser_*` agent tools.
- `pkg/modules` — companion-module sidecar system (catalog, sha256-verified install, daemon supervision with restart backoff, bounded logs, `module.*` events); `cmd/rhizome/internal/module` exposes the `rhizome module` CLI, `pkg/gateway/moduleapi.go` the `/modules*` daemon endpoints, `web/backend/api/modules.go` the `/api/modules*` launcher routes.
- `pkg/acp` — ACP (Agent Client Protocol) both ways, all `coder/acp-go-sdk` usage isolated here: **server** (`rhizome acp` exposes the agent loop to editor clients over stdio JSON-RPC; sessions map to `agent:<id>:acp:<sid>` keys on channel `acp` through `AgentLoop.ProcessInbound`; streaming via a `bus.StreamDelegate`; tool approvals bridge to `session/request_permission`) and **client** (`ClientManager` spawns `agents.list[].acp` external agents; `Spawner` intercepts ACP-bound `SubTurn` targets; `RunRemote` backs `ExternalAgentRunner` for mesh dispatch; sandboxed `fs/*` serving + `acp.client.permission_policy` for permission requests).
- `pkg/redact` — leaf package for secret masking (generic patterns + configured `SecureString` values); used by `pkg/logger` and `Config.FilterSensitiveData`.
- `pkg/credential` — `SecureString` value resolution (`file://` refs, `enc://`/`enc2://` encrypted blobs) + passphrase/SSH-key keygen. Writes are `enc2://` (XChaCha20-Poly1305, `salt(16)|nonce(24)|ct`, HKDF info `rhizome-credential-v2`); legacy `enc://` (AES-256-GCM, info `-v1`) decrypts transparently — re-save re-encrypts to `enc2://` (one-way). `IsCredentialRef`/`IsEncryptedRef` are the only prefix checks — anything that detects references must accept both schemes.
- `pkg/guard` — leaf package for prompt-injection phrase detection; used by shell-command screening, the tool-argument scan, and CLI tool-call extraction.
- `pkg/rhizome/identity` — BIP39/SLIP-0010 Ed25519 node identity, persistence, and Ed25519 signing; now supports OS keyring and passphrase encryption.
- `pkg/rhizome/network` — libp2p host, mDNS discovery, bootstrap, ping, and public DHT discovery.
- `pkg/rhizome/sync` — workspace Git sync, packfile transport, file watcher, and three-way merge.
- `pkg/rhizome/merge` — diff3-based file and tree merging.
- `pkg/rhizome/agentrpc` — libp2p request/response framing for remote agent tasks (`/rhizome/agent/1.0.0`), with signed nonce+timestamp replay fields and a bounded idempotency cache.
- `pkg/rhizome/agenttask` — asynchronous task protocol (`/rhizome/agent-task/1.0.0`): submit/status/result(long-poll)/cancel/list.
- `pkg/rhizome/blob` — content-addressed file transfer between trusted peers (`/rhizome/blob/1.0.0`) over `stream.ReliableConn`: signed put/get/stat ops, SHA-256-verified chunked streaming, per-blob size cap, TTL reaper. Requests carry an `offset` for resumable transfers — receivers stage to `.partial-<hash>`, retries send only the missing tail, and a committed hash answers `offset=size` (content-addressed dedup).
- `pkg/rhizome/agentmanifest` — AIEOS-style agent identity manifests: signed Ed25519 documents (agent id, name, persona, models, skills, peer id, timestamp) embedded in capability announcements and persisted to `<workspace>/agents/<id>.manifest.json`.
- `pkg/rhizome/mesh` — peer capability exchange (signed manifests), trust, remote `delegate`/`spawn`, scatter-gather fan-out (`FanoutTask`), per-peer ACL + rate limits, replay protection, and the audit trail (`~/.rhizome/mesh-audit.jsonl`).
- `pkg/rhizome/swarm` — swarm layer over the mesh: signed envelopes on `/rhizome/swarm/1.0.0`, join/leave + roster gossip, presence heartbeats, offer/claim work queue, deterministic coordinator election (lowest peer id) with shared state written to `swarm/<id>/state.json` in the synced workspace, goal orchestration (`RunGoal`), and pluggable broadcast transport (`direct` fan-out or `gossipsub`).
- `cmd/rhizome/internal/network`, `cmd/rhizome/internal/daemon`, `cmd/rhizome/internal/swarm`, and `cmd/rhizome/internal/sync` — CLI commands.

## Mesh Configuration

Add a `mesh` section to `config.json`:

```json
{
  "mesh": {
    "enabled": true,
    "role": "full",
    "trusted_peers": ["12D3KooW..."],
    "allow_remote_delegate": true,
    "allow_remote_spawn": true,
    "remote_timeout": "5m",
    "request_max_skew": "2m",
    "rate_limit_per_peer": 30,
    "rate_limit_global": 300,
    "max_concurrent_tasks": 8,
    "audit_log": true,
    "require_signed_caps": true,
    "blob_enabled": true,
    "blob_max_bytes": 67108864,
    "blob_ttl": "24h",
    "routing": { "role_aware": true },
    "acl": [
      {
        "peer_id": "12D3KooW...",
        "allow_delegate": true,
        "allow_spawn": false,
        "allow_blob": true,
        "agents": ["main"],
        "rate_limit": 10
      }
    ]
  }
}
```

- `role` — `"full"` (default) or `"worker"`. Worker nodes join the mesh to serve work but run no routing infrastructure: `role=worker` forces `dht_enabled=false`, `relay_service=false`, and `nat_service=false` (the role wins over those settings; contradictions warn at startup). Pair with `rhizome daemon --no-gateway` for the smallest always-on footprint — the gateway stays a separate flag since some workers still want the local HTTP API. The role is signed into the capability manifest (`role` field, emitted only for `worker` so full nodes stay wire-compatible with older peers) and surfaces in `mesh status`/`mesh peer` output and the dashboard's peer badges.
- `routing.role_aware` (v0.12.0, Track 80; default `true`) — `Mesh.PickPeer` gives a `1<<19` role bonus: task ops (`delegate`/`spawn`) prefer `worker` peers, infra ops (`sync`, …) prefer `full`. The bonus sits below the `1<<20` direct-connection term so it breaks ties rather than overriding connectivity, and a saturated worker still loses to a healthy full node. Set `false` to restore flat ranking.
- `request_max_skew` — max accepted clock difference for signed request timestamps (replay protection window).
- `rate_limit_per_peer` / `rate_limit_global` — remote request caps in requests per minute (0 = unlimited).
- `max_concurrent_tasks` (v0.15.0, Track 114; default `8`) — cap on non-terminal remote tasks this node runs at once. Saturated submissions are rejected with the stable `capacity:` class (`capacity: node at N/N remote tasks`) so callers skip the remaining same-peer retries and fail over to the next ranked candidate; `0` = unlimited (the 256-entry store bound stays the backstop). Idempotent correlation-id resubmits are never capacity-rejected. `acl[].max_concurrent` caps a single peer (`capacity: peer at M/M`); `0` = global only, negative = exempt from all capacity checks.
- `audit_log` — append-only `~/.rhizome/mesh-audit.jsonl` trail (10 MB × 3 rotation); a `mesh.remote.audit` runtime event is always emitted.
- `require_signed_caps` — reject unsigned capability manifests (default `true`); set `false` to accept unsigned manifests from trusted peers. A `mesh.cap.unsigned` event is emitted either way.
- `acl` — per-peer overrides: `allow_delegate`/`allow_spawn` fall back to the global flags when omitted; `allow_blob` gates `/rhizome/blob/1.0.0` transfers (default: trusted peers allowed); `agents` restricts which agent ids the peer may run (`"*"` for all); `rate_limit` overrides the per-peer cap (negative = unlimited); `max_concurrent` caps that peer's concurrent tasks (negative = exempt).
- `economy` (v0.17.0, Track 138) — bilateral paired-settlement billing, inert unless `enabled`. `unit` is required when enabled; `price_sheet{per_task,per_1k_prompt_tokens,per_1k_completion_tokens,per_second,min_charge}`, `accept_units`, `bill_peers` (explicit peer-id allowlist — trust ≠ billing), `max_cost_per_{task,day}`, `settle_threshold`, `settle_grace_period`, `settle_backend` (`ledger`|`web3`), `payout{chain_id,address,asset}` (required iff `web3`; `asset` is `"native"` or an ERC-20 contract address, `chain_id` a decimal chain id), `settle_signer` (`approval` default | `wallet` opt-in) and `settle_from` (payer EVM address; web3-only). All amounts are canonical decimal strings (digits + one `.`, no sign/exponent/fraction — `big.Rat`-safe). The signed capability's emit-when-set `economy` field and the pairing bundle's `economy`/`econ_sig` block advertise *seller terms only* (`unit`, `price_sheet`, `accepts`, `payout`, `settle_backends`) — `bill_peers`/`max_cost_*`/`settle_*` never leave the config. Peers' signed economy adverts journal to `peer-adverts.json` (`Row.Economy`, raw bytes) alongside module adverts. Pair-bundle economy signs under a separate `econ_sig` (digest-bound to the invite payload) so pre-economy joiners still verify the legacy `sig`. At the wire layer (Track 139) callers negotiate `econ{accept,max_charge,unit}` on signed `agentrpc`/`agenttask` requests � emitted only when the peer's stored manifest advertises `economy` and our `mesh.economy.enabled` is set, so unnegotiated requests stay byte-identical to pre-sprint encodings. The callee refuses `bill_peers` callers that omit terms (`econ:`) or cap below `min_charge` (`price_floor:`) � both are pre-execution rejections that fail over to the next candidate; a successful billed run returns `charge{unit,amount,usage,sheet_digest,truncated}` in the signed response and persists with the task (`econ`/`charge` in `mesh-tasks.jsonl`, surfaced on result/status/list). The caller verifies the charge against the cached advert (digest + recompute bound + negotiated unit); violations land `econ:charge_mismatch` + a recorded peer-call failure. Charges are callee-computed exact-rat (`pkg/rhizome/econ`), success-only, and forced-metered regardless of `want_usage`. Bookkeeping (Track 140): `pkg/rhizome/econ`'s `Ledger` appends charges to `<RHIZOME_HOME>/economy-ledger.jsonl` (10 MB x 3 rotation, atomic lines; event-sourced transitions � the latest line per `entry_id` is its state). The callee books `receivable` at charge emit; the caller books `payable` only after charge verification; dedupe on (direction|peer|task|corr) makes resubmits and result re-fetches idempotent. Lifecycle: accrued -> settled|disputed; disputed -> accrued (`--credit`) or written_off (`--drop`); written entries never settle. `Balance`/`Balances` give per-unit accrued/settled sums; `CommittedSince` answers the 24 h window for `max_cost_per_day`. Every write also lands a `mesh.econ.charge` audit line + runtime event. The mesh owns the writer; `econ.ReadEntries` is the daemonless read path for CLI verbs. Operator verbs (Track 141): `rhizome mesh economy` / `rhizome network economy` � `balance [peer]`, `ledger --peer/--since/--state/--json`, `invoice <peer>` (emits the signed `SettleOffer` doc � the Track 142 `econ/1.0.0` offer shape, dry-run), `settle <peer>` (the /rhizome/econ/1.0.0 handshake via the daemon; `--mark-only` keeps the signed local attestation, `settle_tx=mark-local`; `--backend web3` runs the Track 143 close-out below), `dispute <task-id> [reason]`, `resolve <task-id> --credit|--drop` (`note` field carries the reason). Reads stay daemonless; mutations prefer `POST /network/economy/{dispute,resolve,settle}` (mesh.econ.dispute/resolve/settle events + live index) and fall back to direct ledger writes � the ledger resyncs external appends on every access. The settle handshake (Track 142): `/rhizome/econ/1.0.0` is a signed-envelope request/response protocol on the shared `serveSignedStream` helper — `settle_offer` carries the signed `SettleOffer` (task-id/correlation work refs, canonical-decimal total, cutoff, nonce, ts) and answers `settle_ack{accepted,settle_id}` or `settle_reject{reason}`; `ledger_query{unit,since}` answers `ledger_view{entries_digest,balance}` for reconciliation. The payee verifies issuer==stream peer, peer_id==self, the offer signature, and a freshness window, then `econ.MatchReceivables` requires every offered ref to hit exactly one accrued receivable for the issuer/unit with matching sum — divergence answers `settle_reject` + `econ:diverged` audit on both sides. On ack, both ledgers transition the covered rows to `settled` under the same `settle_id` (sha256 of the signed offer) with `settle_tx=econ-handshake`. The envelope reuses the per-peer nonce+ts replay guard and rate limiter; the handler gates on trusted peer + `mesh.economy.enabled`. `Mesh.EconomySettle` is the payer side (also reachable via `POST /network/economy/settle` with the ledger backend); `Mesh.EconomyLedgerQuery` is the operator reconcile view. The `web3` close-out backend (Track 143) turns the handshake into a real payment in two phases on the same protocol: the phase-1 offer adds `backend:"web3"` + a signed `payment{chain_id,address,asset,from}` commitment built from the payee's manifest-advertised `payout` (payer fails closed when the advert lacks `settle_backends:["web3"]` — pre-143 builds never see a web3 offer); the payee matches receivables and acks `awaiting_tx` without settling. The payer then transfers `payout.asset` on `payout.chain_id` to `payout.address` through `pkg/rhizome/econweb3` — `settle_signer=approval` (default) queues a human-gated `web3-pending.json` entry under the signing policy (`rhizome web3 approve <id>` executes it); `settle_signer=wallet` signs+broadcasts inline via `settle_from`. A durable journal at `<RHIZOME_HOME>/economy-settle-inflight.json` records the (peer,unit) state machine `offered→paying→awaiting_approval|broadcast→settled|rejected|failed|stalled` — pending id and signed raw are journaled BEFORE the side effect, a mesh watcher re-drives live records every 2 s, and a crash resume re-drives the same queue entry / re-broadcasts the same raw rather than double-paying. Phase 2 re-sends the offer plus `tx_hash` under a fresh nonce (new `settle_id`); the payee re-matches payment vs its own payout, re-matches receivables, then `eth_getTransactionByHash`+`eth_getTransactionReceipt`-verifies chain id, sender == committed `payment.from`, destination (`address` native / `asset` contract + `transfer()` calldata), exact base-unit amount (`decimals()` resolved on-chain), and a successful receipt — pending outcomes are transport-retried, hard mismatches `settle_reject` + `econ:diverged`. The tx is single-use: a hash already written as `settle_tx` on any settled row rejects a phase-2 offer matching *fresh* accrued receivables (replaying it would close new debt with no new payment); the identical-entries redelivery after a lost ack re-acks idempotently via `econ.MatchSettledReceivables`, and `econ.SettleTXConsumed` is the consumed-hash check. Journal records the node didn't issue (foreign `offer.issuer` or nil offer) are never driven — `stepInflight` reports them instead of signing/queueing. Only then do both ledgers settle under the phase-2 `settle_id` with `settle_tx=<tx hash>`. `Mesh.EconomySettleWeb3`/`SetEconSettler` drive it (daemon wires the backend when `settle_backend=web3`); `web3`+`mark_only` is a 400. FakeChain gained `eth_getTransactionByHash`/`eth_getBalance`/native transfers/`SetDecimals`, records raw sends under keccak(raw) so crash-resume re-broadcasts resolve to the same tx. Cost-aware dispatch (Track 144): `RemoteCall.MaxCost`/`FanoutRequest.MaxCost` carry an optional per-call spend cap (canonical decimal); the wire cap is `min(call max, mesh.economy.max_cost_per_task)` resolved by `Mesh.MaxCostFor` into the existing `econ.max_charge`. `rankedCandidates` pre-filters candidates whose advertised `min_charge` exceeds the cap and adds a ≤256-point proportional cost bonus (`est = max(min_charge, per_task)` — unpriced peers rank as cost zero, never deprioritized); `PickPeerWithCost`/`PickPeerRankedWithCost` expose the capped pick while the original signatures stay unchanged. `--max-cost` lands on `route`/`scatter`/`delegate`/`spawn`/`task submit`, `max_cost` on the `delegate`/`spawn` agent tools (via `SubTurnConfig.MaxCost`), and `max_cost` on `POST /network/tasks` (400 on malformed). Observability + reputation (Track 146): in-core `econ_charge`/`econ_settle`/`econ_dispute` op counters plus bounded `Outcomes` refs (session + `value_hash` commitments — never raw amounts) record verified/failed charges, settle ack/reject/divergence on both handshake sides, web3 phase outcomes, dispute pending/terminal, and the overdue penalty. `econ.PeerSummary` (charges issued/received, settled, disputed, written_off, per-unit balances, `over_threshold`/`overdue` flags) rides `PeerScoreView.econ` into `mesh peer` and `GET /network/status`, and anchors `GET /network/economy` — the snapshot adding a recent-charge tail + live in-flight web3 records (all `GET` reads share the mutations' auth). `settle_grace_period` (duration string `"72h"`, validated non-negative + requiring `settle_threshold`) backs the sweep: `mesh.econ.settle_due` fires edge-triggered when an accrued payable crosses `settle_threshold`, and an accrued receivable over threshold past grace emits `mesh.econ.overdue` plus one `econ_settle` failure per debt epoch (deduped on the contributing entry set — new accrual re-arms). `economy balance` prints the over-threshold "run `economy settle`" hint (`--json` unchanged). The launcher's `GET /api/network/economy` proxies the daemon or derives the identical view daemonless (`econ.Summarize`/`OverdueUnits`/`FlagThresholds` on the ledger file + config); the Network page has an Economy panel (per-peer balances + flags, in-flight settles, recent charges) and the peer-detail sheet shows the econ split.
- `blob_enabled` / `blob_max_bytes` / `blob_ttl` — content-addressed file transfer between trusted peers (`/rhizome/blob/1.0.0`), used by remote task attachments and mesh skill distribution. Blobs are stored under `~/.rhizome/blobs/` by SHA-256 hash, hash-verified on receipt, and reaped after `blob_ttl` (default 24h; `0` = keep forever). `blob_enabled` defaults to `true` when the mesh is enabled.
- `session_home` — pinned-home session replication for JSONL-backed agent sessions (design §14 of `docs/design/lease-resume.md`). `enabled` defaults to `true` when the mesh is on (set `false` to keep per-device sessions); `max_snapshot_bytes` (default 32 MiB) bounds `SessionBundle` snapshots, `event_retention` (default 4096) bounds the per-session event log, `fetch_timeout`/`write_timeout` bound replica catch-up and home writes. Peers advertise `allows.session_home` in their capability manifest; home/replica state lives under `<RHIZOME_HOME>/session-home/`. There is no auto-failover — `rhizome mesh session migrate` is the only home-change path.
- Rejected remote calls carry machine-readable prefixes: `forbidden:` (ACL), `rate_limited:`, `capacity:` (inbound task caps), and the paired-settlement classes `price_floor:` (caller cap below the sheet minimum) / `econ:` (billed caller missing terms or unacceptable unit).

### NAT traversal (v0.5.0)

- `nat_traversal` (default true) — AutoNATv2, hole punching, and circuit-relay v2 client + AutoRelay reservations.
- `relay_service` / `nat_service` (default true) — publicly reachable nodes volunteer as relays and AutoNAT dial-back servers.
- `static_relays` — relay multiaddrs to always reserve.
- `force_reachability` — `"public"`/`"private"` override when AutoNAT is wrong.
- `public_addrs` — extra multiaddrs advertised to peers (e.g. a static public endpoint).
- `network status` reports `reachability`, `addrs`, and `relayed_addrs`; relayed (`Limited`) connections count as usable.

When `mesh.enabled` is true, `rhizome daemon` advertises local capabilities over `/rhizome/caps/1.0.0`, accepts remote agent requests over `/rhizome/agent/1.0.0` from trusted peers, and publishes mesh/DHT runtime events to the shared event bus.

Agent identity manifests ride inside the capability payload (`agent_manifests`): each configured agent gets an `agentmanifest.Manifest` signed with the node key and bound to the sender's peer id, and the gateway persists each signed copy to `<workspace>/agents/<id>.manifest.json` so manifests sync to peers. Receivers verify every manifest against the sender's key after the outer capability signature check and drop forgeries (a `mesh.error` event with stage `capability.agent_manifest` is emitted). Manifest model/skill fields honor `advertise_models`/`advertise_skills`; status views (`network status --peers`, saved-peers) expose per-agent fingerprints. Manifests prove *who* issued an identity claim — execution authorization remains governed by trust + ACL.

## Swarm Mode (v0.7.0, Tracks 21–30) — **[A5]**

Swarms are named groups of trusted mesh peers. Membership is always a subset
of `mesh.trusted_peers`; swarm requires `mesh.enabled`.

```json
{
  "swarm": {
    "enabled": true,
    "memberships": ["ops"],
    "max_members": 32,
    "max_message_bytes": 262144,
    "request_max_skew": "2m",
    "transport": "direct",
    "presence": { "heartbeat_interval": "15s", "expire_after": "45s" },
    "queue": { "offer_ttl": "2m", "claim_window": "5s", "max_offers": 100, "assign_timeout": "10m", "max_retries": 1 },
    "coordination": { "enabled": true, "state_interval": "30s", "prefer_connected": false },
    "context": { "enabled": true, "max_note_bytes": 4096, "max_notes": 500, "digest_bytes": 8192, "note_ttl": "0s" },
    "rate_limit_per_peer": 60,
    "rate_limit_global": 600,
    "audit_log": true,
    "acl": [
      { "swarm_id": "ops", "peer_id": "*", "allow_offer": true, "allow_claim": true, "agents": ["*"] }
    ]
  }
}
```

- `transport` — `direct` (default, per-member stream fan-out) or `gossipsub` (one pub/sub topic per swarm, `rhizome/swarm/<id>`; join/leave/ping stay on direct streams).
- `acl` — per-(swarm, peer) rules; missing rules default to "trusted peers may offer and claim". `rate_limit` overrides the per-peer cap (negative = unlimited).
- Swarm ops audit into the shared `mesh-audit.jsonl` with `swarm.`-prefixed ops.
- **Claim ranking** (v0.15.0, Track 115): the offerer ranks claims by `(peer-score desc, active_tasks asc, claim order)` — `Swarm.SetScoreLookup` is wired to `Mesh.PeerScore`, so proven peers earn work and claimants with no score record rank below any scored peer. `swarm offers --json` (and `OfferInfo.Claims`) lists each attempt's claims in pick order — winner first — with `claimant`/`cap_digest`/`active_tasks`/`score` (absent score = unscored). `OfferRequest.Timeout` overrides `queue.offer_ttl` per offer.
- **Price-filtered claims** (v0.17.0, Track 145): `Offer.MaxPrice` (`swarm offer --max-price`, decomposer subtask `max_price`) is the offerer's spend cap. Claims carry `quote` — the claimant's advertised-sheet estimate (`per_task` + a task-size prompt-token hint, floored at `min_charge`; `Mesh.EconQuoteFor` via `Swarm.SetQuoteFunc`, `"0"` when the offerer is not on `bill_peers`, absent when the economy is off or the member runs an old build). Before the (score, load) pick, claims with `quote > max_price` are dropped; when every claim is over the cap the offer expires with reason `max_price`. Unpriced/unparseable quotes always stay eligible — `max_price`/`quote` are additive `omitempty` fields old members ignore. The cap binds the actual bill too: the assigned `RemoteCall` carries `MaxCost = max_price`, so the negotiated `econ.max_charge` caps what the winning claimant can charge (a quote is an estimate; `max_price` is the ceiling).
- **Subtask fields** (v0.15.0, Track 115): decomposer subtasks may carry `model`, `tools`, `timeout` (duration string like `"5m"` or ns), and `requires` (`{"agents":[],"models":[],"skills":[]}`) — `RunGoal` forwards all of them into the published offer, so claim gating and per-subtask TTL work end to end.
- **Diagnostics** (v0.15.0, Track 117): `rhizome swarm doctor <id>` (daemon required) `MsgQuery`s every known roster member (bounded by `max_members`, 5s each) and reports coordinator reachability, members that don't list us back (`asymmetric`), members others know that we don't (`undiscovered`), and each responder's shared-state epoch (additive `epochs` on the query response). `swarm status` shows live coordinator/epoch/`last_state_write` freshness when the daemon answers. `coordination.prefer_connected` (default false) excludes disconnected roster members from election — availability over determinism; leave off unless a stale-but-elected coordinator is worse than a diverged one.
- `context` — the shared-context blackboard (v0.9.0). Members append notes to per-author shards at `swarm/<id>/notes/<peer-id>.jsonl` in the synced workspace (conflict-free under git sync); the coordinator curates `swarm/<id>/context.md`. `swarm run` injects a blackboard digest (curated doc + newest notes, capped at `digest_bytes`) into the decomposer prompt. Posted notes also propagate live via `MsgNote` envelopes on `/rhizome/swarm/1.0.0`; remote writes are signature-attributed to the sender's shard. The `swarm_context` agent tool (read/list/post/set_context) is registered when swarm is enabled. Events: `swarm.context.note`, `swarm.context.written`.
- **Observability** (v0.15.0, Track 118): the activity feed mirrors to `mesh-activity.jsonl` (rotated 10 MB × 3 like the audit trail) and warm-loads its tail at feed start, so `mesh activity --since` spans restarts. `mesh activity --kind/--peer/--swarm/--since` map to `GET /network/activity` query params (`kind` exact or `prefix.*`). `mesh trace <task-id>` / `swarm trace <offer-id|run-id>` / `GET /network/trace?task=|offer=|run=|id=` correlate one id across the task store (unscoped `TaskStore.Get`), offer queue (published + observed), run records, activity events, and audit lines. Peer scores carry per-op counters (`ops` on `PeerScoreView` / `mesh peer`) and decay read-side: evidence weight halves per idle `mesh.score_half_life` (default `168h`; `0` disables; raw counters persist — only `Score()`/`decay` reflect the idle window).
- Daemon API: `GET /network/swarms`, `GET /network/swarms/<id>[/{members,offers,doctor,health}]` (`health` aliases the doctor payload for the dashboard's health card), `POST /network/swarms` (`{"swarm","action":"join|leave"}`), `POST /network/swarms/<id>/offers`, `POST /network/swarms/<id>/offers/cancel`, `POST /network/swarms/<id>/run`, `GET /network/swarms/<id>/runs` (`?run=<id>` for one), `POST /network/swarms/<id>/runs/{cancel,retry}` (`{"run_id","agent_id"}`), `GET|POST /network/swarms/<id>/context` (`?since=<rfc3339>` filters notes; POST `{"action":"note"|"set_context","kind","key","content","ttl_seconds"}`), `GET /network/swarms/events` (SSE). The launcher proxies them under `/api/network/swarms*` with file/config fallbacks for reads and join/leave.
- The gateway wires swarm seams (`SetTaskSubmitter`, `SetTaskCanceller`, `SetOfferEvaluator`, `SetCapMatcher`, `SetCapProbe`, `SetScoreLookup`, `SetStateWriter`, `SetContextDirFunc`, `SetDecomposer`, `SetSynthesizer`, `SetResultFetcher`) in `pkg/gateway/swarm.go`; the daemon registers the instance via `gateway.SetSwarm`.
- The Network dashboard has a **Swarms** panel (roster, coordinator, offers with claim detail, goal runs with `retry_of` linkage, and an on-demand health card fed by `/swarms/<id>/health` — coordinator reachability, epoch gap, `asymmetric`/`undiscovered` rosters) fed by `/api/network/swarms*` and the swarm SSE stream, and a **Topology** panel (v0.12.0) — a hand-rolled SVG radial fed by `network status` `peers[].conns`: direction → arrow/dash, transport → edge color, latency → thickness, `role` → node label; click-through opens the shared peer-detail Sheet.
- **Role-aware election** (v0.12.0, Track 80): `pingPayload` carries `role` (additive — older peers ignore it), `Member`/`MemberInfo` persist it, and `reelectLocked` sorts candidates by `(roleRank, peerID)` — `full` members coordinate before `worker`s. The local node's role comes from the same `capProbeFunc` that fills heartbeats (signature extended to return the role; wired to `Mesh.Role()` in `pkg/gateway/swarm.go`). A member's role arriving via its first heartbeat triggers re-election; mixed-version flapping is transient and advisory-only. `swarm members` prints the role column.

## DHT Configuration

The public IPFS DHT is enabled by default. The daemon provides and looks up a rendezvous CID so other Rhizome nodes can discover each other without explicit bootstrap addresses.

```json
{
  "mesh": {
    "dht_enabled": true,
    "dht_rendezvous": "/rhizome/network/1.0.0",
    "dht_server": false,
    "dht_reprovide_interval": "10m"
  }
}
```

- `dht_enabled` — turn public DHT discovery on or off.
- `dht_server` — run a DHT server (helps the public DHT) instead of a client-only node.
- `dht_bootstrap` — list of custom DHT bootstrap multiaddrs.
- `dht_rendezvous` — string used to derive the DHT rendezvous key.
- `dht_reprovide_interval` — how often to re-advertise the rendezvous record.

Use `rhizome daemon --no-dht` to disable DHT discovery for a single run. Inspect live DHT state with `rhizome network status --dht` or `rhizome mesh status`.

## Identity Encryption

By default `rhizome network onboard` prompts for an encryption method. You can also use:

- `rhizome network onboard --encrypt keyring` — store the private key in the OS credential store (macOS Keychain, Windows Credential Manager, or Linux Secret Service).
- `rhizome network onboard --encrypt passphrase` — derive the key from a passphrase with scrypt and store it in `node.json`.
- `rhizome network onboard --encrypt none` — keep the legacy unencrypted `node.json`.

To load an encrypted identity in a non-interactive environment, set `RHIZOME_IDENTITY_PASSPHRASE`. When the keyring is unavailable, `rhizome daemon` and the `network`/`sync` commands will fall back to the passphrase.

Legacy unencrypted `node.json` files continue to load without any changes.

Encrypted records carry a `cipher` field (v0.13.0, Track 96): new writes
seal XChaCha20-Poly1305 (`"xchacha20poly1305"`); an empty/absent marker
means a legacy AES-256-GCM record, which still loads transparently.
Re-saving an identity re-seals under the new cipher — a one-way door: a
binary older than v0.13.0 cannot open migrated records.

## Provider Authentication (`rhizome auth`)

`rhizome auth login --provider <p>` supports `openai`, `anthropic`, and
`google-antigravity`/`antigravity`. Headless matrix (all flows work
without a browser on the host):

| Provider      | Headless path                                                        |
| ------------- | -------------------------------------------------------------------- |
| `openai`      | `--device-code` (device authorization) or `--no-browser` + paste URL |
| `anthropic`   | `--setup-token` or paste an API key at the prompt (stdin-only)       |
| `antigravity` | `--no-browser` → open URL elsewhere, paste the redirect URL/code     |

Flags are provider-scoped and validated (`--device-code` → openai only,
`--setup-token` → anthropic only, `--no-browser` → browser flows only);
unsupported combinations fail with a clear error rather than being
silently ignored. `auth status`/`auth logout` inspect and clear stored
credentials (`pkg/auth`, `<RHIZOME_HOME>/auth.json`).

## BIP39 Onboarding — **[A1]**

`rhizome network onboard --generate` creates a fresh 24-word BIP39 mnemonic. The `--non-interactive` and `--yes` flags allow fully scripted onboarding:

```powershell
$env:RHIZOME_HOME = 'C:\path\to\home'
rhizome network onboard --generate --name a --node-index 0 --encrypt none --yes --non-interactive
```

The same mnemonic and a different `--node-index` produce a different Rhizome peer. Re-using an existing index in the same `RHIZOME_HOME` is rejected unless `--yes` is used to overwrite.

## Integration Testing

The P2P mesh integration test builds `rhizome`, starts two real daemons, pings a peer, and verifies workspace sync:

```bash
make integration-mesh
```

On Windows the equivalent is:

```powershell
.\scripts\integration-mesh.ps1
```

This script is also run in CI on `ubuntu-latest` as the `mesh-integration` job.

The swarm integration test builds `rhizome`, starts two daemons joined to a shared `ops` swarm, and verifies mutual roster exchange and restart persistence:

```powershell
.\scripts\integration-swarm.ps1
```

## Browser Automation (v0.7.1) — **[A6]** (fork-built, not inherited)

- `tools.browser.enabled` (default `false`) turns on the eight `browser_*` agent tools.
- `tools.browser.default_backend` selects the backend (default `agent-browser`); `tools.browser.backends.<id>` holds per-backend settings — `api_key` is a `SecureString` (can live in `.security.yml`); `env` is plaintext — prefer `api_key` for credentials (secret-looking env values are still masked in logs/tool output).
- `tools.browser.session_timeout` (default `10m`) bounds sessions — idle sessions are reaped in the background; `tools.browser.private_host_whitelist` relaxes the SSRF guard on browser tool URLs (literal hosts and DNS-resolved addresses).
- Web console: `/browser` page + `GET/PUT /api/browser`, `GET /api/browser/backends`, `POST /api/browser/install|uninstall?backend=<id>`, `GET /api/browser/diskspace`.
- Cloudflare is REST-only (snapshot/screenshot); interactive ops return a clear unsupported-backend error.
- `rhizome-cdp` backend (v0.8.0, Track 41): `pkg/browser/cdp` is a built-in Go CDP client (gorilla WebSocket, Target/Page/Runtime/DOM/Input domains) — no Node.js/agent-browser needed. `endpoint_url` accepts `ws(s)://` or an `http(s)://` debug base (`/json/version`); `api_key` is sent as `Authorization: Bearer` on the WS handshake, covering authenticated endpoints such as Cloudflare Browser Rendering connect.
- Stealth path: `workspace/skills/stealth-browser` (Patchright MCP server); see `docs/guides/browser-automation.md`.

## MCP Presets (v0.8.0, Track 40)

- `tools.mcp.presets.<name>` wires first-class hosted MCP servers. Currently `context7` (`{enabled, api_key}`) expands to an `http` server at `https://mcp.context7.com/mcp` with a `CONTEXT7_API_KEY` header; `api_key` is a `SecureString` (persists via `config.security.yml`, supports `file://`/`enc://`/`enc2://` refs) and falls back to the `CONTEXT7_API_KEY` env var.
- `MCPConfig.EffectiveServers()` merges `servers` + expanded presets — explicit `servers.<name>` always wins.
- CLI: `rhizome mcp preset context7 --key <k> --enable`; `mcp list` shows preset-expanded servers.
- Web: `GET /api/tools/mcp-presets`, `PUT /api/tools/mcp-presets/<name>`; a presets card on the Tools page handles enable + key entry (keys never echoed back).

## Rhizome as MCP Server (v0.13.0, Track 89)

- `rhizome mcp serve` runs a daemonless MCP server over stdio: any MCP client (Claude Desktop, Cursor, another agent) can list/call the operator's allowlisted local tools.
- `tools.mcp_server = {enabled:false, allow:[...]}` — disabled and deny-all by default; `allow` names registry tools to expose (e.g. `["read_file","list_dir","exec"]`). Agent-loop tools (`delegate`, `acp_run`, swarm verbs, `message`, `send_*`, `spawn`) are never in the serve registry, so they can't be allowlisted.
- The serve registry (`agent.BuildMCPServeToolRegistry`) mirrors the default-agent standalone tool set — files/exec/web/hardware — gated by `tools.<name>.enabled` and the usual workspace/`restrict_to_workspace`/allow-paths rules, against `agents.defaults.workspace`.
- stdout is the protocol channel: the banner is suppressed via `stdioProtocolCommand`, and `logger.DisableConsole()` + slog→stderr drain runs before config load (same rule as `rhizome acp`). Tool errors return in-band (`isError` + text) so client models can self-correct; unknown-tool calls are protocol errors.
- Config/migration note: `.security.yml` stores `tools.*` secrets top-level (`web`, `skills`, `mcp`, `browser`, `media`, `web3`); `loadConfigMap` re-nests all of them under `tools` during V0–V2 migrations.

## Media & Attachments (v0.8.0, Tracks 34-35)

- `tools.media.vision_mode` — `auto` (default) attaches user-sent images inline to the provider request when the model is vision-capable (or an `agents.defaults.image_model` fallback is configured); `tool` keeps path tags only (agent calls `load_image`); `off` disables inline images entirely.
- `tools.media.max_video_frames` (default 8) bounds keyframes extracted by `load_video`; `tools.media.ffmpeg_path` overrides the ffmpeg binary (ffmpeg is an optional external dependency, like `agent-browser`).
- New tools: `load_video` (ffmpeg keyframes → media:// image refs) and `transcribe_audio` (on-demand ASR via the configured voice transcriber); both are `tools.load_video` / `tools.transcribe_audio` enabled by default.
- Telegram inbound now downloads video: the API-provided thumbnail is attached as an image (vision works without ffmpeg) plus the video file for `load_video`.
- Remote task attachments: `network delegate|spawn|route|task submit`, `mesh route`, and `swarm offer` accept repeatable `--attach <path>`; local files are pushed over `/rhizome/blob/1.0.0` to the callee and localized into its media store; result artifacts return as blob refs and are localized on the caller. `tools.media` also governs audio attachments — audio refs on remote tasks are transcribed to `[voice: ...]` annotations when a transcriber is configured.

## Configuration / Environment

- `RHIZOME_HOME` overrides the home directory (default `~/.rhizome`).
- `RHIZOME_CONFIG` overrides the config file path.
- `RHIZOME_IDENTITY_PASSPHRASE` unlocks an encrypted identity without prompting.

## Track 7 — Timeouts & P2P Resilience

- The `timeouts` section in `config.json` (and `RHIZOME_TIMEOUTS_*` env vars) controls all user-visible wait times (LLM, tools, P2P, sync, HTTP, media, gateway, cron, evolution, health, heartbeat, updater, channels).
- `pkg/rhizome/stream` provides `ReliableConn`, a stop-and-wait framing layer with per-frame CRC, ACK/NACK, and retransmission.
- `pkg/rhizome/network` now monitors peer connect/disconnect events and runs an auto-reconnect loop for known peers.
- `pkg/rhizome/agentrpc` uses `ReliableConn`, caches results by `CorrelationID` for idempotent retries, and `Mesh.CallRemote` retries up to three times with reconnect.
- `pkg/rhizome/sync` packfile and announce traffic also runs over `ReliableConn` with retry.
- Capability exchange in `pkg/rhizome/mesh` is re-advertised eagerly when a trusted peer connects.
- Libraries use `config.Global()` to resolve timeouts after the daemon or gateway calls `config.SetGlobal(cfg)` during startup.
- The Web UI has a `Timeouts` section under Config where users can edit key duration strings (LLM, tools, HTTP, media, gateway, agent, mesh, sync, network/DHT).

## Web Build

If `pnpm` is not installed globally, use it through `npx`:

```powershell
npx pnpm install
npx pnpm build
```

To type-check the frontend only (the root `tsconfig.json` only references
projects, it does not itself type-check):

```powershell
npx tsc --noEmit -p tsconfig.app.json
```

## Upstream

- `sipeed/picoclaw` is the upstream remote for cherry-picking future fixes.

## Cross-Agent Testing

- The `.rhizome-tests/` dot-folder contains a testing skill and report templates for cloud agents.
- Point agents at `.rhizome-tests/SKILL.md`.
- After running the suite, agents write a Markdown and JSON report to `.rhizome-tests/reports/`.
- The GitHub Actions matrix in `.github/workflows/pr.yml` runs the same core checks on Linux, Windows, and web.

## Saved Peer Management (v0.4.7)

- The daemon exposes `GET/POST/DELETE /network/saved-peers` on its gateway HTTP mux.
  - `GET` returns merged `mesh.trusted_peers` and `mesh.bootstrap_peers`, optionally merged with live connection, trust, and capability state.
  - `POST ?action=untrust&peer=<peer-id>` removes the peer from the runtime trust set and `mesh.trusted_peers`.
  - `DELETE ?peer=<peer-id>` untrusts the peer, disconnects it, removes it from `mesh.trusted_peers`, and removes all matching `mesh.bootstrap_peers`.
- The launcher proxies these calls to the daemon when it is running; otherwise it edits `config.json` directly and serves the saved list from the file.
- CLI adds `rhizome network saved-peers`/`rhizome mesh saved-peers` and `rhizome network remove`/`rhizome mesh remove <peer-id>`.
- The Network dashboard has a **Saved Peers** panel with Untrust and Remove actions; Remove shows a confirmation dialog.

## Live Network Status API (v0.4.4)

- `GET /api/network/status` on the launcher returns a combined mesh/DHT snapshot.
- When a `rhizome daemon` is running, the backend proxies to the daemon's `GET /network/status` endpoint, protected by the PID file token (`Authorization: Bearer <pid-token>`).
- If the daemon is unavailable, the launcher falls back to a single `rhizome network status --peers --dht --json` CLI spawn.
- The daemon source lives in `pkg/gateway/networkapi.go` and reads from `Mesh.NetworkStatus()` in `pkg/rhizome/mesh`.
- Old `GET /api/network/peers` and `GET /api/network/dht` endpoints remain as compatibility aliases over the combined response.
- The frontend Network page now uses one `useQuery` for `getNetworkStatus` and renders both panels from the same response.

## Daemon Bootstrap Override (v0.4.5)

- `GET /network/status` on the daemon now honors `?bootstrap=<multiaddr>&timeout=<duration>`.
- The daemon validates each multiaddr and attempts `Mesh.Connect` for it before building the status snapshot. The trust set is not modified.
- `GET /api/network/status` on the launcher now forwards `bootstrap` and `timeout` to the daemon and only falls back to the CLI for `?listen=...` overrides or when the daemon is unavailable.
- A custom `?listen=...` still requires a temporary node because the daemon's bound listeners cannot be changed at runtime.

## Bootstrap Trust and Persistence (v0.4.6)

- `GET /network/status` on the daemon now accepts `?trust=true` alongside `?bootstrap=...`.
- When `trust=true` and the bootstrap succeeds, the daemon:
  - trusts the peer (`Mesh.TrustPeer`),
  - eagerly fetches and stores the remote capability (`Mesh.TrustAndDiscover`),
  - advertises the local capability back to the peer,
  - persists the multiaddr to `mesh.bootstrap_peers` and the peer ID to `mesh.trusted_peers` in `config.json`.
- `GET /api/network/status` on the launcher forwards `trust=true` to the daemon. If the daemon is unavailable, the launcher falls back to `rhizome network status ... --trust`, which also persists the bootstrapped peer.
- A custom `?listen=...` still forces the CLI fallback, and the CLI fallback honors `--trust`.
- The Network dashboard has a "Trust & remember this peer" toggle that adds `trust=true` to the status query.
- On the next daemon startup, `mesh.bootstrap_peers` are merged into the libp2p bootstrap list and `mesh.trusted_peers` are loaded into the mesh trust set, so saved peers reconnect and are trusted automatically.

## Tracks 16–18 — Mesh operations surface

- `pkg/rhizome/agentrpc` and `pkg/rhizome/agenttask` now have unit suites covering round-trip calls, handler errors, nonce echo, idempotency cache (peer-scoped keys, TTL, 1024-entry bound), protocol advertisement checks, and malformed-frame handling. The fixed 500 ms connection sleeps in mesh tests were replaced with `require.Eventually` on `network.IsConnectednessUp`.
- The daemon exposes remote task ops on its gateway mux (PID-token auth):
  - `GET /network/tasks?peer=<id>` — list tasks this node owns on the peer.
  - `GET /network/tasks?peer=<id>&task=<id>` — status; `&wait=<dur>` turns it into a long-poll result fetch (cap 90 s).
  - `POST /network/tasks` — submit; JSON body `{peer, agent_id, model, task, tools}`. `peer` accepts a peer id or a `/p2p/` multiaddr (dialed on demand).
  - `POST /network/tasks?action=cancel&peer=<id>&task=<id>` — cancel.
  - `GET /network/audit?tail=N` — last N entries of `mesh-audit.jsonl` (1–1000, default 50) via `mesh.ReadAuditTail`.
- The launcher proxies both under `/api/network/tasks` and `/api/network/audit`. Task reads/cancel fall back to `rhizome network task …` using the peer's saved `mesh.bootstrap_peers` address; submit and unresolved peers return 503 (daemon required). Audit falls back to reading the local file.
- Capability manifests gained `active_tasks` (non-terminal task count, signed like the rest of the manifest) and `PeerCapability`/`network status` surface it.
- `Mesh.PickPeer(agentID, op)` picks a connected, trusted peer whose signed manifest lists the agent (or `"*"`) and allows the op, preferring direct connections then fewest `active_tasks`. `PickPeerWith`/`PickPeerRankedWith` add `mesh.Requirements{Models, Skills}` filtering (any-of per class; a manifest omitting the class never matches; `RemoteCall.Requires`/`FanoutRequest.Requires` steer failover and fan-out candidates). `PickPeerWithCost`/`PickPeerRankedWithCost` add per-call spend-cap filtering + a bounded cheaper-is-better bonus (`RemoteCall.MaxCost`/`FanoutRequest.MaxCost` steer failover and fan-out the same way). `rhizome mesh route` builds on it.
- The Network dashboard gained Remote Tasks and Mesh Audit Log panels; `rhizome network audit` / `rhizome mesh audit` print the audit tail.

## Provider Protocol Refactor (v0.4.8)

- LLM providers are now driven by a protocol catalog in `pkg/providers/model_catalog.go`.
- `ModelProviderOption` carries `ProtocolFamily`, `StripModelPrefix`, `ExtraBodyDefaults`, `EmptyAPIKeyAllowed`, and construction flags.
- `pkg/providers/factory_provider.go` dispatches by `ProtocolFamily`; OpenAI-compatible providers are created with one helper instead of a per-provider `switch`.
- Anthropic Claude uses the native Messages protocol (`anthropic-messages`); the old `pkg/providers/anthropic` SDK wrapper and `pkg/providers/httpapi` facade have been removed.
- Gemini lives in its own package: `pkg/providers/gemini`.
- First-class local protocols (`ollama`, `vllm`, `lmstudio`, `litellm`) set `Local: true` and `EmptyAPIKeyAllowed: true`; the frontend shows them as "local" and allows blank API keys.
- `openai_compat.Provider` strips the leading `provider/` segment when configured (`WithStripModelPrefix`) and preserves prefixes for `openrouter` endpoints.
- When editing provider code, run `go build -tags goolm,stdjson ./...` and `go test -tags goolm,stdjson ./pkg/... ./web/...` (full `./...` includes slow `cmd/membench`).

## Windows Firewall (local dev)

Windows Defender Firewall prompts for every new `.exe` that opens a network socket. This is painful on Windows because `go test` writes each package's test binary to a random `go-build<random>` temp directory, and `NewNode` starts an mDNS service that uses UDP multicast on `224.0.0.251:5353`.

To stop the popup barrage while keeping the firewall enabled, build binaries to stable paths and run the provided PowerShell scripts as Administrator.

```powershell
# 1. Build the main binary and launcher as normal.
$env:CGO_ENABLED='0'
go build -tags goolm,stdjson -o build\rhizome.exe ./cmd/rhizome
# or: make build
# or: make build-launcher

# 2. Create firewall allow rules for every project .exe under build\ and web\build\. Run once.
.\scripts\dev-firewall-setup.ps1

# 3. Run unit tests. This compiles each package's test binary to build\tests\<pkg>.test.exe,
#    adds a rule for that exact .exe, and runs it.
.\scripts\test-windows.ps1

# 4. Run integration tests. They now build into stable build\integration-*\ paths and auto-allow.
.\scripts\integration-mesh.ps1
.\scripts\integration-swarm.ps1
```

Notes:

- `dev-firewall-setup.ps1` and `test-windows.ps1` require Administrator elevation so they can call `New-NetFirewallRule`.
- `test-windows.ps1` accepts `-Package ./pkg/rhizome/network` to run a single package; the full suite includes `cmd/membench`, which is slow.
- `make test` and raw `go test` still work and are unchanged for Linux, macOS, and CI. On Windows they may still prompt because they use the `go` toolchain's random temp directory.
- `go run` and `make dev-backend` also use a random temp binary, so for network listeners on Windows build first (`go build -o build\rhizome.exe` or `make build`) and run the resulting `.exe`.
- CI Windows runners (`.github/workflows/pr.yml`) are ephemeral and already disable the firewall; these scripts are for local dev only.
