#!/usr/bin/env bash
set -euo pipefail

# demo-lease.sh — A2 two-node lease takeover demo.
# Design: docs/design/lease-resume.md §11. ROADMAP milestone: kill the
# lease-holder → the other takes over within N → no divergent writes →
# the dead holder's stale-epoch write is rejected.
#
# Declared bound N=20s. Lease tuning below (ttl=8s, heartbeat=2s) gives an
# expected takeover of ~10s, comfortably inside N.
#
# Runs two daemons on one machine with separate RHIZOME_HOME dirs — the
# same script works across two machines by splitting the node setup.
# Requires: go toolchain, bash.
#
# ForwardWrite coverage lives in Go tests (the headless daemon exposes
# no scriptable gated-write surface): pkg/rhizome/leasenet forward tests
# (reaches-holder, stale-epoch reject), pkg/web3 ExecuteForwarded
# idempotency, cmd/rhizome/internal/daemon signingForwardExecutor.

N_SECONDS=20
LEASE_TTL_NS=8000000000    # 8s
LEASE_HEARTBEAT_NS=2000000000 # 2s
SCOPES="workspace config signing tasks"

# Git Bash/MSYS rewrites "/ip4/..." args as Windows paths — disable
# conversion so libp2p multiaddrs survive intact.
export MSYS_NO_PATHCONV=1

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

TEST_DIR="${REPO_ROOT}/.demo-lease-tmp"
BUILD_DIR="${TEST_DIR}/bin"
RHIZOME_BIN="${BUILD_DIR}/rhizome"
A_HOME="${TEST_DIR}/a"
B_HOME="${TEST_DIR}/b"
mkdir -p "${BUILD_DIR}" "${A_HOME}" "${B_HOME}"

A_PID=""
B_PID=""

cleanup() {
  local ec=$?
  for p in "${A_PID}" "${B_PID}"; do
    if [[ -n "${p}" ]]; then kill "${p}" 2>/dev/null || true; wait "${p}" 2>/dev/null || true; fi
  done
  rm -rf "${BUILD_DIR}" "${TEST_DIR}"
  exit "${ec}"
}
trap cleanup EXIT

pass() { echo "  PASS: $1"; }
fail() { echo "  FAIL: $1" >&2; exit 1; }

peer_id() {
  RHIZOME_HOME="$(cygpath -w "$1")" "${RHIZOME_BIN}" network status --json 2>/dev/null \
    | sed -n 's/.*"peer_id":[[:space:]]*"\([^"]*\)".*/\1/p' | head -1
}

# record_holder <home> <scope> → prints holder peer id (empty if none)
record_holder() {
  local f="$1/lease/$2.json"
  [[ -f "${f}" ]] || { echo ""; return; }
  sed -n 's/.*"holder":[[:space:]]*"\([^"]*\)".*/\1/p' "${f}" | head -1
}

record_epoch() {
  local f="$1/lease/$2.json"
  [[ -f "${f}" ]] || { echo "0"; return; }
  sed -n 's/.*"epoch":[[:space:]]*\([0-9]*\).*/\1/p' "${f}" | head -1
}

# wait_holders <home> <expected-peer|ANY> <timeout-s> — every scope record
# exists and (if peer given) is held by that peer with epoch >= 1.
wait_holders() {
  local home="$1" want="$2" timeout="$3" i scope h
  for ((i = 0; i < timeout * 2; i++)); do
    local ok=1
    for scope in ${SCOPES}; do
      h="$(record_holder "${home}" "${scope}")"
      if [[ -z "${h}" || "${h}" == "null" ]]; then ok=0; break; fi
      if [[ "${want}" != "ANY" && "${h}" != "${want}" ]]; then ok=0; break; fi
      if (( $(record_epoch "${home}" "${scope}") < 1 )); then ok=0; break; fi
    done
    [[ ${ok} -eq 1 ]] && return 0
    sleep 0.5
  done
  return 1
}

# converged <homeA> <homeB> — both nodes agree on holder+epoch per scope.
converged() {
  local scope ha hb ea eb
  for scope in ${SCOPES}; do
    ha="$(record_holder "$1" "${scope}")"; hb="$(record_holder "$2" "${scope}")"
    ea="$(record_epoch "$1" "${scope}")";   eb="$(record_epoch "$2" "${scope}")"
    [[ "${ha}" == "${hb}" && "${ea}" == "${eb}" && -n "${ha}" ]] || return 1
  done
  return 0
}

write_config() {
  # $1 = home, $2 = trusted peer id, $3 = bootstrap multiaddr (may be empty)
  local bootstrap_json=""
  if [[ -n "$3" ]]; then
    bootstrap_json=", \"bootstrap_peers\": [\"$3\"]"
  fi
  cat >"$1/config.json" <<EOF
{
  "mesh": {
    "enabled": true,
    "dht_enabled": false,
    "trusted_peers": ["$2"],
    "lease": {
      "enabled": true,
      "ttl": ${LEASE_TTL_NS},
      "heartbeat": ${LEASE_HEARTBEAT_NS}
    }
  }
}
EOF
}

start_daemon() { # $1 = home, $2 = log, extra args...
  local home="$1" log="$2"; shift 2
  RHIZOME_HOME="$(cygpath -w "${home}")" "${RHIZOME_BIN}" daemon \
    --allow-empty --no-dht --no-gateway \
    --listen /ip4/127.0.0.1/tcp/0 "$@" >"${log}" 2>&1 &
  echo $!
}

wait_addr() { # $1 = log → prints first Addrs: line
  local log="$1" i
  for ((i = 0; i < 300; i++)); do
    if [[ -s "${log}" ]] && grep -q "Addrs:" "${log}"; then
      grep "Addrs:" "${log}" | head -1 | sed 's/.*Addrs:[[:space:]]*//'
      return 0
    fi
    if grep -q "Error\|panic\|failed to start" "${log}" 2>/dev/null; then
      return 1
    fi
    sleep 0.2
  done
  return 1
}

echo "== demo-lease: A2 two-node lease takeover (N=${N_SECONDS}s) =="

echo "[0] build"
cd "${REPO_ROOT}"
CGO_ENABLED=0 go build -tags goolm,stdjson -o "$(cygpath -w "${RHIZOME_BIN}")" ./cmd/rhizome

echo "[1] onboard A and B"
RHIZOME_HOME="$(cygpath -w "${A_HOME}")" "${RHIZOME_BIN}" network onboard \
  --generate --name a --node-index 0 --encrypt none --yes --non-interactive
RHIZOME_HOME="$(cygpath -w "${B_HOME}")" "${RHIZOME_BIN}" network onboard \
  --generate --name b --node-index 1 --encrypt none --yes --non-interactive
A_PEER="$(peer_id "${A_HOME}")"
B_PEER="$(peer_id "${B_HOME}")"
[[ -n "${A_PEER}" && -n "${B_PEER}" ]] || fail "peer ids unavailable"
echo "  A=${A_PEER}  B=${B_PEER}"

echo "[2] config + start daemons"
write_config "${A_HOME}" "${B_PEER}" ""
write_config "${B_HOME}" "${A_PEER}" ""
A_LOG="${A_HOME}/daemon.log"; B_LOG="${B_HOME}/daemon.log"
A_PID="$(start_daemon "${A_HOME}" "${A_LOG}")"
A_ADDR="$(wait_addr "${A_LOG}")" || { tail -20 "${A_LOG}" >&2; fail "daemon A addr"; }
B_PID="$(start_daemon "${B_HOME}" "${B_LOG}" --bootstrap "${A_ADDR}")"
sleep 3

echo "[3] initial acquisition — A campaigns, B observes"
if ! wait_holders "${A_HOME}" "${A_PEER}" 30; then
  cat "${A_LOG}" >&2; fail "A did not acquire all scopes"
fi
# B's replicated records must agree (holder=A) once gossip lands.
if ! wait_holders "${B_HOME}" "${A_PEER}" 15; then
  cat "${B_LOG}" >&2; fail "B did not observe A's leases"
fi
pass "all 4 scopes held by A on both nodes"

echo "[4] kill -9 lease-holder A"
kill -9 "${A_PID}" 2>/dev/null || true
wait "${A_PID}" 2>/dev/null || true
A_PID=""
T0=$(date +%s)

echo "[5] takeover — B campaigns for expired scopes (bound N=${N_SECONDS}s)"
if ! wait_holders "${B_HOME}" "${B_PEER}" "${N_SECONDS}"; then
  cat "${B_LOG}" >&2; fail "B did not take over within ${N_SECONDS}s"
fi
T1=$(date +%s)
ELAPSED=$((T1 - T0))
echo "  takeover took ~${ELAPSED}s (bound ${N_SECONDS}s)"
(( ELAPSED <= N_SECONDS )) || fail "takeover exceeded N"
pass "B holds all scopes after A's death"

echo "[6] post-takeover epochs advanced"
for scope in ${SCOPES}; do
  e="$(record_epoch "${B_HOME}" "${scope}")"
  (( e >= 2 )) || fail "scope ${scope} epoch ${e} < 2 after takeover"
done
pass "every scope advanced to epoch >= 2"

echo "[7] restart A — records must converge, epochs must not regress"
A_PID="$(start_daemon "${A_HOME}" "${A_LOG}")"
sleep 8  # several heartbeats: A sees B's newer records via gossip
# A's persisted epoch-1 records are stale on arrival; gossip delivers B's
# epoch-2 records. A may legitimately re-campaign and win an epoch-2
# tie-break on some scopes — what must NOT happen is divergence or
# epoch regression. Poll until both nodes agree per scope.
CONVERGED=0
for ((i = 0; i < 20; i++)); do
  if converged "${A_HOME}" "${B_HOME}"; then CONVERGED=1; break; fi
  sleep 0.5
done
if [[ ${CONVERGED} -ne 1 ]]; then
  for scope in ${SCOPES}; do
    echo "    ${scope}: A holder=$(record_holder "${A_HOME}" "${scope}") ep=$(record_epoch "${A_HOME}" "${scope}") | B holder=$(record_holder "${B_HOME}" "${scope}") ep=$(record_epoch "${B_HOME}" "${scope}")"
  done
  fail "nodes diverged after A restart"
fi
for scope in ${SCOPES}; do
  ea="$(record_epoch "${A_HOME}" "${scope}")"
  (( ea >= 2 )) || fail "scope ${scope} epoch regressed to ${ea}"
done
pass "both nodes converged on epoch >= 2 per scope (stale-epoch fencing)"

echo "[8] chain integrity — no divergent writes"
for home in "${A_HOME}" "${B_HOME}"; do
  for f in "${home}"/lease/logs/*.jsonl; do
    [[ -f "${f}" ]] || continue
    # seqs must be contiguous from 1 within each segment file.
    awk -F'"seq":' '{split($2,a,","); s=a[1]+0; if (s != NR) { print FILENAME": seq gap at line "NR; bad=1 }} END { exit bad }' "${f}" \
      || fail "non-contiguous chain seqs in ${f}"
  done
done
pass "chain seqs contiguous on both nodes (no divergent appends)"

echo ""
echo "== demo-lease: ALL CHECKS PASSED =="
echo "  kill → takeover ${ELAPSED}s <= ${N_SECONDS}s; epochs advanced;"
echo "  restarted stale holder fenced; chains contiguous."
