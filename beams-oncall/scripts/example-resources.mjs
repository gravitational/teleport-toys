// Development fixture only. No tenant roles or groups are assumed.
const namespace = process.env.CR_EXAMPLE_NAMESPACE || "oncall-example";
const workload = process.env.CR_EXAMPLE_DEPLOYMENT || "web";
const monitoringNamespace = process.env.CR_MONITORING_NAMESPACE || "monitoring";
const monitoringRelease = process.env.CR_MONITORING_RELEASE || "monitoring";
const writeGroup = process.env.CR_KUBE_WRITE_GROUP;
const name = `oncall-example-${workload}`;
for (const value of [namespace, workload, monitoringNamespace, name, `${name}-availability`]) {
  if (value.length > 63 || !/^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/.test(value)) {
    throw new Error(`Invalid example resource name: ${value}`);
  }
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
if (writeGroup) items.push(
  {
    apiVersion: "rbac.authorization.k8s.io/v1", kind: "Role", metadata: { name, namespace, labels },
    rules: [{ apiGroups: ["apps"], resources: ["deployments", "deployments/scale"], resourceNames: [workload], verbs: ["get", "watch", "patch", "update"] }],
  },
  {
    apiVersion: "rbac.authorization.k8s.io/v1", kind: "RoleBinding", metadata: { name, namespace, labels },
    roleRef: { apiGroup: "rbac.authorization.k8s.io", kind: "Role", name },
    subjects: [{ apiGroup: "rbac.authorization.k8s.io", kind: "Group", name: writeGroup }],
  },
);
// The namespace is deliberately excluded: deleting this manifest must not remove
// unrelated workloads when the example uses an existing namespace.
process.stdout.write(JSON.stringify({ apiVersion: "v1", kind: "List", items }, null, 2) + "\n");
