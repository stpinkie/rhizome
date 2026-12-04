# Upstream Issue Triage

Rhizome is a hard fork of [PicoClaw](https://github.com/sipeed/picoclaw) and has
no GitHub issue tracker of its own — issues are disabled on
`stpinkie/rhizome`, and work is tracked in `.todo.md`. The upstream tracker,
however, contains reports filed against code that Rhizome inherited. This
document records the triage of those issues: which still apply to Rhizome,
which were already shipped here, and which are out of scope.

Issue numbers below refer to `sipeed/picoclaw` issues. Links of the form
`stpinkie/rhizome/issues/NNN` in `ROADMAP.md` are rebrand-rewrites of these
upstream numbers and do not resolve to a live Rhizome tracker.

## v0.19.0 Track 159 sweep (2026-12-04)

**Sync point**: upstream `main` tip is still `bbf6893c` (2026-08-19) —
`git rev-list bbf6893c..upstream/main` returns 0 and `upstream/main` is an
ancestor of `main`. **No new upstream commits to cherry-pick**; upstream
merges remain dormant (latest merged PR is still #3286, 2026-07-23).

**Picked**: none — nothing to pick.

**New issues filed since the last sweep** (2026-10-07 → 2026-12-04):

| Item | What | Verdict |
|---|---|---|
| Issue #3480 | Guards cover less than docs suggest: MCP tools ignore `restrict_to_workspace`; isolation doesn't wrap `edit_file`/`append_file`; exec deny patterns match raw text so `t'o'uch` bypasses `\btouch\b` | **Applies — security** — verified same code paths: `MCPTool.Execute` passes model args to `CallTool` unchanged (`pkg/tools/integration/mcp_tool.go`); deny patterns match the raw command before shell processing (`pkg/tools/shell.go` `guardCommand`); file tools run in-process outside `pkg/isolation`. Partial mitigation: Rhizome's `extractAllowedPathRoot`/`isWithinAllowedRoot` hardening narrows the unanchored-regex allow-path case. Port candidate for a security track |
| Issue #3479 | Workspace/path checks can be left: allow-path siblings, symlinked dir + not-yet-existing target, dir-swap race, `.git` pointer | **Applies — security (partial)** — `resolvePathAgainstExistingAncestor` + allowed-root prefix matching mitigate the sibling-regex case; the `EvalSymlinks`-error-ignored path in `pkg/tools/shell.go` and the swap race remain open. Verify each repro against our tree before fixing |
| Issue #3477 | Telegram attachment download bypasses `settings.proxy` (direct connect, hangs where only a proxy reaches Telegram) | **Applies** — verified: `downloadFileWithInfo` calls `utils.DownloadFile` without `ProxyURL`; the proxy only reaches the telego client (`pkg/channels/telegram/telegram.go`). Small fix — pass the configured proxy into `DownloadOptions` |
| Issue #3472 | QQ channel fails 11241 "Authorization header format error" — botgo v0.2.1 + resty v2.17.1 mismatch (botgo expects resty v2.6.0 semantics) | **Applies** — `go.mod` carries the same combo (`botgo v0.2.1`, `resty/v2 v2.17.1` indirect); `pkg/channels/qq` inherited. Fix is dependency-level (resty pin/downgrade or botgo bump) — fold into next dep refresh |
| Issue #3481 | Feature: exact-name calls to deferred MCP tools | **Verify** — deferred-tool concept needs checking against our MCP surface |
| Issue #3470 / PR #3471 | Feature: LLMTR OpenAI-compatible provider | Deferred — feature, sign-off batch |
| Issue #3484 | Feature: AI/ML API as named OpenAI-compatible provider | Deferred — feature |
| Issue #3475 | Web chat typing lag/stutter | **Verify** — our chat path diverged (WebSocket); low priority |
| Issue #3445 | Smart routing can burn tokens on lightweight models (closed upstream 2026-11-03) | Closed upstream — check whether a fix shipped; our routing code diverged |

**Closed issues since the last sweep** (spot-checked against our tree):

| Item | What | Verdict |
|---|---|---|
| Issue #3423 / PR #3442 | Cron `lastStatus` always `ok` even on failure | **Already shipped here** — `pkg/cron/service.go` sets `LastStatus = "error"` + `LastError` on failure |
| Issue #3456 | Failed approval-hook re-init during reload leaves tools ungated | **Verify** — `pkg/agent/hooks.go` reload path is inherited; security-relevant, check before next release |
| Issue #3422 | Telegram long-poll HTTP client has no timeouts | **Verify** — telegram channel inherited; check our client timeouts |
| Issue #3426 / PR #3443 | Telegram MarkdownV2 doesn't escape link labels/blockquote | **Verify** — same channel code; small fix if unported |
| Issue #3468 | MCP init failure hangs the agent loop | **Verify** — MCP surface shared; check our init path |
| Issues #3462, #3461, #3453, #3439, #3449, #3451, #3450, #3420, #3427 | Skills install dedup, gateway start via web, hot-reload notice, launcher `-public` crash loop, Android/API-19 items, Plazmi proposal | Closed upstream — spot-check only if symptoms recur; web/launcher halves diverged post-fork |

**New open PRs since the last sweep**:

| Item | What | Verdict |
|---|---|---|
| PR #3483 | `fix(web)`: keep DuckDuckGo snippets with their results | **Port candidate** — `pkg/tools/integration/web.go` carries the same DDG scrape loop; small, self-contained |
| PR #3482 | `fix(telegram)`: stop orphaned feedback, honor flood cooldowns | **Watch/port candidate** — touches `pkg/channels/telegram` + shared `pkg/channels` files we share; check divergence before porting |
| PR #3476 | `fix(web)`: isolate chat draft updates from message rendering | **Verify** — web frontend diverged; check if our chat-composer has the same render coupling |
| PR #3478 | `fix(i18n)`: pt-BR device-code labels | Not applicable — upstream i18n files diverged |
| PR #3473 / #3474 | Dependabot: aws-sdk-go-v2, azcore bumps | Evaluate with next dependency refresh |

**Watch list** (carried, statuses re-verified this sweep):

| Item | State 2026-12-04 |
|---|---|
| PR #3381 (OpenAI → Responses API) | Still **open**, unmerged — keep waiting; an unmerged wire-protocol switch stays unportable |
| `dingtalk-stream-sdk-go` fix for #3382 | Still **blocked** — restore posture unchanged |
| PR #3412 (turn-failure notice) | Still **open** — ported adapted in Track 112; drop from watch if upstream merges |
| PR #3410 (steering-queue feedback) | Still **open** — held pending upstream merge |
| PR #3371 (opencode-go) | Still open — ported adapted in Track 108; keep watching for follow-ups |
| Feature-PR sign-off batch | #3370 (Keenable), #3259, #3222 (deltachat), #1951 still open; add #3470/#3471 (LLMTR), #3484 (AI/ML API); #3354/#3368/#3393/#3396 dispositions carry from Track 148 |
| Issues #3394/#3407/#3408 | Still open — Verify verdicts carry |
| New watch entries | #3480, #3479 (security — port candidates), #3477 (small applicable fix), #3472 (dep-level fix), #3456 (security verify) |

## v0.17.0 Track 137 sweep (2026-10-07)

**Sync point**: upstream `main` tip is still `bbf6893c` (2026-08-19) —
`git rev-list bbf6893c..upstream/main` returns 0. **No new upstream commits
to cherry-pick**; upstream merges remain dormant (latest merged PR is still
#3286, 2026-07-23).

**Picked**: none — nothing to pick.

**New items since the Track 123 sweep** (2026-10-06 → 2026-10-07):

| Item | What | Verdict |
|---|---|---|
| Issue #3417 | "[Notice] Active Fork & Continued Maintenance" — community post pointing users at `afjcjsbx/picoclaw` as a maintained fork | **Not applicable** — meta notice, not a defect; no Rhizome action (we are our own maintained fork) |
| PR #3418 | `ci: enforce shared devops gates` — opened and closed unmerged 2026-10-07 | **Not applicable** — CI plumbing; our workflow layout diverged entirely post-fork |

**Watch list** (carried, statuses re-verified this sweep):

| Item | State 2026-10-07 |
|---|---|
| PR #3381 (OpenAI → Responses API) | Still **open**, unmerged — keep waiting; an unmerged wire-protocol switch stays unportable |
| `dingtalk-stream-sdk-go` fix for #3382 | Still **blocked** — latest tag remains `v0.9.2-beta.1` (pre-release, 2026-07-30); issue #3382 closed upstream as stale (NOT_PLANNED), not fixed — restore posture unchanged |
| PR #3412 (turn-failure notice) | Still **open** — ported adapted in Track 112; drop from watch if upstream merges |
| PR #3410 (steering-queue feedback) | Still **open** — held pending upstream merge (Track 112 decision); issue #3408 stays upgraded-Watch with it |
| PR #3371 (opencode-go) | Still open — ported adapted in Track 108; keep watching for follow-ups |
| Feature-PR sign-off batch | #3370, #3259, #3222, #1951, #3411, #3413, #3414, #3416 still open — queued v0.20.0+ (Track 170 scope); #3354/#3368 closed unmerged — dropped; add candidates #3393 (Cheaper Inference provider) and #3396 (OneBot reaction toggle, covers deferred issue #3395) |
| Issue #3404 (reliability wave) | Open; linked fix PRs #3399–#3403 all closed unmerged — four ported in Track 123 (#3400 duplicates our shipped #3373 fix) |
| Issues #3394/#3407/#3408/#3409 | Still open — Verify/NA verdicts carry (QQ API drift; web ghost-session; web busy-queue drop; no scheduling primitive) |

## v0.16.0 Track 123 sweep (2026-10-06)

**Sync point**: upstream `main` tip is still `bbf6893c` (2026-08-19) —
`git rev-list bbf6893c..upstream/main` returns 0. **No new upstream commits
to cherry-pick**; upstream merges remain dormant (latest merged PR is still
#3286, 2026-07-23). Note: the Track 112 section was written on
`devin/track-112-upstream-sweep` (PR #68), a sibling branch off `main` —
this sweep's record continues on the release line.

**Picked** (all four were closed-unmerged fix PRs under tracking issue
#3404 "reliability fixes wave 1"; ported adapted, same posture as the
Track 112 port of #3412):

| Item | What | Action |
|---|---|---|
| PR #3402 | Context managers resolved `GetDefaultAgent()` instead of the session's owning agent — routed agents' sessions assembled empty context; seahorse bootstrap imported only the default agent's store | Ported — `agentForSession` at all three `context_legacy.go` sites; seahorse bootstrap iterates every registered agent's store; `bootstrapSession` takes the store as a param |
| PR #3401 | `Manager.Reload` ran channel register/unregister in a detached goroutine racing `initChannels`, plus nil-channel derefs when a factory failed | Ported — `asyncTask` carries its ctx; removals go through new `removeChannelLocked` before `initChannels`; HTTP handler registration is synchronous; the deferred `RegisterChannel` re-write is gone |
| PR #3403 | Async tool results always routed to the default agent's main session — cross-chat mixing + parallel-turn races | Ported — `turnState.originSessionKey` walks to the root turn; follow-ups carry `SessionKey`; `processSystemMessage` resolves the named session/agent and claims the session (busy → steering enqueue) |
| PR #3399 | Updater arch match was substring-based (`"arm"` ⊂ `"arm64"`) and scanned assets before aliases — wrong asset picked for 32-bit ARM | Ported — suffix-aware `assetMatchesArch`, alias-preference loop order, GOARM-aware `arm` aliases via `debug.ReadBuildInfo`; `i386` synonyms added |

**New issues filed since the last sweep** (2026-09-30 → 2026-10-06):

| Item | What | Verdict |
|---|---|---|
| Issue #3415 | Feature: reverse-proxy/nginx support behind the gateway | Deferred — feature, not a fix |
## v0.15.0 Track 112 sweep (2026-10-06)

**Sync point**: upstream `main` tip is still `bbf6893c` (2026-08-19) —
`git rev-list bbf6893c..upstream/main` returns 0. **No new upstream commits
to cherry-pick**; upstream merges remain dormant (latest merged PR is #3286,
2026-07-23). All activity since the Track-148 sweep lives in open PRs and
issues.

**Ported adapted** (open fix PR applied to shared code — the #3378 precedent):

| Item | What | Action |
|---|---|---|
| PR #3412 | `fix(agent)`: a dead turn's error notice never reached the user — suppressed by the `message` tool's already-sent heuristic, killed by the already-canceled teardown context, and `PublishOutbound` errors discarded silently | **Ported adapted** — `publishTurnFailureNotice` + `publishResponse` options (`skipMessageToolSuppression`, `surviveCanceledContext`) in `pkg/agent/agent_outbound.go`; panic-path notice in `agent.go`; `constants.IsInternalChannel` skip; 10 s bounded publish + warn-on-failure; `agent_outbound_test.go` ports the 10-case suite |

**Held — applicable fix, upstream in flight**:

| Item | What | Verdict |
|---|---|---|
| PR #3410 | `fix(pico/web)`: steering-queue feedback — queued/dropped inbound messages surfaced via `agent.interrupt.received` attrs (`steering_result`, `queue_depth`) | **Watch** — backend half touches shared code (`pkg/agent/steering.go`, `pkg/channels/pico`, `pkg/channels/runtime_events.go`); the web half diverged post-fork (our chat path is WebSocket-based). Part of the #3404 reliability wave still in flight — port adapted when upstream settles or the wave lands |
| Issue #3408 | The queued-message silent-drop issue Track 148 marked *Verify* | Upgraded: a real fix exists upstream (PR #3410) — applicability confirmed for `pkg/channels/pico` + `pkg/agent` steering queue; held with the PR above |
| Issue #3407 | Ghost session while the model is still thinking | Still **Verify** — no upstream fix has appeared; our session handling diverged |

**New issues filed since the last sweep** (2026-09-30 → 2026-10-06; #3409
filed 2026-09-29 inside Track 148's window but absent from its table):

| Item | What | Verdict |
|---|---|---|
| Issue #3409 | `ScheduleWakeup` used as a wait mechanism fires an unwanted autonomous-loop tick | **Not applicable** — no wakeup/scheduling or autonomous-loop primitive exists in Rhizome (verified: nothing under `pkg/` matches) |
| Issue #3415 | Reverse-proxy subpath mounting (nginx `/pico`) | **Deferred** — feature request, not a fix |

**New open PRs since the last sweep** (feature PRs — sign-off batch
candidates; none are fixes to port):

| Item | What | Verdict |
|---|---|---|
| PR #3416 | Sendblue iMessage/SMS channel | Feature — sign-off batch |
| PR #3414 | Wall-clock turn time budget | Feature — sign-off batch |
| PR #3413 | Web global multi-channel session sidebar | Feature — sign-off batch |
| PR #3411 | Honest state-driven working indicator (answers #3406) | Feature — sign-off batch |

**Watch list** (carried, statuses re-verified this sweep):

| Item | State 2026-10-06 |
|---|---|
| PR #3381 (OpenAI → Responses API) | Still **open**, unmerged — keep waiting |
| `dingtalk-stream-sdk-go` fix for #3382 | Still **blocked** — latest tag remains `v0.9.2-beta.1`; upstream closed #3382 as stale (NOT_PLANNED), not fixed — restore posture unchanged |
| PR #3412 (turn-failure notice) | Still **open** — ported adapted in Track 112; drop from watch if upstream merges |
| PR #3410 (steering-queue feedback) | Still **open** — held pending upstream merge (Track 112 decision) |
| PR #3371 (opencode-go) | Still open — ported adapted in Track 108; keep watching for follow-ups |
| Feature-PR sign-off batch | #3370, #3259, #3222, #1951 still open — queued v0.20.0+; **#3354 and #3368 closed unmerged** — dropped from the batch |
| Issues #3404 | Open; its linked fix PRs #3399–#3403 all closed unmerged — four ported this sweep (#3400 duplicates our shipped #3373 fix) |
| Issues #3394/#3407/#3408 | Still open — Verify verdicts carry (QQ API drift; web ghost-session; web busy-queue drop) |

## v0.18.0 Track 148 sweep (2026-09-30)

**Sync point**: upstream `main` tip is still `bbf6893c` (2026-08-19) —
`git rev-list bbf6893c..upstream/main` returns 0. **No new upstream commits
to cherry-pick**; upstream merges are dormant (latest merged PR is #3286,
2026-07-23). This is the first executed sweep since Track 108 — the
v0.15.0–v0.17.0 sweeps were planned but their sprints have not run.

**Picked**: none — nothing to pick.

**New issues filed since the last sweep** (2026-09-25 → 2026-09-30):

| Item | What | Verdict |
|---|---|---|
| Issue #3408 | Web UI queues sends while the agent is busy, then silently drops them when the queue fills; asks for a queue/events surface | **Verify** — Rhizome's chat path is WebSocket-based (`web/frontend/src/features/chat/websocket.ts`) and diverged post-fork; no `queuedMessages`/`sendQueue` surface found, but busy-turn drop behavior is unconfirmed |
| Issue #3407 | Web UI session vanishes from the list while the model is still thinking ("ghost session") | **Verify** — same caveat: rewritten web session handling; not confirmed applicable |
| Issue #3404 | "Reliability fixes with reproducers (wave 1)" tracking issue | **Watch** — check for linked fix PRs next sweep; port applicable reproducer fixes |
| Issue #3394 | QQ channel: upstream reports QQ's API drifted and the channel no longer works | **Verify** — `pkg/channels/qq` is inherited code; check against current QQ bot API before next release |
| Issue #3406 | Feature: clearer working indicator, session archiving | Deferred — feature, not a fix |
| Issue #3397 | Feature: Tsubasa OpenAI-compatible provider preset | Deferred — `openai-compatible` preset already covers the mechanism |
| Issue #3395 | Feature: OneBot `reaction_enabled` setting | Deferred — feature, not a fix |
| Issue #3398 | Fork maintenance notice | Not applicable — informational |
| Issue #3405 | Private vulnerability reporting request | Not applicable — upstream repo process, not Rhizome code |
| Issue #3392 | CLAassistant signature detection | Not applicable — upstream CI plumbing |

**Watch list** (carried, statuses re-verified this sweep):

| Item | State 2026-09-30 |
|---|---|
| PR #3381 (OpenAI → Responses API) | Still **open**, unmerged — keep waiting; an unmerged wire-protocol switch stays unportable |
| `dingtalk-stream-sdk-go` fix for #3382 | Still **blocked** — latest tag remains `v0.9.2-beta.1` (unverifiable beta); issue #3382 open; restore waits on a stable release |
| PR #3371 (opencode-go) | Still open — ported adapted in Track 108; keep watching for follow-ups |
| Feature-PR sign-off batch (#3370, #3354, #3368, #3259, #3222, #1951) | All still open — batch stays queued v0.20.0+ |
| Issues #3404/#3394/#3407/#3408 | New watch entries — see verdicts above |

## v0.14.0 Track 108 sweep (2026-09-25)

**Sync point**: upstream `main` tip is still `bbf6893c` (2026-08-19) — the GitHub
compare API reports `ahead_by: 0` for `bbf6893c...main`. There are **no new
upstream commits** to cherry-pick; all upstream activity since the sync lives in
open PRs and issues. The next sweep can start from this state.

**Picked**:

| Item | What | Action |
|---|---|---|
| PR #3378 | `RefreshAccessToken` sent hardcoded `openid profile email` instead of `cfg.Scopes` | Ported — `pkg/auth/oauth.go` now sends `cfg.Scopes`; `TestRefreshAccessToken` asserts the configured scope reaches the wire |

**Removed**:

| Item | What | Action |
|---|---|---|
| Issue #3382 | DingTalk channel panics with `send on closed channel` inside `dingtalk-stream-sdk-go v0.9.1`'s own `processLoop` goroutine — unrecoverable from Rhizome's `Start()`; only candidate fix is the unverifiable `v0.9.2-beta.1` | DingTalk channel implementation removed pending a stable upstream SDK fix. `ChannelDingTalk`/`DingTalkSettings` stay registered so existing `channel_list.dingtalk` configs still validate; `pkg/channels/dingtalk` is a stub whose factory fails with a clear error. Implementation + `dingtalk-stream-sdk-go` dep + UI pickers + docs deleted |

**Already shipped / not applicable / out of scope** (verified against our tree):

| Item | Verdict |
|---|---|
| PR #3353 (bound tool-feedback animations) | Already shipped v0.9.0 — `ChannelToolFeedbackMaxDuration` + consecutive-error abort + per-edit timeout |
| PR #3347 (laggy web UI) | Already shipped v0.9.0 — `React.memo` on the same chat components |
| PR #3376 (deltachat `RegisterChannelSettings`) | Not applicable — `ChannelDeltaChat` is already in our static `channelSettingsFactory` (`config_channel.go`) |
| Issue #3391 (pico multi-line input split) | Out of scope — lives in the upstream pico mobile-TUI *client* app, not this repo |
| Dependabot PRs #3385–#3389 | No action — Rhizome's own `.github/dependabot.yml` proposes the same bumps |

**Watch list** (revisit next sweep):

| Item | Trigger |
|---|---|
| PR #3381 (switch OpenAI provider to Responses API) | Port only after upstream merges — unmerged default-path wire-protocol switch we cannot verify against the live API |
| `dingtalk-stream-sdk-go` ≥ stable release fixing #3382 | Restore the DingTalk channel (config type retained, so restoration is a re-add of `pkg/channels/dingtalk` impl + dep + UI/docs) |
| PR #3371 (opencode-go provider) | Ported this track (adapted — see Track 108 notes); track upstream for follow-ups |
| Feature PRs #3370 (Keenable search), #3354 (IRCv3 multiline), #3368/#3259 (docs), #3222 (deltachat refactor), #1951 (scripts) | Fixes-only policy — flagged for future sign-off |

## Fixed in this release (v0.9.0)

| Issue | Defect | Fix |
|---|---|---|
| #3373 | `SaveConfig` dropped every `api_key` after the first on a load→save round trip (credential loss, incl. via `rhizome onboard`) | `collapseMultiKeyModels` folds expanded `__key_i` virtual entries back into their primary before save; orphaned virtuals demote rather than drop |
| #3374 | `initSensitiveCache` lazy-init race returned a nil `*strings.Replacer` → panic in `FilterSensitiveData` under concurrent turns | Guarded first-use initialization; `SensitiveDataReplacer()` can no longer return nil |
| #3343 | Telegram tool-feedback animator could edit a message forever after a failed turn | `Channel.ToolFeedbackMaxDuration` bound (default 10m) + consecutive-edit-error abort + self-detach on exit |
| #3365, #3349 | QQ channel 401 — botgo v0.2.1 + resty ≥2.17 emits `Authorization: Bearer` instead of `QQBot` | botgo `RegisterReqFilter` hook rewrites the scheme on outbound requests (`pkg/channels/qq/auth_filter.go`) |
| #3351 | Session compaction physically deleted original history (`rewriteJSONL` overwrite) | Active history is archived before every rewrite (`SetHistory`, `Compact`, `TruncateHistory`) in `pkg/memory/jsonl.go` |
| #3350, #3281 | Web chat input lag — composer `input` state lived in `ChatPage`, re-rendering the whole history per keystroke | Draft state moved into `ChatComposer`; `AssistantMessage`/`UserMessage` wrapped in `React.memo` |
| #3355 | `channel_list.<name>.<setting>` flat keys rejected by strict unknown-field validation and silently dropped | `Channel.UnmarshalJSON`/`UnmarshalYAML` fold non-base keys into `Settings` (nested `settings` wins); diagnostics exempt flat channel keys |

## Feature requests — folded into v0.9.0 tracks

| Issue | Ask | Track |
|---|---|---|
| #348 | Attachment support | Track 55 — `SendMedia` coverage for whatsapp/whatsapp_native/vk/dingtalk + inbound audit |
| #350 | Interactive CLI onboarding wizard | Track 56 — guided `rhizome onboard` + web `/setup` |
| #294 | Multi-agent shared context | Track 57 — swarm blackboard |
| #296 | Consistent agent identity (AIEOS) | Track 58 — signed agent manifests |
| #3369 | `x-opencode-session` header for OpenCode Go | Track 59 — opt-in session-header mapping |
| #3366 | Named "OpenAI compatible" provider | Track 59 — provider preset |
| #3287 | IRC long-message handling | Track 59 — message splitting |

## Already shipped in Rhizome (no action)

| Issue | Shipped as |
|---|---|
| #293 (browser automation) | `pkg/browser` + `browser_*` tools (v0.7.1, CDP in v0.8.0) |
| #284 (swarm mode) | `pkg/rhizome/swarm` (v0.7.0) |
| #295 (model routing) | `pkg/routing` |
| #806 (web UI) | Launcher dashboard |

## Out of scope / blocked

| Issue | Reason |
|---|---|
| #3377 | `picoclaw.io` TLS certificate — upstream's domain infrastructure, not Rhizome code |
| #463 | Logo/branding — no art pipeline |
| #292 | Android automation — no test hardware |
| #2181 | Lichee RV / Nezha CM support — hardware portability question |
| #346 | Memory footprint — deferred, not a defect |
| #772, #988 | Roadmap/refactor meta issues — superseded by `.todo.md` tracks |

## v0.20.0 Track 170 sweep (2026-12-04)

**Sync point**: upstream `main` tip still `bbf6893c` — `main..upstream/main`
is empty; **no cherry-picks**. Upstream merges remain dormant.

**Picked**: PR #3483 (`fix(web)`: keep DuckDuckGo snippets with their
results) — ported verbatim; `extractResults` in `pkg/tools/integration/web.go`
carried the identical index-misaligned snippet bug. Regression test
`web_ddg_snippet_test.go` included.

**Corrections to Track 159 verdicts**:

| Item | Correction |
|---|---|
| Issue #3472 (QQ 11241, botgo+resty) | **Already fixed here** — `pkg/channels/qq/auth_filter.go` rewrites the Authorization scheme on outbound requests (shipped for #3365); resty stays at v2.17.1 by design, no dep change needed |
| PR #3476 (web draft isolation) | **Already shipped equivalent** — `ChatComposer` owns draft state since the v0.9.0 #3350 fix; typing re-renders only the composer |
| Issue #3475 (web chat lag) | Largely covered by the same composer isolation + `React.memo` message components; residual lag reports → watch |

**Feature-PR sign-off batch dispositions**:

| Item | Disposition |
|---|---|
| PR #3370 (Keenable search provider) | **Drop** — closed unmerged upstream; third-party search provider, fixes-only policy |
| PR #3222 (deltachat refactor) | **Drop** — closed unmerged; our channel code diverged |
| PR #1951 (install scripts move) | **Skip** — our scripts/ layout and install docs differ; +1229 LOC of upstream-doc scripts |
| PR #3259 (description/parallelization) | **Skip** — repo-description text, not code |
| PR #3471 / issue #3470 (LLMTR provider) | **Defer** — open feature PR; provider presets are cheap to add later, sign-off not urgent |
| PR #3485 (MiniMax-M4 direct provider) | **Defer** — same class; model-id additions ride provider presets |
| Issue #3484 (AI/ML API provider) | **Defer** — feature request, same class |
| Issue #3481 (deferred MCP exact-name calls) | **Defer** — verify deferred-tool concept against our MCP surface first |
| PR #3478 (pt-BR i18n labels) | **Skip** — upstream i18n files diverged (carried verdict) |
| PR #3482 (telegram orphaned feedback + flood cooldowns) | **Defer — port candidate** — real incident class (14h `retry_after` stall); unmerged +728/-74, needs divergence check before porting; watch for upstream merge |
| PR #3473 / #3474 (dependabot aws/azure) | **No action** — Rhizome's own dependabot proposes equivalent bumps |

**Watch list updates**: #3482 promoted to watch (port on upstream merge or
next security pass); #3480/#3479/#3477 security items carry unchanged;
#3456 (approval-hook re-init) still needs the verify pass.
