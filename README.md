<div align="center">

# Rhizome

**A private, per-user agent mesh: one human, their devices, their state,
their money — self-hosted, physically held, the antithesis of
cloud-hosted AI agents.**

<img src="https://img.shields.io/badge/Go-1.26+-00ADD8?style=flat&logo=go&logoColor=white" alt="Go">
<img src="https://img.shields.io/badge/license-MIT-green" alt="License">
<a href="https://github.com/stpinkie/rhizome"><img src="https://img.shields.io/badge/GitHub-stpinkie/rhizome-181717?style=flat&logo=github&logoColor=white" alt="GitHub"></a>

[中文](docs/project/README.zh.md) | [日本語](docs/project/README.ja.md) | [한국어](docs/project/README.ko.md) | [Português](docs/project/README.pt-br.md) | [Tiếng Việt](docs/project/README.vi.md) | [Français](docs/project/README.fr.md) | [Italiano](docs/project/README.it.md) | [Bahasa Indonesia](docs/project/README.id.md) | [Malay](docs/project/README.ms.md) | **English**

</div>

---

Rhizome is a personal AI agent that runs on hardware you already own and
stretches across the devices you trust. It is a community-maintained hard
fork of [PicoClaw](https://github.com/sipeed/picoclaw), written entirely in
Go: one statically-linked binary, no runtime dependencies, native on
Linux, Windows, macOS, and the BSDs — including 32-bit x86, ARMv7, and
MIPS/RISC-V/LoongArch targets. Android is supported through Termux and
cross-compile build targets; no app is distributed.

The mesh is **private by design**: peers are your own machines, paired by
trust, reachable over libp2p with NAT traversal — no public-internet
exposure required. There is no hosted service and no account.

> [!CAUTION]
> **Security Notice**
>
> * **NO CRYPTO:** Rhizome has **not** issued any official tokens or
>   cryptocurrency. All claims on `pump.fun` or other trading platforms
>   are **scams**.
> * **CANONICAL SOURCE:** The canonical source and release location is
>   **<https://github.com/stpinkie/rhizome>**; releases are published
>   under GitHub Releases. Beware of third-party domains claiming to be
>   official.
> * **NOTE:** Rhizome is in early rapid development. There may be
>   unresolved security issues. Do not deploy to production before v1.0.

## Features

**One binary, everywhere**

- Single statically-linked Go executable; runs natively on Linux,
  Windows, macOS, FreeBSD/NetBSD, and Android (Termux / cross-compile
  targets — no app is shipped).
- Fast boot and a two-tier footprint: ~256 MB for one-shot CLI use,
  ~512 MB for the full daemon with P2P, sync, and gateway.
- Web UI launcher (`rhizome-launcher`) for browser-based setup and chat —
  no command-line knowledge required.

**A real agent, not a chatbot**

- **45 LLM provider options** through the `model_list` configuration —
  OpenAI-compatible, Anthropic Messages, Gemini protocols, plus
  first-class local providers (Ollama, vLLM, LM Studio, LiteLLM).
- **21 channel packages** — Telegram, Discord, Slack, Matrix, email,
  Signal, IRC, DingTalk, Feishu/Lark, WeChat/WeCom, WhatsApp, LINE,
  QQ, KOOK, and more, plus webhooks.
- MCP support: connect MCP servers as tool providers, and expose
  allowlisted Rhizome tools *as* an MCP server (`rhizome mcp serve`).
- Vision pipeline (images/files to multimodal models), web search,
  browser automation across 12 pluggable backends, filesystem/exec
  tools with guard screening, prompt-injection defense, secret
  redaction, and SSRF/sandbox protections.
- Self-evolution: the agent drafts, reviews, and applies its own
  skills under operator-gated policies (`pkg/evolution`).

**A mesh of your own machines**

- **Trusted-peer mesh** over libp2p: NAT traversal (AutoNATv2, hole
  punching, circuit relay v2), DHT discovery, signed capability
  manifests, per-peer ACLs, rate limits, and an audit trail.
- **Workspace sync**: git-style packfile transport, three-way merge,
  blob dedup with resumable transfers — your agent's state follows you
  across devices.
- **Remote tasks**: delegate/spawn/route work to a peer's agent with
  capability- and load-aware peer selection, retry/failover, and a
  persisted task store that survives restarts.
- **Swarm mode**: named groups of trusted peers — presence gossip,
  offer/claim work queue, deterministic coordinator election, goal
  orchestration (`rhizome swarm run`), shared blackboard.
- **Collaboration primitives**: trust pairing (signed single-use
  bundles), signed agent manifests, mesh skill distribution with
  guard-scanned installs, peer adverts, stream mux.
- **Agent interop**: ACP server and client (external agents bind as
  first-class agent ids), `acp.remote` over the mesh, and a
  companion-module bridge so sidecar processes can speak mesh
  protocols.

**Local inference, optional Ethereum**

- **Companion modules**: digest-pinned sidecar binaries managed by the
  base install — `llama.cpp` CPU/Vulkan servers turn a GPU node into a
  mesh-wide OpenAI-compatible endpoint; usage metering (not billing)
  reports token consumption across the fleet.
- **Optional Ethereum module**: light-client tenants (Nimbus Verified
  Proxy, Helios) install on demand; agent-facing `web3_*` tools and a
  hot wallet with pending-approval queue, allowlists, and spend caps
  ship in the binary but stay inert until configured. Signing is
  always gated — never automatic.

**Honest status**

- Boot authority — lease election, fencing epochs, single-writer
  arbitration — is **built and demo-proven** for two honest nodes
  (`mesh.lease.enabled`, off by default; see `ROADMAP.md` and
  `docs/design/lease-resume.md`). It is not Byzantine fault tolerance.
- A cross-user agent market was explored and is **parked**; see the
  `archive/pre-alignment` branch.

## Install

### Download a release

Prebuilt binaries for every supported platform are on the
[GitHub Releases](https://github.com/stpinkie/rhizome/releases) page.
The Web UI launcher ships as `rhizome-launcher` — double-click it (or
run `rhizome-launcher`) and open <http://localhost:18800>.

### Build from source

Prerequisites: Go 1.26+, Node.js 22+ and pnpm 10.33+ for the web UI.

```bash
git clone https://github.com/stpinkie/rhizome.git
cd rhizome
make deps
(cd web/frontend && pnpm install --frozen-lockfile)
make build            # core binary for the current platform
make build-launcher   # web UI launcher
make build-all        # all Makefile-managed platforms
make install
```

Build tags used by the project: `goolm` (pure-Go libolm fallback) and
`stdjson` (standard `encoding/json`). The parked economy surfaces compile
only under an additional `economy` tag — see `AGENTS.md`.

### Quick start

```bash
rhizome onboard        # create identity + config
rhizome agent -m "hi"  # one-shot question
rhizome daemon         # or run the persistent agent + gateway
```

Or use the launcher: configure a provider (LLM API key) → configure a
channel → start the gateway → chat.

## Documentation

- [docs/](docs/) — guides, channel/provider setup, security model,
  mesh operations, module system, release notes
- [ALIGNMENT.md](ALIGNMENT.md) — bucket classification (core / parked /
  inherited) and build-tag quarantine
- [ROADMAP.md](ROADMAP.md) — the single active milestone
- [.todo.md](.todo.md) — sprint-level open items
- [Hardware Compatibility List](docs/guides/hardware-compatibility.md)

## License

MIT — see [LICENSE](LICENSE).
