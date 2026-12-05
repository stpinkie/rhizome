# External Agents via Modules

Rhizome can bind external agent processes to agent ids two ways: by
hand in `agents.list[].acp` (see [ACP guide](acp.md)), or automatically
when a companion module declares `provides.acp_agent` (catalog schema
v6). Modules also materialize MCP servers through `provides.mcp_server`.

## `acp_agent` provides — wrapped agents

An `acp_agent` provide declares an agent id, an argv template, env, and
a runtime default. On install/enable the daemon generates an
`agents.list[]` entry owned by the module; on uninstall/disable it is
removed. The generated entry is marked — user config always wins:

- A user-declared `agents.list[]` entry with the **same agent id fails
  closed** — the module refuses to materialize rather than shadow your
  config. Rename your entry or the module's.
- `env` values may reference module `env_secrets` keys, resolved through
  the daemon's secret store at spawn time — secrets never land in
  `config.json` or the generated entry.

### `gemini-cli` — first npm-packed tenant

```bash
rhizome module install gemini-cli   # npm pack + sha512 integrity verify; needs node/npm
rhizome module set --secret gemini-cli api_key=$GEMINI_API_KEY
rhizome module enable gemini-cli    # generates the agents.list entry
```

`gemini-cli` wraps `@google/gemini-cli --acp`: install runs
`npm pack @google/gemini-cli@0.72.0`, verifies `dist.integrity`
(sha512-…), and extracts under `gemini-cli/0.72.0/`. Once enabled, the
agent id `gemini-cli` delegates like any local agent:

```bash
rhizome network delegate <peer-multiaddr> gemini-cli "summarize this repo"
```

`install.method "npm"` is pinned-only: exact version + `npm_integrity`,
no ranges, no global installs. `detect`-method modules may also declare
`acp_agent` — that adopts an agent binary already on PATH instead of
installing one.

## `mcp_server` provides — generated MCP servers

An `mcp_server` provide declares an argv template (+ optional `tools`
allowlist); the daemon generates a `tools.mcp` stdio entry owned by the
module with the same reconcile/fail-closed rules as `acp_agent`.

### `mcp-filesystem`

```bash
rhizome module install mcp-filesystem
rhizome module set mcp-filesystem serve_dir=/path/to/share
rhizome module enable mcp-filesystem
```

Wraps the official `@modelcontextprotocol/server-filesystem` via npm
pack; the generated MCP entry roots file tools at `serve_dir` (default
`{module_dir}/data`).

## Notes

- Generated entries live in `config.json` marked as module-owned;
  editing them by hand is overwritten on the next reconcile — configure
  through `module set` fields instead.
- `module://` provider endpoints (`openai_compatible`, `openai_audio`)
  are a different surface — see [local inference](local-inference.md).
- Everything above requires catalog schema v6; older catalogs simply
  don't declare `provides` and nothing materializes.
