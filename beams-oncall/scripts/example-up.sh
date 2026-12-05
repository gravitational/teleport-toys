#!/usr/bin/env bash
# Deploy a demo web service and its alert rule, check that it serves traffic,
# then scale it to zero so Alertmanager fires OncallExampleWebUnavailable.
# kubectl goes through Teleport as you, so the fault is in the audit log.
set -euo pipefail
umask 077
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
CLUSTER="${CR_KUBE_CLUSTER:?Set CR_KUBE_CLUSTER to a Kubernetes cluster enrolled in Teleport}"
MONITORING_NAMESPACE="${CR_MONITORING_NAMESPACE:-monitoring}"
NAMESPACE=oncall-example
WORKLOAD=web
STATE="$HOME/.oncall/example-$CLUSTER"
mkdir -p "$STATE"
MANIFEST="$(mktemp "$STATE/example-resources.XXXXXX")"
EXISTING="$(mktemp "$STATE/example-existing.XXXXXX")"
CLEANUP="$(mktemp "$STATE/example-cleanup.XXXXXX")"
trap 'rm -f "$MANIFEST" "$EXISTING" "$CLEANUP"' EXIT
node "$SCRIPT_DIR/example-resources.mjs" > "$MANIFEST"
# A separate kubeconfig leaves your own kubectl context alone.
export KUBECONFIG="$STATE/kubeconfig"
tsh kube login "$CLUSTER" >/dev/null
kubectl --namespace "$MONITORING_NAMESPACE" get service alertmanager-operated >/dev/null
# Reruns may re-arm this example, but may never take over unrelated resources.
kubectl get -f "$MANIFEST" --ignore-not-found -o json > "$EXISTING"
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
namespace_resource="$(kubectl get namespace "$NAMESPACE" --ignore-not-found -o name)"
if [ -z "$namespace_resource" ]; then
  kubectl create namespace "$NAMESPACE"
fi
node "$SCRIPT_DIR/example-cleanup.mjs" "$MANIFEST" "$STATE/example-resources.json" > "$CLEANUP"
mv "$CLEANUP" "$STATE/example-resources.json"
kubectl apply -f "$MANIFEST"
kubectl --namespace "$NAMESPACE" rollout status "deployment/$WORKLOAD" --timeout=120s
kubectl --namespace "$NAMESPACE" wait \
  --for=jsonpath='{.status.availableReplicas}'=2 "deployment/$WORKLOAD" --timeout=120s
kubectl get --raw "/api/v1/namespaces/$NAMESPACE/services/$WORKLOAD:80/proxy/" >/dev/null
printf 'Verified %s/%s serves traffic with two available replicas.\n' "$NAMESPACE" "$WORKLOAD"
kubectl --namespace "$NAMESPACE" scale "deployment/$WORKLOAD" --current-replicas=2 --replicas=0
printf 'Example fault active: %s/%s has been scaled to zero through Teleport.\n' "$NAMESPACE" "$WORKLOAD"
printf 'In the TUI, refresh Alerts and investigate OncallExampleWebUnavailable (allow about a minute).\n'
printf 'Review the resulting draft, submit it, then arrange approval in Change Requests.\n'
printf 'Remove only this example with: KUBECONFIG=%q kubectl delete -f %q\n' "$KUBECONFIG" "$STATE/example-resources.json"
