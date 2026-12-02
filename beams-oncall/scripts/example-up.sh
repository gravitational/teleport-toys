#!/usr/bin/env bash
# Development only: verify a web workload, then create a real scale-to-zero fault.
set -euo pipefail
umask 077
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
CLUSTER="${CR_KUBE_CLUSTER:?Set CR_KUBE_CLUSTER to the local kind cluster name}"
STATE="${CR_KIND_STATE_DIR:-$HOME/.oncall/kind-$CLUSTER}"
NAMESPACE="${CR_EXAMPLE_NAMESPACE:-oncall-example}"
WORKLOAD="${CR_EXAMPLE_DEPLOYMENT:-web}"
MONITORING_NAMESPACE="${CR_MONITORING_NAMESPACE:-monitoring}"
FAULT_VIA_TELEPORT="${CR_EXAMPLE_FAULT_VIA_TELEPORT:-0}"
case "$FAULT_VIA_TELEPORT" in 0|1) ;; *) echo "CR_EXAMPLE_FAULT_VIA_TELEPORT must be 0 or 1." >&2; exit 1 ;; esac
if [ "$FAULT_VIA_TELEPORT" = 1 ]; then
  PROXY="${CR_PROXY:-${TELEPORT_PROXY:-}}"
  : "${PROXY:?Set CR_PROXY to record the fault through Teleport}"
fi
KUBE_ARGS=(--kubeconfig "$STATE/kubeconfig" --context "kind-$CLUSTER")
if [ ! -f "$STATE/kubeconfig" ]; then
  echo "No kind kubeconfig at $STATE/kubeconfig; run scripts/kind-up.sh first." >&2
  exit 1
fi
MANIFEST="$(mktemp "$STATE/example-resources.XXXXXX")"
EXISTING="$(mktemp "$STATE/example-existing.XXXXXX")"
CLEANUP="$(mktemp "$STATE/example-cleanup.XXXXXX")"
trap 'rm -f "$MANIFEST" "$EXISTING" "$CLEANUP"' EXIT
node "$SCRIPT_DIR/example-resources.mjs" > "$MANIFEST"
kubectl "${KUBE_ARGS[@]}" --namespace "$MONITORING_NAMESPACE" get service alertmanager-operated >/dev/null
# Reruns may re-arm this example, but may never take over unrelated resources.
kubectl "${KUBE_ARGS[@]}" get -f "$MANIFEST" --ignore-not-found -o json > "$EXISTING"
node --input-type=module - "$EXISTING" <<'JS'
import { readFileSync } from 'node:fs';
const content = readFileSync(process.argv[2], 'utf8').trim();
const document = content ? JSON.parse(content) : { items: [] };
for (const item of document.items ?? [document]) {
  if (item.metadata?.labels?.['app.kubernetes.io/part-of'] !== 'oncall-change-example') {
    throw new Error(`Refusing to overwrite unrelated ${item.kind} ${item.metadata?.namespace}/${item.metadata?.name}`);
  }
}
JS
namespace_resource="$(kubectl "${KUBE_ARGS[@]}" get namespace "$NAMESPACE" --ignore-not-found -o name)"
if [ -z "$namespace_resource" ]; then
  kubectl "${KUBE_ARGS[@]}" create namespace "$NAMESPACE"
fi
node "$SCRIPT_DIR/example-cleanup.mjs" "$MANIFEST" "$STATE/example-resources.json" > "$CLEANUP"
mv "$CLEANUP" "$STATE/example-resources.json"
kubectl "${KUBE_ARGS[@]}" apply -f "$MANIFEST"
kubectl "${KUBE_ARGS[@]}" --namespace "$NAMESPACE" rollout status "deployment/$WORKLOAD" --timeout=120s
kubectl "${KUBE_ARGS[@]}" --namespace "$NAMESPACE" wait \
  --for=jsonpath='{.status.availableReplicas}'=2 "deployment/$WORKLOAD" --timeout=120s
kubectl "${KUBE_ARGS[@]}" get --raw "/api/v1/namespaces/$NAMESPACE/services/$WORKLOAD:80/proxy/" >/dev/null
printf 'Verified %s/%s serves traffic with two available replicas.\n' "$NAMESPACE" "$WORKLOAD"
if [ "$FAULT_VIA_TELEPORT" = 1 ]; then
  # Use the caller's already-authorized identity; no demo account or access is created.
  tsh --proxy "$PROXY" proxy kube "$CLUSTER" --exec-cmd=kubectl \
    "--exec-arg=--namespace=$NAMESPACE" --exec-arg=scale "--exec-arg=deployment/$WORKLOAD" \
    --exec-arg=--current-replicas=2 --exec-arg=--replicas=0
  printf 'Fault sent through Teleport; its audit log can record the active identity.\n'
else
  kubectl "${KUBE_ARGS[@]}" --namespace "$NAMESPACE" scale "deployment/$WORKLOAD" --current-replicas=2 --replicas=0
  printf 'Fault sent directly to Kubernetes; it will not appear in Teleport audit logs.\n'
fi
printf 'Example fault active: %s/%s has been scaled to zero.\n' "$NAMESPACE" "$WORKLOAD"
printf 'In the TUI, refresh Alerts and investigate OncallExampleWebUnavailable (allow about a minute).\n'
printf 'Review the resulting draft, submit it, then arrange approval in Change Requests.\n'
if [ -z "${CR_KUBE_WRITE_GROUP:-}" ]; then
  printf 'No write binding created. Use existing RBAC, or rerun with CR_KUBE_WRITE_GROUP matching your requested role.\n'
fi
printf 'Remove only this example with: kubectl --kubeconfig %q --context %q delete -f %q\n' \
  "$STATE/kubeconfig" "kind-$CLUSTER" "$STATE/example-resources.json"
