#!/usr/bin/env bash
# Native executor: file the plan as this beam's Access Request, then initialize its durable command runner.
set -euo pipefail
PROXY="${1:?proxy}"; KUBE_CLUSTER="${2:?cluster}"; ROLE="${3:?request role}"
APP=/home/beams/plan-runner
: "${TELEPORT_LOGIN_AGENT_DIR:?Execution requires native Beams delegated identity}"
command -v kubectl >/dev/null 2>&1 || { echo 'kubectl not found. Start beams from the tools phase built from phase.yaml.' >&2; exit 1; }
mkdir -p /home/beams/logs
if [ ! -s "$APP/request-id" ]; then
  out="$(tsh --proxy "$PROXY" request create --roles "$ROLE" --reason "$(cat "$APP/cr.yaml")" --nowait)"
  printf '%s\n' "$out"
  request="$(grep -oE '[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}' <<< "$out" | head -1)"
  [ -n "$request" ] || { echo 'No Access Request id returned' >&2; exit 1; }
  printf '%s\n' "$request" > "$APP/request-id"
fi
# Shell-escaped configuration; every invocation uses this same deployment binding.
printf 'PROXY=%q\nKUBE_CLUSTER=%q\nROLE=%q\n' "$PROXY" "$KUBE_CLUSTER" "$ROLE" > "$APP/config.sh"
chmod 600 "$APP/config.sh"
bash "$APP/invoke.sh" init
printf '\nNative executor ready; write access requires approval.\n'
