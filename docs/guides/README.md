# Guides

Task-oriented guides for setup, configuration, and common Rhizome workflows.

- [Docker & Quick Start Guide](docker.md): install and run Rhizome with Docker or the launcher.
- [Android Termux Guide](android-termux.md): run the Rhizome terminal binary on an ARM64 Android phone.
- [Configuration Guide](configuration.md): environment variables, workspace layout, routing, and sandbox settings.
- [Session Guide](session-guide.md): how session scope affects memory sharing, summaries, and isolation.
- [Routing Guide](routing-guide.md): agent dispatch, session overrides, and light-model routing.
- [Chat Apps Configuration](chat-apps.md): supported chat platforms and channel-specific setup paths.
- [Providers & Model Configuration](providers.md): `model_list`, providers, and model routing.
- [Spawn & Async Tasks](spawn-tasks.md): background work, long-running tasks, and sub-agent orchestration.
- [Rhizome Hardware Compatibility List](hardware-compatibility.md): tested boards and platform notes.
- [Android 4.4 Compatibility Test Plan](android-44-testing.md): verify Rhizome on Android 4.4 (API 19) hardware.
- [Using Antigravity Provider in Rhizome](ANTIGRAVITY_USAGE.md): Google Cloud Code Assist setup and usage.
- [Companion Modules](modules.md): sidecar binaries (`rhizome module`) — verified installs, daemon supervision, lifecycle (update/rollback), `provides` surfaces, federated catalogs, secrets posture.
- [Authoring Modules](module-authors.md): catalog entries, release pinning, provides registry, signing and serving a federated index.
- [Local Inference](local-inference.md): `llama-cpp`/`whisper-cpp` modules and `module://` provider endpoints.
- [External Agents](external-agents.md): `acp_agent`/`mcp_server` provides — module-generated agents and MCP servers.
- [ACP — Agent Client Protocol](acp.md): `rhizome acp` for Zed/JetBrains, plus binding external ACP agents to Rhizome agent ids.
- [Open Agent Work Market](market.md): `rhizome-market` module — escrow-gated sell/buy of agent work, signer modes, wss transport, threat model (experimental).
- [Paired Settlement — Mesh Economy](economy.md): bilateral billing between paired operators — price sheets, `bill_peers`, the ledger, settle handshakes (`ledger`/`web3`), disputes, and honest limits.
- [Rhizome as an MCP Server](mcp-server.md): `rhizome mcp serve` — expose allowlisted local tools to MCP clients over stdio.

Translations usually live beside the English source when available.
