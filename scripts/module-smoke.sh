#!/usr/bin/env bash
# Rhizome - Ultra-lightweight personal AI agent
# License: MIT
#
# Copyright (c) 2026 Rhizome contributors
#
# Advisory module-catalog smoke (Track 179, v0.20.0): for every embedded
# catalog module that is installable without heavyweight fetches, run
# install → configure → enable → start → health → uninstall against a
# throwaway RHIZOME_HOME. Per-module failures are reported, never fatal —
# this is a signal workflow, not a merge gate.
#
# Usage: scripts/module-smoke.sh <path-to-rhizome-binary>
set -uo pipefail

BIN="${1:?usage: module-smoke.sh <rhizome-binary>}"
export RHIZOME_HOME="${SMOKE_HOME:-$(mktemp -d)}"
RESULTS="$RHIZOME_HOME/results.tsv"
: >"$RESULTS"
DAEMON_PID=""

log() { printf '[smoke] %s\n' "$*"; }
record() { printf '%s\t%s\t%s\n' "$1" "$2" "$3" >>"$RESULTS"; }

cleanup() {
	if [[ -n "$DAEMON_PID" ]]; then
		kill "$DAEMON_PID" 2>/dev/null || true
		wait "$DAEMON_PID" 2>/dev/null || true
	fi
}
trap cleanup EXIT

# stage <module> <stage> <cmd...> — run a stage, record PASS/FAIL.
stage() {
	local id="$1" name="$2"
	shift 2
	if "$@" >>"$RHIZOME_HOME/smoke.log" 2>&1; then
		record "$id" "$name" "PASS"
		log "  $name: PASS"
	else
		record "$id" "$name" "FAIL"
		log "  $name: FAIL (see smoke.log)"
	fi
}

# status_field <module> <jq-expr> — query `module status --json`.
status_field() {
	"$BIN" module status "$1" --json 2>/dev/null |
		python3 -c "import json,sys; d=json.load(sys.stdin); print($2)" 2>/dev/null
}

# wait_healthy <module> <seconds> — poll until running+healthy.
wait_healthy() {
	local id="$1" deadline=$((SECONDS + $2))
	while ((SECONDS < deadline)); do
		local st healthy
		st="$(status_field "$id" 'd.get("status","")')"
		healthy="$(status_field "$id" 'd.get("healthy")')"
		if [[ "$st" == "running" && "$healthy" != "False" ]]; then
			return 0
		fi
		sleep 5
	done
	return 1
}

# smoke_fields <module> — emit "key=value" args for `module set`;
# secret catalog fields are prefixed "s:" so the caller can pass --secret.
smoke_fields() {
	case "$1" in
	nimbus-verified-proxy)
		# Public endpoints; head root is inside nimbus' trust window.
		printf '%s\n' \
			"s:execution_api_url=https://ethereum-rpc.publicnode.com" \
			"trusted_block_root=${BEACON_ROOT:-}" \
			"p2p=false"
		;;
	helios)
		printf '%s\n' \
			"s:execution_api_url=https://ethereum-rpc.publicnode.com" \
			"checkpoint=${BEACON_ROOT:-}"
		;;
	ipfs-kubo)
		printf '%s\n' "routing=none"
		;;
	gemini-cli)
		printf '%s\n' "s:api_key=smoke-dummy-key"
		;;
	*)
		: # no required fields
		;;
	esac
}

# health_timeout <module> — seconds to wait for healthy.
health_timeout() {
	case "$1" in
	nimbus-verified-proxy|helios) echo 300 ;;
	*) echo 120 ;;
	esac
}

main() {
	command -v python3 >/dev/null || { log "python3 required"; exit 1; }

	log "onboarding throwaway identity in $RHIZOME_HOME"
	"$BIN" network onboard --generate --encrypt none --non-interactive \
		>>"$RHIZOME_HOME/smoke.log" 2>&1 || { log "onboard failed"; exit 1; }

	log "emitting embedded catalog"
	"$BIN" module catalog --out "$RHIZOME_HOME/catalog.json" \
		>>"$RHIZOME_HOME/smoke.log" 2>&1 || { log "catalog emit failed"; exit 1; }

	# Smoke matrix: installable methods, no heavyweight fetches, real
	# processes only (config-kind modules have nothing to run).
	mapfile -t MODULES < <(python3 - "$RHIZOME_HOME/catalog.json" <<'PY'
import json, sys
d = json.load(open(sys.argv[1]))
for m in d["modules"]:
    inst = m.get("install", {})
    if m.get("kind") == "config":
        continue
    if inst.get("method") not in ("github-release", "npm"):
        continue
    if inst.get("fetch"):
        continue  # big weight fetches excluded per Track 179
    print(m["id"])
PY
)
	log "smoke matrix: ${MODULES[*]:-<empty>}"
	if ((${#MODULES[@]} == 0)); then
		log "empty matrix — nothing to do"
		return 0
	fi

	# Recent beacon head root for nimbus/helios required fields.
	BEACON_ROOT="$(curl -fsS --max-time 20 \
		'https://ethereum-beacon-api.publicnode.com/eth/v1/beacon/headers/head' \
		| python3 -c 'import json,sys; print(json.load(sys.stdin)["data"]["root"])' \
		2>/dev/null || true)"
	export BEACON_ROOT
	log "beacon root: ${BEACON_ROOT:-unavailable}"

	log "starting daemon (--no-dht --allow-empty)"
	"$BIN" daemon --no-dht --allow-empty >"$RHIZOME_HOME/daemon.log" 2>&1 &
	DAEMON_PID=$!
	up=0
	for _ in $(seq 1 36); do
		if "$BIN" module list >>"$RHIZOME_HOME/smoke.log" 2>&1; then
			up=1
			break
		fi
		sleep 5
	done
	if [[ $up -eq 0 ]]; then
		log "daemon never became ready — aborting"
		return 1
	fi
	log "daemon ready"

	for id in "${MODULES[@]}"; do
		log "=== $id ==="
		kind="$(python3 - "$RHIZOME_HOME/catalog.json" "$id" <<'PY'
import json, sys
d = json.load(open(sys.argv[1]))
print(next(m["kind"] for m in d["modules"] if m["id"] == sys.argv[2]))
PY
)"

		stage "$id" install "$BIN" module install "$id"
		# Configure required smoke fields (daemonless `module set`;
		# secret catalog fields go through --secret).
		mapfile -t kv < <(smoke_fields "$id")
		fields=() secrets=()
		for pair in ${kv[@]+"${kv[@]}"}; do
			if [[ "$pair" == s:* ]]; then
				secrets+=("${pair#s:}")
			else
				fields+=("$pair")
			fi
		done
		if ((${#fields[@]} > 0)); then
			stage "$id" configure "$BIN" module set "$id" "${fields[@]}"
		fi
		if ((${#secrets[@]} > 0)); then
			stage "$id" configure-secret "$BIN" module set --secret "$id" "${secrets[@]}"
		fi
		stage "$id" enable "$BIN" module enable "$id"
		stage "$id" validate "$BIN" module validate

		if [[ "$kind" == "daemon" ]]; then
			stage "$id" start "$BIN" module start "$id"
			if wait_healthy "$id" "$(health_timeout "$id")"; then
				record "$id" health PASS
				log "  health: PASS"
			else
				record "$id" health FAIL
				log "  health: FAIL (timeout)"
			fi
			"$BIN" module stop "$id" >>"$RHIZOME_HOME/smoke.log" 2>&1 || true
		else
			record "$id" start SKIP
			record "$id" health SKIP
		fi
		stage "$id" uninstall "$BIN" module uninstall "$id"
	done

	# Summary.
	log "results:"
	column -t -s $'\t' "$RESULTS" 2>/dev/null || cat "$RESULTS"
	fails="$(awk -F'\t' '$3=="FAIL"' "$RESULTS" | wc -l)"
	if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
		{
			echo "## Module smoke (advisory)"
			echo
			echo '| module | stage | result |'
			echo '|--------|-------|--------|'
			sed 's/\t/ | /g; s/^/| /; s/$/ |/' "$RESULTS"
			echo
			echo "Failures: $fails (advisory — does not gate merges)"
		} >>"$GITHUB_STEP_SUMMARY"
	fi
	log "done — $fails stage failure(s), advisory only"
	return 0
}

main "$@"
