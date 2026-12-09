#!/usr/bin/env bash
# Development only: install monitoring into a kind cluster created by kind-up.sh.
set -euo pipefail
umask 077
CLUSTER="${CR_KUBE_CLUSTER:?Set CR_KUBE_CLUSTER to the local kind cluster name}"
STATE="${CR_KIND_STATE_DIR:-$HOME/.oncall/kind-$CLUSTER}"
NAMESPACE="${CR_MONITORING_NAMESPACE:-monitoring}"
RELEASE="${CR_MONITORING_RELEASE:-monitoring}"
CHART_VERSION="${CR_MONITORING_CHART_VERSION:-92.14.1}"
KUBE_ARGS=(--kubeconfig "$STATE/kubeconfig" --context "kind-$CLUSTER")
HELM_ARGS=(--kubeconfig "$STATE/kubeconfig" --kube-context "kind-$CLUSTER")
if [ ! -f "$STATE/kubeconfig" ]; then
  echo "No kind kubeconfig at $STATE/kubeconfig; run scripts/kind-up.sh first." >&2
  exit 1
fi
kubectl "${KUBE_ARGS[@]}" get namespace default >/dev/null
helm repo add prometheus-community https://prometheus-community.github.io/helm-charts --force-update
helm repo update prometheus-community
helm "${HELM_ARGS[@]}" upgrade --install "$RELEASE" prometheus-community/kube-prometheus-stack \
  --version "$CHART_VERSION" --namespace "$NAMESPACE" --create-namespace --wait --timeout 5m \
  --set grafana.enabled=false \
  --set-string "prometheus.prometheusSpec.externalLabels.cluster=$CLUSTER" \
  --set prometheus.prometheusSpec.retention=2h \
  --set prometheus.prometheusSpec.scrapeInterval=15s \
  --set prometheus.prometheusSpec.evaluationInterval=15s \
  --set alertmanager.alertmanagerSpec.retention=2h \
  --set alertmanager.config.route.group_wait=5s \
  --set alertmanager.config.route.group_interval=30s \
  --set kubeEtcd.enabled=false --set defaultRules.rules.etcd=false \
  --set kubeScheduler.enabled=false --set defaultRules.rules.kubeSchedulerAlerting=false \
  --set kubeControllerManager.enabled=false --set defaultRules.rules.kubeControllerManager=false \
  --set kubeProxy.enabled=false --set defaultRules.rules.kubeProxy=false
# Helm waits for the operator; also wait for the stateful workloads it creates.
kubectl "${KUBE_ARGS[@]}" --namespace "$NAMESPACE" wait \
  --for=condition=Available alertmanager --selector="release=$RELEASE" --timeout=180s
kubectl "${KUBE_ARGS[@]}" --namespace "$NAMESPACE" wait \
  --for=condition=Available prometheus --selector="release=$RELEASE" --timeout=180s

# Bind only a group explicitly chosen by the operator. No tenant users or roles
# are created, and the service proxy grant is limited to this Alertmanager.
if [ -n "${CR_KUBE_READ_GROUP:-}" ]; then
  kubectl "${KUBE_ARGS[@]}" create clusterrolebinding "$RELEASE-view" \
    --clusterrole=view --group "$CR_KUBE_READ_GROUP" --dry-run=client -o yaml |
    kubectl "${KUBE_ARGS[@]}" apply -f -
  kubectl "${KUBE_ARGS[@]}" --namespace "$NAMESPACE" create role "$RELEASE-alerts" \
    --verb=get --resource=services/proxy --resource-name=alertmanager-operated:9093 --dry-run=client -o yaml |
    kubectl "${KUBE_ARGS[@]}" apply -f -
  kubectl "${KUBE_ARGS[@]}" --namespace "$NAMESPACE" create rolebinding "$RELEASE-alerts" \
    --role="$RELEASE-alerts" --group "$CR_KUBE_READ_GROUP" --dry-run=client -o yaml |
    kubectl "${KUBE_ARGS[@]}" apply -f -
fi
printf 'Alertmanager service: %s/alertmanager-operated:9093\n' "$NAMESPACE"
printf 'Use CR_ALERTMANAGER_SERVICE=%s/alertmanager-operated:9093 with oncall --cluster %s.\n' "$NAMESPACE" "$CLUSTER"
printf 'Remove monitoring with: helm --kubeconfig %s/kubeconfig --kube-context kind-%s uninstall %s --namespace %s\n' "$STATE" "$CLUSTER" "$RELEASE" "$NAMESPACE"
