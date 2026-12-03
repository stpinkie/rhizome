# Web3 Transaction Lifecycle — A4 gap closure

Status: **as-built for resubmit + reconciliation; groundwork for
inclusion proofs; TEE remains posture-only.** Implements the four-step
lifecycle in `ALIGNMENT.md` §A4.

## 1. Compose + sign locally — [EXISTS]

Unchanged: agent sends go through `web3_send`/`web3_sign` → the pending
approval queue (`pkg/web3/pending.go`); intent never gossips. Lease
forwarding (`ExecuteForwarded`) mirrors the full `PendingEntry` — now
including `raw_tx` — so the holder's broadcast bytes propagate back to
the requester via `SigningForwardResult.RawTx`.

## 2. Verify inclusion — [PARTIAL → groundwork landed]

`pkg/web3/proof.go` adds the state-trie half of light-client
verification, dependency-free:

- `DecodeProof` — `eth_getProof` response decode (account + storage).
- `VerifyStateProof` / `VerifyAccountProof` — walks a hexary Merkle
  Patricia proof from the node hashing to the state root down to the
  leaf, resolving embedded and hash-referenced children. Includes a
  minimal RLP decoder and hex-prefix compact-path handling.
- `AccountPathNibbles`, `DecodeHexProof`, `QuantityToBig` helpers.

What this proves: an account's balance/nonce/codeHash at a given block,
verifiable against a state root a light client (nimbus-verified-proxy /
helios tenant) already trusts. **Not yet wired**: nothing calls
`eth_getProof` at send/status time, and transaction *receipt*
inclusion (status/logs against the receipt trie, or execution payload
against the beacon block) still relies on `confDepth` polling via
`web3_send_status`. Wiring the proof check into `web3_send_status`
behind a "verified light client" endpoint flag is the next step.

## 3. Timeout → same-nonce resubmit — [EXISTS]

`PendingReconciler` (`pkg/web3/reconcile.go`) sweeps `StatusSent`
entries every 60s (daemon-started alongside the log watches in
`pkg/gateway/gateway.go`):

- `eth_getTransactionReceipt` present → `ConfirmSent` stamps
  `confirmed_at`/`confirmed_block`.
- Still pending past `resendAfter` (2m) → re-broadcasts the **stored
  signed bytes** (`raw_tx` captured at `Complete` time). The hash is
  fixed by the signature, so resubmission is same-nonce/same-hash — a
  mempool retry, never RBF. A returned hash mismatch is surfaced as an
  error, not silently rescheduled.
- Thermostat: `last_resend_at` enforces `resendAfter` between attempts;
  `maxResends` (8) caps the loop. Entries exhausted stay `StatusSent` —
  broadcast happened; confirmation is an endpoint question.

`PendingEntry` gained `raw_tx`, `sent_at`, `resend_count`,
`last_resend_at`, `confirmed_at`, `confirmed_block` (all omitempty —
old files load clean). Entries broadcast before this change have no
`raw_tx` and get confirmation-checking only.

## 4. Reconcile pending txs — [EXISTS]

The same sweep *is* the systematic reconciliation: every `StatusSent`
entry is checked against receipts each tick. Broadcast-time lost-reply
is already handled in `executeEntry` (`txOnChain` adoption before
recording failure).

## TEE enclave sealing — posture only

Unchanged from `docs/design/tee-attestation.md` (Track 131): the seed
vault's software AEAD tier stands; TPM/Secure-Enclave/StrongBox
sealing remains the declared future hardening tier. No enclave code
ships here.
