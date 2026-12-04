# Mesh Agent Manifests & Attestations (v0.19.0)

Rhizome nodes advertise signed per-agent identity manifests inside their
capability announces, giving peers verifiable posture claims
(tools/sandbox/evolution/policy digest), lifecycle controls
(revision/expiry/revocation), claim-gated dispatch, and signed
attestation receipts. The normative wire spec is
[`docs/specs/agent-manifest.md`](../specs/agent-manifest.md).

## What a manifest carries

| Field | Meaning |
|---|---|
| `agent_id`, `name`, `persona`, `models`, `skills` | Identity + capability surface |
| `claims` | Posture assertions: `tools`, `sandbox` (`none\|subprocess\|sandbox-exec`), `evolution` (`off\|observe\|draft\|apply`), `policy_digest` |
| `revision`, `supersedes`, `expires_at` | Lifecycle — receiver-enforced |
| `manifest_version` | Spec revision (currently `1`) |

Claims are **issuer assertions**: receivers verify the signature and peer
trust, never the truth of the claim.

## Lifecycle

- `revision` is monotonic per agent; stale revisions drop on receipt.
- `mesh.manifest_ttl` (default `24h`) bounds manifest freshness;
  `expires_at` absent = non-expiring.
- Revocation mints a signed tombstone at `agents/<id>.revoked.json`;
  receivers drop manifests at or below its revision. A higher-revision
  manifest supersedes the tombstone.

## Inspecting manifests

```bash
rhizome mesh manifest list [--peer <id>] [--state live|expired|revoked] [--json]
rhizome mesh manifest show <agent@peer|path>
rhizome mesh manifest verify <agent@peer|path>
rhizome mesh manifest revoke <agent-id>   # tombstone + re-announce
```

Daemon endpoints: `GET /network/manifests`, `POST
/network/manifests/revoke`, `POST /network/manifests/verify`.

## Claim-gated dispatch

```bash
rhizome mesh route main "summarize this" --require-claim sandbox=sandbox-exec
rhizome mesh scatter main "draft" --require-claim evolution=apply
rhizome network delegate <peer> main "task" --require-claim tools=fs,web
rhizome network task submit <peer> main "task" --require-claim sandbox=none
```

`--require-claim k=v` is repeatable and all-of exact-match. Explicit-peer
commands verify the dialed peer's claims up front; failover candidates are
filtered the same way. No-candidate errors name the unmet claims.

Inbound admission: `mesh.acl[]` rules accept `require_claims` — the
callee admits a caller when any of its advertised manifests satisfies
every pair, else rejects with the `claim_mismatch:` class (audited with
the closest manifest's missing pairs).

## Attestations

Signed receipts (`endorsement`, `review`) bound to `sha256:` subjects —
typically a manifest fingerprint or an accepted evolution draft.

```bash
rhizome mesh attest endorse main@12D3… --score 5 --tasks 10 --note "reliable"
rhizome mesh attest list [--subject <fp>] [--kind endorsement|review]
rhizome mesh attest show <id>
rhizome mesh attest verify <id>
```

Receipts ride capability announces (`attestations[]`), ingest only from
trusted peers, and persist to `agents/attestations/attestations.jsonl`
bounded by `mesh.attest_max` (default 512).

Consumers:

- **Endorsements → peer score**: each accepted endorsement seeds the
  subject peer's score — capped at 3 attested successes
  (`source:attested` while receipt-only), decayed by the existing
  `mesh.score_half_life`. Warm, never crown.
- **Reviews → evolved-skill provenance**: `rhizome evolution draft
  accept <id> --attest` mints a `review` receipt bound to the draft
  fingerprint and writes `review_attestation_id` into the skill's
  `.evolution-origin.json`.

## Configuration

```jsonc
{
  "mesh": {
    "advertise_claims": true,        // posture claims in manifests
    "manifest_ttl": "24h",           // manifest freshness bound
    "attest_max": 512,               // receipt trail bound
    "require_inference_token": false,// demand InferenceToken grants
    "acl": [{ "peer_id": "…", "require_claims": {"sandbox": "sandbox-exec"} }]
  },
  "tools": { "web3": { "signing": { "verify_state_proofs": false } } }
}
```

`mesh.require_inference_token` rejects inbound remote calls lacking a
valid `InferenceToken` grant from a trusted issuer covering the model —
see `Mesh.MintCallToken` for minting (A3 capability tokens).
