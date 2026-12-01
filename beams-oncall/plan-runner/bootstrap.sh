#!/usr/bin/env bash
# Native executor: file the plan as this beam's Access Request, then initialize its durable command runner.
set -euo pipefail
PROXY="${1:?proxy}"; KUBE_CLUSTER="${2:?cluster}"; ROLE="${3:?request role}"; DURATION="${4:-}"
APP=/home/beams/plan-runner
: "${TELEPORT_LOGIN_AGENT_DIR:?Execution requires native Beams delegated identity}"
mkdir -p /home/beams/bin /home/beams/logs
if ! command -v kubectl >/dev/null 2>&1; then
  arch="$(dpkg --print-architecture)"
  case "$arch" in
    amd64) checksum=8791ec7c8966b61420d55103a5fb948de9f0ca3d7306d789734975ad9704bdb0 ;;
    arm64) checksum=3abb0c2d7121e1833831f56fd857a93de386e76d14b64baf86220d0afe495209 ;;
    *) echo "Unsupported kubectl architecture: $arch" >&2; exit 1 ;;
  esac
  download="$(mktemp /home/beams/bin/kubectl.XXXXXX)"
  trap 'rm -f "$download"' EXIT
  curl -fsSL "https://dl.k8s.io/release/v1.31.14/bin/linux/${arch}/kubectl" -o "$download"
  printf '%s  %s\n' "$checksum" "$download" | sha256sum --check --status
  chmod +x "$download"
  mv "$download" /home/beams/bin/kubectl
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
