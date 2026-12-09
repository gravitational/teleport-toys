# Local test environment

Remote Beams can reach a local kind cluster through the Teleport Kubernetes
agent's outbound connection. The API server can stay private to Docker. You need
Node.js 22+, Docker, kind, kubectl, Helm 3.10+, and `tctl` with permission to
create a Kubernetes join policy in your Beams-enabled tenant.

Run setup and log in as described in the [README](../README.md), then choose
a new local cluster name:

```sh
CR_PROXY=YOUR_PROXY CR_KUBE_CLUSTER=my-local-cluster bash scripts/kind-up.sh
```

If your Teleport access policy uses cluster labels, set `CR_KUBE_LABELS` to match
it. No label key or value is required by the helper. It also installs a small
Prometheus and Alertmanager stack, with Grafana disabled and two-hour retention,
and a disposable web workload with an availability alert. It checks for two
healthy replicas and HTTP traffic, then scales only that workload to zero. The
alert remains active until a reviewed change restores the workload.
Set `CR_KIND_EXAMPLE=0` to skip the workload, or `CR_KIND_MONITORING=0` for
cluster enrollment only. No Teleport users or roles are installed.
After enrollment, set the registered cluster as a default in setup, or pass
`--cluster` for each investigation or submission.

The helper runs separately from the TUI. It reads `CR_PROXY`, `CR_KUBE_CLUSTER`,
and optional `CR_KUBE_LABELS` (a JSON object) from the environment, not from the
application's configuration.

To add monitoring to an existing cluster:

```sh
CR_KUBE_CLUSTER=my-local-cluster bash scripts/monitoring-up.sh
```

Set `CR_KUBE_READ_GROUP` to an existing Kubernetes group from your Teleport
identity if it needs read access in this fresh cluster. This explicitly grants
the built-in `view` role plus GET access to the Alertmanager service proxy.
The script assumes no group. You can use existing Kubernetes bindings instead;
[examples/kubernetes-rbac.yaml](../examples/kubernetes-rbac.yaml) shows workload RBAC.
`CR_MONITORING_NAMESPACE`, `CR_MONITORING_RELEASE`, and
`CR_MONITORING_CHART_VERSION` override the monitoring defaults (`monitoring`,
`monitoring`, and `92.14.1`). These are development-script settings only.

The helper prints the Alertmanager service to enter in the TUI setup. For the
default namespace, you can also launch without saving settings:

```sh
CR_ALERTMANAGER_SERVICE=monitoring/alertmanager-operated:9093 npm run oncall -- --cluster my-local-cluster
```

Prometheus supplies standard Kubernetes alert rules, including Watchdog, and
stamps alerts with the chosen cluster name. Incident alerts need a monitored
workload to trigger a rule. Monitoring has no external notification receiver.

The example uses deployment and service `web` in namespace `oncall-example` by default.
Use `CR_EXAMPLE_NAMESPACE` to match the namespace allowed by your tenant's write
role, and `CR_EXAMPLE_DEPLOYMENT` to choose another workload name. These settings
apply only to development scripts. To create or re-arm the example in an existing
test cluster after installing monitoring:

```sh
CR_KUBE_CLUSTER=my-local-cluster \
  CR_EXAMPLE_NAMESPACE=YOUR_ALLOWED_NAMESPACE \
  CR_KUBE_WRITE_GROUP=YOUR_APPROVED_WRITE_GROUP \
  bash scripts/example-up.sh
```

The same variables work with `scripts/kind-up.sh`. The optional
`CR_KUBE_WRITE_GROUP` must match a group granted by your requested Teleport role.
When supplied, the helper binds it only to reading and updating the example
deployment and its scale subresource. It grants no standing write access to the
investigator and assumes no group or role name. You can use existing RBAC instead.

By default the fault uses the local administrator kubeconfig, so Teleport cannot
attribute the scale-down. To make it visible in Teleport audit, set
`CR_EXAMPLE_FAULT_VIA_TELEPORT=1` and `CR_PROXY`; the current `tsh` identity must
already have permission to scale this deployment. If it does not, the helper
stops without falling back to the administrator connection. Use an appropriately
scoped authorized identity; the helper does not grant one automatically.
Audit events may take time to appear and are evidence of an action, not proof it
caused the incident.

In the TUI, refresh Alerts and select `OncallExampleWebUnavailable`, then press i.
Review the generated draft and press s to submit it; Change Requests holds its
approval and execution actions. The intended repair restores two replicas. The
alert uses the actual available-replica metric and clears after recovery. Allow
about a minute for scrape, evaluation, and Alertmanager delivery.

Rerunning `example-up.sh` re-arms the fault. It refuses to overwrite resources
without the example's ownership label and stops before scaling down if the healthy
baseline or HTTP check fails. It saves a cleanup manifest at
`~/.oncall/kind-CLUSTER/example-resources.json`. The printed cleanup command removes
only those resources, leaving the namespace and unrelated workloads in place.
The script does not change application setup settings.

Joining uses `tctl tokens configure-kube --join-with=jwks` to trust the cluster's
public signing keys and restrict enrollment to the exact agent service account.
The default release is `oncall-teleport` in namespace `teleport-agent`;
`CR_KUBE_AGENT_RELEASE` and `CR_KUBE_AGENT_NAMESPACE` override them. The chart
mounts a rotating service-account JWT with the Teleport cluster name as its
audience. No shared bearer join secret is generated. Public JWKS verification
works while kind's API server stays private.

The helper refuses to overwrite an existing cluster or join policy. The policy
name defaults to `oncall-kind-CLUSTER`; `CR_KUBE_JOIN_TOKEN_NAME` overrides it.
The helper saves administrator kubeconfig and Helm values privately under
`~/.oncall/kind-CLUSTER`; `CR_KIND_STATE_DIR` overrides that directory.
`CR_TELEPORT_CHART_VERSION` selects the agent chart (default `18.11.7`).
If you recreate the cluster or rotate its signing keys, remove its old policy
and generate a new policy with the current public keys.

Remove only the cluster and join policy created by this run:

```sh
kind delete cluster --name my-local-cluster
tctl --auth-server=YOUR_PROXY tokens rm oncall-kind-my-local-cluster
```

Keep or remove access roles through your normal access-management process.
