// Demo resources for scripts/example-up.sh. They create no roles or bindings;
// examples/kubernetes-rbac.yaml grants access to the oncall-example namespace.
const namespace = "oncall-example";
const workload = "web";
const monitoringNamespace = process.env.CR_MONITORING_NAMESPACE || "monitoring";
// kube-prometheus-stack loads only rules labelled with its Helm release name.
const monitoringRelease = process.env.CR_MONITORING_RELEASE || "monitoring";
const name = `oncall-example-${workload}`;
if (monitoringNamespace.length > 63 || !/^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/.test(monitoringNamespace)) {
  throw new Error(`Invalid monitoring namespace: ${monitoringNamespace}`);
}
const labels = { "app.kubernetes.io/part-of": "oncall-change-example" };
const selector = { "app.kubernetes.io/name": name };
const items = [
  {
    apiVersion: "apps/v1", kind: "Deployment",
    metadata: { name: workload, namespace, labels, annotations: {
      "oncall.beams.run/expected-replicas": "2",
      "oncall.beams.run/operating-policy": "Keep two web replicas available. Zero replicas is an injected availability fault, not scheduled maintenance.",
    } },
    spec: { replicas: 2, selector: { matchLabels: selector }, template: {
      metadata: { labels: { ...labels, ...selector } },
      spec: { automountServiceAccountToken: false, containers: [{
        name: "web", image: "nginx:1.28-alpine", ports: [{ name: "http", containerPort: 80 }],
        resources: { requests: { cpu: "10m", memory: "16Mi" }, limits: { cpu: "100m", memory: "64Mi" } },
        readinessProbe: { httpGet: { path: "/", port: "http" }, periodSeconds: 3, initialDelaySeconds: 1 },
      }] },
    } },
  },
  {
    apiVersion: "v1", kind: "Service", metadata: { name: workload, namespace, labels },
    spec: { selector, ports: [{ name: "http", port: 80, targetPort: "http" }] },
  },
  {
    apiVersion: "monitoring.coreos.com/v1", kind: "PrometheusRule",
    metadata: { name: `${name}-availability`, namespace: monitoringNamespace, labels: { ...labels, release: monitoringRelease } },
    spec: { groups: [{ name: `oncall.example.${workload}`, interval: "15s", rules: [{
      alert: "OncallExampleWebUnavailable",
      expr: `max by (namespace, deployment) (kube_deployment_status_replicas_available{namespace="${namespace}",deployment="${workload}"}) < 2`,
      for: "30s",
      labels: { severity: "warning", namespace, deployment: workload, service: workload, expected_replicas: "2" },
      annotations: {
        summary: "Example web service has fewer than two available replicas",
        description: `The ${workload} service in ${namespace} must have two available replicas. Inspect the Deployment annotations and live state to confirm its operating policy. This isolated example has a real availability fault; restore the documented service state through a reviewed change.`,
      },
    }] }] },
  },
];
// The namespace is deliberately excluded: deleting this manifest must not remove
// unrelated workloads when the example uses an existing namespace.
process.stdout.write(JSON.stringify({ apiVersion: "v1", kind: "List", items }, null, 2) + "\n");
