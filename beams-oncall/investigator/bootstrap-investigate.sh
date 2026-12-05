#!/usr/bin/env bash
# Native identity is provided by Beams; tsh manages Kubernetes proxy credentials.
set -euo pipefail
PROXY="${1:?proxy}"; KUBE_CLUSTER="${2:?cluster}"
: "${TELEPORT_LOGIN_AGENT_DIR:?Investigation requires native Beams delegated identity}"
command -v kubectl >/dev/null 2>&1 || { echo 'kubectl not found. Start beams from the tools phase built from phase.yaml.' >&2; exit 1; }
mkdir -p /home/beams/logs
tsh --proxy "$PROXY" proxy kube "$KUBE_CLUSTER" --exec-cmd=kubectl --exec-arg=get --exec-arg=namespaces
echo 'Native read access ready'
