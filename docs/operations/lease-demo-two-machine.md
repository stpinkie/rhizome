# Two-Machine Lease/Resume Demo — Runbook

Status: **runbook written, live run deferred** — requires a second
physical host reachable over real NAT traversal (two VMs on one LAN do
not prove the WAN path). Single-host proof lives in
`scripts/demo-lease.sh`; this document is the procedure for the
cross-machine variant declared in `docs/design/lease-resume.md` §6.4.

## What it proves

`scripts/demo-lease.sh` proves fencing, epoch advancement, and chain
contiguity on one host. The untested claim is that **lease traffic
itself** crosses the WAN path: `ForwardWrite`/`OpLeaseState`/
`AcceptRecord` streams between two daemons that discover each other
through the public DHT + NAT traversal rather than loopback or a LAN.

## Prerequisites

- Two machines (or one machine + one VPS — a cloud VPS is the easiest
  second endpoint since it has a public IP).
- `rhizome` built from the same commit on both (`make build` or the
  release artifact).
- Each host onboarded independently: `rhizome network onboard
  --generate --encrypt none` — **never share an identity**; two
  processes holding the same key authenticate as the same peer.
- At least one host behind NAT (home machine) — that is the point.

## Procedure

1. **Host A (behind NAT)** — start the daemon with DHT + NAT traversal
   on (defaults):

   ```bash
   rhizome daemon --listen /ip4/0.0.0.0/tcp/0
   ```

   Note its peer id: `rhizome network status --json | jq -r .peer_id`
   and its observed public multiaddr from `rhizome mesh peers` once
   connected.

2. **Host B (public IP or second NAT)** — start the daemon the same
   way. Add A as a bootstrap/trusted peer:

   ```bash
   rhizome network trust <A-peer-id>
   # or append A's multiaddr to mesh.bootstrap_peers in config.json
   ```

3. **Verify WAN connectivity** — `rhizome mesh peers` on each host must
   show the other with a non-loopback observed address (a
   `/ip4/<public-ip>` or relayed `/p2p-circuit` addr, not `127.0.0.1`).
   `rhizome network ping <multiaddr>` confirms direct reachability.

4. **Run the lease scenario** — replicate `demo-lease.sh` steps across
   the two daemons:

   - A writes a leased record; B (holder) accepts via `OpLeaseState` +
     `AcceptRecord`.
   - A attempts a stale-epoch write → must be fenced.
   - Kill A's daemon mid-write; B promotes (epoch+1); A restarts and
     must observe the newer epoch and refuse stale writes.
   - Verify both hash chains are contiguous (`rhizome mesh audit` /
     the lease log tails).

5. **Record evidence** — save `mesh-audit.jsonl` tails, the epoch
   transitions, and the observed multiaddrs (proof the path was WAN,
   not LAN/loopback) into the demo notes.

## Honest limits

- If both hosts sit behind the same NAT, discovery may still succeed
  via LAN mDNS/host candidates — check the observed addrs in step 3;
  a `/ip4/192.168…` or `127.0.0.1` path does **not** satisfy the demo.
- Relay-only connectivity (`/p2p-circuit`) proves the stream layer but
  is weaker evidence; note it in the results.
- Lease fencing semantics are identical to the single-host demo — this
  run exists to prove the transport, nothing else.
