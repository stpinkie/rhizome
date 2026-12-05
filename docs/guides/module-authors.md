# Authoring Rhizome Modules

This guide walks through publishing a companion module: writing the
catalog entry, pinning releases, declaring agent-facing `provides`
surfaces, signing the catalog, and serving a federated index. The
normative wire format is `docs/specs/module-catalog.md`; this is the
how-to.

## 1. The catalog entry

Every module is a `ModuleSpec` object inside a signed catalog's
`modules[]` array. Minimum viable entry:

```json
{
  "id": "my-tool",
  "name": "My Tool",
  "description": "Does the thing.",
  "license": "MIT",
  "kind": "daemon",
  "platforms": ["linux/amd64", "linux/arm64"],
  "install": {
    "method": "github-release",
    "repo": "you/my-tool",
    "releases": [
      {
        "version": "1.2.0",
        "sha256": {
          "linux/amd64": "<hex>",
          "linux/arm64": "<hex>"
        }
      }
    ]
  },
  "run": {
    "args_template": ["serve", "--port", "{port}"]
  },
  "health": {
    "type": "tcp",
    "target": "127.0.0.1:{port}"
  },
  "config_fields": [
    {"key": "port", "label": "Port", "default": "8080"},
    {"key": "api_key", "label": "API key", "secret": true, "env": "MY_TOOL_API_KEY"}
  ]
}
```

Rules of thumb:

- **Pin, don't range.** Every installable version is an explicit
  `ReleasePin` with per-platform digests. There is no `latest` floating
  resolution against upstream — `latest` only selects the newest pin.
- **One digest map per platform.** A `goos/goarch` key lives in exactly
  one of `sha256`/`sha512` (match whatever the upstream publishes).
- **Secrets stay secrets.** `config_fields[].secret: true` routes the
  value to `modules.<id>.secrets` and masks it in logs/UI; `env`/`arg`
  templates still substitute it into the process environment/argv.
- **`{key}` substitution** appears in `args_template`, `run.env`,
  `health.target`, `provides[].endpoint`, and `install` URL templates.
  Empty values drop the arg (for `args_template` entries).

## 2. Install methods

| Method | When | Pinning |
|--------|------|---------|
| `github-release` | Upstream publishes versioned archives | `repo` + `releases[].sha256/sha512` per platform |
| `npm` | Upstream is an npm package | `releases[].npm_integrity` = `dist.integrity` verbatim |
| `detect` | Module wraps an already-installed binary | none — PATH lookup |
| `config` | No local process; a configured endpoint | n/a |

For `github-release`, `asset_template` placeholders are `{version}`,
`{build}`, `{goos}`, `{goarch}`; `os_aliases`/`arch_aliases` reconcile
upstream naming (`amd64`→`x64`, `darwin`→`macos`). Per-GOOS
`asset_templates` handle archives that differ by OS (e.g. `.zip` on
Windows, `.tar.gz` elsewhere). `binary_path` preserves a nested
layout inside the archive when the binary isn't at the root.

For `npm`, `install.repo` is unused — the package name/version come
from the pin; `npm pack` output is verified against `npm_integrity`
before extraction under `<id>/<version>/`. Requires Node on PATH.

`fetch` entries download auxiliary digest-pinned artifacts (model
weights, etc.) alongside the binary — each with `url` + `sha256`.

## 3. Declaring `provides` (catalog v6)

`provides[]` is how a module becomes agent-facing. Consumers resolve
**by type, never by module id** — pick a reserved type:

```json
"provides": [
  {
    "type": "openai_compatible",
    "endpoint": "http://127.0.0.1:{port}/v1",
    "models_hint": ["my-model"]
  },
  {
    "type": "acp_agent",
    "agent_id": "my-agent",
    "command": ["{module_dir}/bin/agent", "--acp"],
    "runtime": "exec"
  },
  {
    "type": "mcp_server",
    "command": ["npx", "-y", "@you/my-mcp@1.2.0"],
    "tools": ["search", "fetch"]
  }
]
```

| Type | Required fields | Effect |
|------|-----------------|--------|
| `openai_compatible` | `endpoint` | LLM `api_base` resolvable via `module://<id>` |
| `openai_audio` | `endpoint` | ASR transcription endpoint via `module://<id>` |
| `acp_agent` | `agent_id`, `command` | generated `agents.list[]` entry owned by the module |
| `mcp_server` | `command` | generated `tools.mcp` stdio server |

Unknown `type` values are **ignored** by current builds — that's the
forward-compatibility contract; never rely on an unknown type doing
anything.

### `module://` resolution

Any `base_url`-style config accepts `module://<id>` (or
`module://<id>/<provide-type>` when a module serves several types).
Resolution rules:

- The module must be **installed and enabled**; a disabled or stopped
  module is an error naming the module — never a silent fallback.
- `module_autostart` (default **off**) controls whether resolution may
  start the module on demand. With it off, `module://` requires the
  module already running.
- Endpoint `{field}` templates resolve against effective field values
  — catalog defaults + user config; secrets are excluded from endpoint
  URLs.

### Generated surfaces and ownership

`acp_agent` and `mcp_server` provides **materialize config entries**
the daemon owns: a generated `agents.list[]` / `tools.mcp` entry keyed
to the module. Rules:

- Entries are marked generated; the module reconciles them on
  install/enable/config-change and removes them on uninstall/disable.
- A user-declared entry with the same `agent_id`/server name **fails
  closed** — the module refuses rather than shadow user config.
- `acp_agent` supports `detect`-method modules too (adopt an
  installed agent binary).

## 4. Signing and publishing a catalog

A catalog is only useful if receivers trust it. The trust chain:

1. **Embedded catalog** — compiled into the binary; trust root, no
   signature needed.
2. **First-party remote** — signed with the release key; operators
   enable via `module_index.url` (singular) or an `indexes[]` entry
   with empty `pubkey`.
3. **Third-party index** — the operator pins YOUR public key inline:

```json
"module_index": {
  "enabled": true,
  "indexes": [
    {"name": "acme", "url": "https://acme.example/catalog/",
     "pubkey": "<your base64 Ed25519 public key>"}
  ]
}
```

Signing mechanics are in `docs/operations/module-catalog-signing.md`;
the signature covers the **exact bytes** of `catalog.json` — sign the
serialized document, not a re-serialization. Set `catalog_version` to
the lowest version covering your fields (see the spec's table).

### Serving the index

Serve two static files at your index URL:

- `catalog.json` — the envelope document
- `catalog.json.sig` — base64 detached Ed25519 signature

Receivers cache verified catalogs per index and serve the last
verified copy on transport failure; signature failures refuse the
index outright.

## 5. Federation merge semantics

The effective catalog is:

1. **Embedded entries win** every `id` collision — remote catalogs
   can never shadow the trust-rooted set.
2. **First index wins** among remotes, in configured order; collisions
   are logged.
3. `module list` reports each entry's `source`
   (`embedded`/`index:<name>`); `module index list|refresh` inspects
   and re-pulls indexes.

Keep `id`s globally unique across indexes you don't control — a
collision means your entry is silently shadowed.

## 6. Conformance checklist

Before publishing, verify your catalog:

- [ ] `id` grammar `^[a-z0-9][a-z0-9-]{0,63}$`, unique in merged view
- [ ] Every advertised platform has a digest in exactly one map
- [ ] `install.method` known; `npm` pins carry `npm_integrity`
- [ ] `provides` entries carry required fields; no reliance on unknown types
- [ ] `catalog_version` = lowest covering version
- [ ] Signature verifies over exact `catalog.json` bytes against the pinned key
- [ ] Secrets only via `config_fields[].secret`; no secrets in URLs/args templates that get logged

The in-repo conformance test (`pkg/modules/provides_conformance_test.go`)
exercises the reserved provide-types against these rules.
