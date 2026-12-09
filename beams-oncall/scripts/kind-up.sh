#!/usr/bin/env bash
# Disposable development cluster, Teleport enrollment, monitoring, and an example fault.
# Requires Node.js 22+, a Docker engine, kind, kubectl, Helm, and tctl.
set -euo pipefail
umask 077
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
MONITORING="${CR_KIND_MONITORING:-1}"
EXAMPLE="${CR_KIND_EXAMPLE:-$MONITORING}"
for option in CR_KIND_MONITORING CR_KIND_EXAMPLE; do
  if [ "$option" = CR_KIND_MONITORING ]; then value="$MONITORING"; else value="$EXAMPLE"; fi
  case "$value" in 0|1) ;; *) echo "$option must be 0 or 1." >&2; exit 1 ;; esac
done
if [ "$EXAMPLE" = 1 ] && [ "$MONITORING" = 0 ]; then
  echo "The example needs monitoring; enable CR_KIND_MONITORING or set CR_KIND_EXAMPLE=0." >&2
  exit 1
fi
PROXY="${CR_PROXY:-${TELEPORT_PROXY:-}}"
: "${PROXY:?Set CR_PROXY to your Teleport proxy}"
CLUSTER="${CR_KUBE_CLUSTER:?Set CR_KUBE_CLUSTER to a new local cluster name}"
RELEASE="${CR_KUBE_AGENT_RELEASE:-oncall-teleport}"
NAMESPACE="${CR_KUBE_AGENT_NAMESPACE:-teleport-agent}"
HELM_ARGS=(--wait --timeout 120s)
if [ -n "${CR_KUBE_LABELS:-}" ]; then
  HELM_ARGS+=(--set-json "labels=$CR_KUBE_LABELS")
fi
STATE="${CR_KIND_STATE_DIR:-$HOME/.oncall/kind-$CLUSTER}"
JOIN_POLICY="${CR_KUBE_JOIN_TOKEN_NAME:-oncall-kind-$CLUSTER}"
mkdir -p "$STATE"
export KUBECONFIG="$STATE/kubeconfig"
if kind get clusters | grep -Fxq "$CLUSTER"; then
  echo "Cluster $CLUSTER already exists; select a new CR_KUBE_CLUSTER." >&2
  exit 1
fi
kind create cluster --name "$CLUSTER" --image kindest/node:v1.31.14 --kubeconfig "$KUBECONFIG" --wait 60s
# kind's issuer is private to Docker. Upload its public verification keys and
# trust only the agent release's service account, with no shared join secret.
tctl --auth-server "$PROXY" tokens configure-kube --join-with=jwks \
  --context "kind-$CLUSTER" --cluster-name "$CLUSTER" --token-name "$JOIN_POLICY" \
  --namespace "$NAMESPACE" --service-account "$RELEASE" \
  --type kube --out "$STATE/agent-values.yaml"
helm repo add teleport https://charts.releases.teleport.dev --force-update
helm repo update teleport
helm --kube-context "kind-$CLUSTER" upgrade --install "$RELEASE" teleport/teleport-kube-agent \
  --version "${CR_TELEPORT_CHART_VERSION:-18.11.7}" --namespace "$NAMESPACE" --create-namespace \
  -f "$STATE/agent-values.yaml" "${HELM_ARGS[@]}"
printf 'Registered %s using Kubernetes joining. Set kube_cluster in ~/.oncallrc to this name.\n' "$CLUSTER"
printf 'Kubernetes administrator config: %s\n' "$KUBECONFIG"
printf 'Remove this local cluster with: kind delete cluster --name %s\n' "$CLUSTER"
printf 'Then remove its public join policy with: tctl --auth-server %s tokens rm %s\n' "$PROXY" "$JOIN_POLICY"
if [ "$MONITORING" = 1 ]; then
  bash "$SCRIPT_DIR/monitoring-up.sh"
fi
if [ "$EXAMPLE" = 1 ]; then
  bash "$SCRIPT_DIR/example-up.sh"
fi
