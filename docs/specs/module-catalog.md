# Module Catalog Specification (v6)

Canonical wire format for Rhizome companion-module catalogs and the
federated index layer that distributes them. Implementors targeting
compatibility with Rhizome v0.20.0+ should treat this document as
normative; the Go types in `pkg/modules` are the reference
implementation.

## Catalog document

A catalog is a single JSON document served at `<index-url>/catalog.json`
with a detached signature at `<index-url>/catalog.json.sig` (base64
Ed25519 over the exact `catalog.json` bytes).

```json
{
  "catalog_version": 6,
  "generated_at": "2026-12-01T00:00:00Z",
  "modules": [ { "id": "llama-cpp", "…": "…" } ]
}
```

`catalog_version` is the **lowest schema version that covers the
content** — a catalog that only uses v1 fields declares `1` even when
published alongside v6 catalogs. Receivers MUST refuse versions above
their supported maximum rather than silently misread fields they cannot
honor.

### Schema versions

| Version | Adds |
|---------|------|
| v1 | `ModuleSpec` base shape, `InstallSpec`, `RunSpec`, `HealthSpec`, `ConfigField` |
| v2 | `RunSpec.init_marker`/`init_args`/`setup_args`; `InstallSpec.asset_templates` |
| v3 | `ReleasePin.signature` (minisign / cosign-blob / gpg detached signatures) |
| v4 | `ModuleSpec.protocols` — libp2p protocol bridging |
| v5 | `InstallSpec.binary_path`/`binary_paths`/`arch_aliases`/`fetch` — archive layout preservation + auxiliary digest-pinned downloads |
| v6 | `ModuleSpec.Provides` — agent-facing surface declarations |

## ModuleSpec

| Field | Type | Notes |
|-------|------|-------|
| `id` | string | `^[a-z0-9][a-z0-9-]{0,63}$`; unique across the merged view |
| `name` | string | display name |
| `description` | string | one-line summary |
| `license` | string | SPDX id preferred |
| `kind` | `daemon` \| `ondemand` \| `config` | process lifecycle |
| `platforms` | `["goos/goarch"]` | empty = all platforms |
| `install` | InstallSpec | how the artifact is obtained |
| `run` | RunSpec | launch template (daemon/ondemand) |
| `health` | HealthSpec | probe: `tcp` / `http` / `jsonrpc` |
| `config_fields` | ConfigField[] | user settings; secrets split at runtime |
| `protocols` | string[] | v4 — libp2p protocols the bridge claims |
| `bridge_actions` | string[] | v4 — non-splice bridge verbs (e.g. `peer_score`, `dht_provide`) |
| `provides` | ProvideSpec[] | v6 — agent-facing surfaces |
| `notes` | string | free text |

### InstallSpec

`method` is one of:

- `github-release` — pinned download from `repo` (`owner/name`) at a
  tag built from `tag_template` (default `v{version}`), asset named by
  `asset_template` / per-GOOS `asset_templates`. Placeholders:
  `{version}`, `{build}`, `{goos}`, `{goarch}`.
- `npm` — `npm pack <pkg>@<version>`; integrity pinned by the release's
  `npm_integrity` (`dist.integrity` verbatim). Node on PATH is a
  precondition; no ranges, no `-g`.
- `detect` — find an existing binary on PATH (adopt-an-installed).
- `config` — no binary; surfaces a configured endpoint.

`os_aliases`/`arch_aliases` map runtime names to upstream asset naming
(e.g. `{"amd64": "x64"}`). `binary_path`/`binary_paths` preserve
archive-internal layout (v5). `fetch` declares auxiliary digest-pinned
downloads (weights, models) — `url`/`sha256` per entry.

### ReleasePin

Each entry pins one installable version: `version` (+ optional `build`
asset-name component) and per-platform digests in **exactly one** map —
`sha256` or `sha512`, keyed `"goos/goarch"` → lowercase hex. A platform
absent from both cannot be installed. `signature` (v3) adds upstream
provenance (minisign/cosign-blob/gpg); the pinned digest remains the
mandatory floor — signature failure is fatal, absence is fine.

### ConfigField

`key` selects the runtime slot: `secret: true` stores under
`modules.<id>.secrets` (masked in logs/UI), otherwise under
`modules.<id>.fields`. `env` injects an env var, `arg` a `--<arg>=<v>`
flag (`flag: true` emits the bare flag for truthy values), `split`
appends whitespace-split argv verbatim. `required` gates enable/run;
`default` applies when unset.

### RunSpec / HealthSpec

`args_template` argv with `{key}` substitution (empty → arg dropped);
`env` per-process variables; `workdir` relative to the module dir;
`init_marker` + `init_args` run once on first launch; `setup_args` run
before **every** launch (idempotent config writes). Health `type`:
`tcp` connect, `http` GET 2xx, `jsonrpc` POST `method`.

## Provides registry (v6)

`provides[]` declares agent-facing surfaces. **Consumers resolve by
`type`, never by module id.** Unknown types MUST be ignored — that is
the forward-compatibility contract inside v6.

Reserved types and their required fields (enforced at catalog parse):

| Type | Required | Semantics |
|------|----------|-----------|
| `openai_compatible` | `endpoint` | OpenAI-compatible chat/completions endpoint. `endpoint` is a URL template; `{field}` placeholders resolve against effective field values (secrets excluded). `models_hint` feeds manifest advertising hints. |
| `openai_audio` | `endpoint` | OpenAI-compatible audio transcription endpoint (same template rules). |
| `acp_agent` | `agent_id`, `command` | Materializes a generated `agents.list[]` entry owned by the module. `command` is the argv template; `env`, `runtime` set process/runtime defaults. Fails closed on same-id conflict with a user-declared agent. |
| `mcp_server` | `command` | Materializes a generated `tools.mcp` stdio entry. `tools` is the tool allowlist. |

Endpoint templates may use `module://<id>` as a `base_url`-style value;
the provider layer resolves it through the module manager — a
disabled or stopped module produces an error naming the module, never
a silent fallback. `module_autostart` (opt-in, default off) controls
whether resolution may start the module.

## Indexes and federation

`module_index` config selects catalog sources:

```json
"module_index": {
  "enabled": true,
  "indexes": [
    {"name": "first-party", "url": "https://…/catalog/"},
    {"name": "community",  "url": "https://…/catalog/", "pubkey": "<base64 Ed25519>"}
  ]
}
```

- Singular `url` (no `indexes`) maps to one unnamed **first-party**
  entry verified against the baked-in release key — backward compat.
- `indexes[]` entries verify against their inline `pubkey`; empty
  pubkey means first-party release key. Third-party indexes MUST pin
  their own key inline — a remotely fetched key would inherit only TLS
  trust.
- Each index serves `catalog.json` + `catalog.json.sig` under the same
  rules as above.

### Merge semantics

The effective catalog is **embedded > indexes, first-wins on id
collisions**: the built-in catalog shadows every remote entry; among
indexes, the earliest configured index wins a duplicate `id`. Collisions
are logged, never fatal. Per-index verified catalogs cache under
`<RHIZOME_HOME>/catalog-cache/<index>/`; transport failures may serve
the last verified cache regardless of age, while signature/schema
failures refuse the index outright.

`module index list|refresh` inspects and re-pulls configured indexes.

## Conformance checklist

A catalog entry is conformant when:

1. `id` matches the grammar and is unique in the merged view.
2. `kind`/`install.method` are known values; `github-release`/`npm`
   pins cover every advertised platform.
3. Digest maps use `goos/goarch` keys with lowercase hex; a platform
   appears in exactly one of `sha256`/`sha512`.
4. `provides` entries carry their type's required fields; unknown
   provide types are permitted but ignored by consumers.
5. `catalog_version` equals the lowest version covering all fields
   used (see table above).
6. The catalog signature verifies against the index's pinned key.
