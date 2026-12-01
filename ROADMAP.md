# Rhizome Roadmap

> **Vision**: a private, per-user agent mesh — one human, their devices,
> their state, their money. Self-hosted, physically held.
>
> Work classification lives in [ALIGNMENT.md](ALIGNMENT.md): bucket A is
> built here, bucket B (cross-user economy) is parked on the
> `archive/pre-alignment` branch, bucket C is inherited harness utility.
> Sprint-level open items live in [.todo.md](.todo.md).

## The one milestone: two-node lease/resume demo

**Boot authority (ALIGNMENT.md A2) is the research question the project
turns on — everything else is built or parked.** This milestone proves it
end to end on real hardware: two nodes, one lease, a kill, a takeover.

### What gets built

- **Lease**: TTL + heartbeat + automatic acquisition. Expiry is
  time-driven; handoff requires no cooperation from the old holder.
- **Fencing epochs**: every state write and every signing request carries
  its epoch; stale-epoch writes are rejected on arrival. A partitioned
  holder stops signing on its own (self-fencing).
- **HLC timestamps at ingress**: "who spoke first" without synchronized
  wall clocks.
- **Ingress routing**: all surfaces forward to the current lease-holder —
  one voice, no arbitration.
- **Per-datatype CAP policy**: money fences hard; conversational state
  chooses availability and reconciles via hash-chain after partition
  heals.
- **Signed hash-chained log**: appended only by the current
  lease-holder (currently `[NOT BUILT]` — plain JSONL trails exist).

### Success criteria — the demo

Two physical nodes (or two processes on separate machines) run the mesh.
One holds the lease and accepts writes from a surface (CLI, channel, or
web UI).

1. **Kill the lease-holder** (SIGKILL, not graceful shutdown).
2. **The other node takes over the lease within N seconds** — N is
   declared in the demo script/config, not hardcoded in prose.
3. **No divergent writes**: every accepted write appears in exactly one
   hash-chain position; post-heal reconciliation produces a single
   consistent log on both nodes.
4. **The dead holder's stale-epoch write is rejected**: after takeover,
   a write carrying the old epoch (replayed or emitted by a zombie
   process) is refused on arrival — demonstrated, not asserted.

The demo is scripted and repeatable (`scripts/` + recorded output), not
a one-off manual exercise.

### Honest limits

This milestone proves fencing and failover for a **two-node, honest-peer**
mesh over an authenticated channel. It is not Byzantine fault tolerance:
clock skew is bounded by assumption, a partitioned minority may stall
writes until healing, and money-path fencing still relies on the L1
nonce as final arbiter. Claims beyond that scope are out of bounds until
the design says otherwise.
