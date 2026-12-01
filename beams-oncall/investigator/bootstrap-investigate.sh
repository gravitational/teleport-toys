#!/usr/bin/env bash
# Native identity is provided by Beams; tsh manages Kubernetes proxy credentials.
set -euo pipefail
PROXY="${1:?proxy}"; KUBE_CLUSTER="${2:?cluster}"
: "${TELEPORT_LOGIN_AGENT_DIR:?Investigation requires native Beams delegated identity}"
mkdir -p /home/beams/bin /home/beams/logs
if ! command -v kubectl >/dev/null 2>&1; then
  arch="$(dpkg --print-architecture)"
  curl -fsSL "https://dl.k8s.io/release/v1.31.14/bin/linux/${arch}/kubectl" -o /home/beams/bin/kubectl
  chmod +x /home/beams/bin/kubectl
fi
export PATH="/home/beams/bin:$PATH"
tsh --proxy "$PROXY" proxy kube "$KUBE_CLUSTER" --exec-cmd=kubectl --exec-arg=get --exec-arg=namespaces
echo 'Native read access ready'
