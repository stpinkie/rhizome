# Agent Manifest Specification (v1)

Canonical wire format for Rhizome agent identity manifests — the AIEOS
interoperability artifact. Implementors targeting compatibility with
Rhizome v0.19.0+ should treat this document as normative; the Go types in
`pkg/rhizome/agentmanifest` are the reference implementation.

## Transport

Manifests do not travel standalone. A node embeds one
`agent_manifests[]` entry per agent inside its **capability announce**
(`/rhizome/caps/1.0.0`), alongside `agent_revocations[]` tombstones and
`attestations[]` receipts. The outer capability is itself signed; every
embedded manifest is *also* independently signed and must verify against
the announce sender's Ed25519 key.

## Document

```json
{
  "agent_id": "main",
  "name": "Main",
  "persona": "sha256:…",
  "models": ["llama3"],
  "skills": ["web-search"],
  "evolved_skills": {"count": 2, "digest": "sha256:…"},
  "claims": {"sandbox": "sandbox-exec", "tools": "fs,web"},
  "revision": 3,
  "expires_at": "2026-11-27T12:00:00Z",
  "supersedes": "sha256:…",
  "manifest_version": 1,
  "peer_id": "12D3Koo…",
  "issued_at": "2026-11-26T12:00:00Z",
  "signature": "base64…"
}
```

Field semantics:

- `agent_id` — `[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}`.
- `claims` — posture assertions, emit-when-set. **v1 reserved keys**:
  `tools` (comma-separated registered tool names), `sandbox`
  (`none|subprocess|sandbox-exec`), `evolution`
  (`off|observe|draft|apply`), `policy_digest` (sha256 of the node's
  dispatch policy). Unknown keys MUST pass through; receivers MUST NOT
  reject manifests carrying them. Claims are issuer assertions — a
  receiver verifies *authenticity* (signature + trusted peer), never
  *truth*.
- `revision` — issuer-monotonic per agent. `0`/absent = pre-lifecycle
  wire shape.
- `expires_at` — RFC3339; absent = non-expiring (wire compat).
- `supersedes` — `Fingerprint()` of the replaced revision.
- `manifest_version` — spec revision; absent ≡ 0. Currently `1`.
- `peer_id` — must equal the transport sender.
- `signature` — Ed25519 over the canonical encoding of **all fields
  except `signature`** (Go: `encoding/json` marshal of the struct with
  `Signature` cleared; JSON object key order is struct-declaration
  order — implementors in other languages must reproduce it or verify
  via a canonicalization profile; see "Canonical encoding" below).

## Canonical encoding

The signed payload is the JSON serialization of the document with the
`signature` field removed. In Go this is struct-order `encoding/json`
output — deterministic for a given struct definition. Third-party
implementors SHOULD verify using the same field order as the reference
struct or treat signature bytes as opaque and verify with a JSON
canonicalization scheme agreed out of band; interop testing against the
Go implementation is the normative check.

## Fingerprint

`Fingerprint()` = `"sha256:" + hex(sha256(canonical_signed_fields)[:16])`
— identifies a manifest *revision* for cheap comparison, `supersedes`
links, and attestation subjects.

## Lifecycle (receiver-enforced)

- **Revision monotonicity**: receivers keep the highest `revision` seen
  per `(peer_id, agent_id)`; lower/equal revisions arriving later are
  dropped as stale.
- **Expiry**: `expires_at` in the past → dropped (`expired`).
- **Revocation**: a `Revocation{agent_id, peer_id, revoked_at,
  revision, signature}` tombstone (same signing rules) retires manifests
  at or below its `revision`. A later manifest with a *higher* revision
  supersedes the tombstone. Tombstones persist at
  `agents/<id>.revoked.json` and ride capability announces in
  `agent_revocations[]`.
- **Filtering order**: signature → peer match → lifecycle
  (revoked → expired → stale) — all inside the capability ingest path;
  failures drop the manifest, never the announce.

## Claims matching

`require_claim` predicates are `key=value` pairs, **all-of exact-match**,
no ranges or globs. Outbound (`--require-claim`) filters `PickPeer`
candidates by the target agent manifest's claims; inbound
(`mesh.acl[].require_claims`) admits a caller when *any* of its
advertised manifests satisfies every pair, else rejects with the
`claim_mismatch:` class.

## Attestations

Receipts ride `attestations[]` in the capability announce. Each is
independently signed:

```json
{
  "id": "sha256:…",
  "issuer_peer": "12D3Koo…",
  "subject": "sha256:…",
  "kind": "endorsement|review",
  "payload": {"score": 5, "tasks": 3, "note": "…"},
  "issued_at": "…",
  "expires_at": "…",
  "signature": "…"
}
```

`id` = sha256 of the canonical fields (all except `id`,`signature`),
first 16 bytes, `sha256:`-prefixed. Receivers accept receipts only from
**trusted peers**, verify each against its issuer's key (peerstore),
and persist to a bounded trail (`mesh.attest_max`, default 512; expired
evict first). Attestations are receipts, not channels — they never widen
authority; consumers treat them as capped, decayed evidence.

## Conformance checklist

- [ ] Embed manifests in signed capability announces; verify outer +
      inner signatures against the sender key.
- [ ] `peer_id` must equal the transport peer.
- [ ] Stamp `manifest_version: 1`, `revision`, `supersedes`,
      `expires_at` when lifecycle tracking is on.
- [ ] Emit `claims` only when non-empty; never reject unknown claim keys.
- [ ] Drop expired, revoked (≤ tombstone revision), and stale-revision
      manifests receiver-side.
- [ ] `require_claim` = all-of `key=value` exact match.
- [ ] Attestations: verify issuer signature, accept trusted peers only,
      bound the trail.
