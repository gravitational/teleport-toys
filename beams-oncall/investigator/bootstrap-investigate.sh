#!/usr/bin/env bash
# Native identity is provided by Beams; tsh manages Kubernetes proxy credentials.
set -euo pipefail
PROXY="${1:?proxy}"; KUBE_CLUSTER="${2:?cluster}"
: "${TELEPORT_LOGIN_AGENT_DIR:?Investigation requires native Beams delegated identity}"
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
export PATH="/home/beams/bin:$PATH"
tsh --proxy "$PROXY" proxy kube "$KUBE_CLUSTER" --exec-cmd=kubectl --exec-arg=get --exec-arg=namespaces
echo 'Native read access ready'
