#!/usr/bin/env bash
# Native executor: file the plan as this beam's Access Request, then initialize its durable command runner.
set -euo pipefail
PROXY="${1:?proxy}"; KUBE_CLUSTER="${2:?cluster}"; ROLE="${3:?request role}"; DURATION="${4:-}"
APP=/home/beams/plan-runner
: "${TELEPORT_LOGIN_AGENT_DIR:?Execution requires native Beams delegated identity}"
mkdir -p /home/beams/bin /home/beams/logs
if ! command -v kubectl >/dev/null 2>&1; then
  arch="$(dpkg --print-architecture)"
  curl -fsSL "https://dl.k8s.io/release/v1.31.14/bin/linux/${arch}/kubectl" -o /home/beams/bin/kubectl
  chmod +x /home/beams/bin/kubectl
fi
if [ ! -s "$APP/request-id" ]; then
  REQUEST_ARGS=(--roles "$ROLE" --reason "$(cat "$APP/cr.yaml")" --nowait)
  [ -z "$DURATION" ] || REQUEST_ARGS+=(--max-duration "$DURATION")
  out="$(tsh --proxy "$PROXY" request create "${REQUEST_ARGS[@]}")"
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
