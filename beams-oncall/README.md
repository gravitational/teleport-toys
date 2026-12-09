# Oncall with Teleport Beams

Investigate a Kubernetes alert, review a proposed change, and execute its approved
steps in [Teleport Beams](https://www.beams.run/). The investigator has read-only
access. A separate executor requests temporary write access through a native
Teleport Access Request.

The terminal UI uses Beams for delegated identity, managed services, optional
tools Phases, and execution over `tsh beams exec`. The plan runner checks
approval, runs the reviewed commands in order, verifies each step, and keeps a
journal for retries and reverse-order rollback when the requester is the executor
running that plan. An Access Request can also be filed by a human without a runner.

## Requirements

- Node.js 22+, npm, and `tsh` 18.11.9 or newer, compatible with your tenant.
- A Beams-enabled Teleport tenant with delegated identity, agent Access Requests,
  and a registered Kubernetes cluster. See the [Beams documentation](https://www.beams.run/).
- `kubectl` and an accessible Alertmanager service for live alerts. Prometheus is
  one way to supply alerts, but Alertmanager can receive them from other sources.
- An administrator to configure Teleport roles and Kubernetes RBAC once.
- For investigations, an LLM model available through the tenant's Beams gateway.

## Setup

```sh
npm ci
tsh login --proxy=YOUR_PROXY
npm run oncall
```

On first use, setup uses your `tsh` login to find accessible Kubernetes clusters,
Alertmanager services, and Beams models. It selects an option automatically
when there is only one and asks you to choose when there are several. If
discovery is unavailable, enter values manually or skip them and load alerts
from a file. Setup does not install or change anything in the cluster, and it
creates no Teleport resources.

Live investigations use the connected proxy and selected Teleport cluster. To
change the cluster or alert source, press c in Alerts or run `npm run oncall -- connect`.
Press S or run `npm run oncall -- setup` to open the full settings wizard. Other
interactive commands ask only for the settings they need.

Setup saves a private YAML file at `~/.oncallrc`; use `ONCALLRC` to choose another
location. Run setup again or edit the file to change settings. In the wizard,
Enter keeps a saved value and `-` clears an optional value.

Settings belong to a proxy. The file has an `active_proxy` and a `proxies` map;
one saved proxy is supported for now. `npm run oncall -- setup --proxy HOST:PORT` replaces
that profile with a fresh one. A proxy override that differs from the saved
profile is rejected, so another tenant never inherits its roles or cluster.
Plans, caches, and logs are also stored in a directory specific to that proxy.
The previous flat `~/.oncallrc` format is read automatically and converted when
setup next saves it. Retired reviewer settings are ignored; a file without a
proxy opens setup without carrying unscoped settings into the new profile.

| Setting | Required when | Behavior when omitted |
| --- | --- | --- |
| Proxy | Using Teleport | Setup suggests the current `tsh` login when available |
| Write request role | Submitting a change | Setup asks before submission; no role name is assumed |
| Standing beam roles | Optional | Beams uses your tenant's native delegation policy |
| Kubernetes cluster | No `--cluster` or alert cluster label is supplied | Setup asks for a registered cluster |
| Model (`provider/model-id`) | Investigating an alert | Setup asks before investigation; hand-written plans need no model |
| Tools Phase | Optional | Bootstrap installs kubectl |
| Alertmanager Kubernetes service (`namespace/service:port`) | Optional, for live alerts in the TUI | Load alert JSON files instead |
| Request duration | Optional; edit the file or environment | Teleport chooses the request duration |

Your administrator must configure standing delegation for **read-only** Kubernetes
access. New beams use the account's current standing roles; they do not inherit
a role that remains only in a cached `tsh` login. You can use explicit beam roles
to narrow delegation.

The requested write role must never be a standing beam role. The executor must
be able to request it, and it must grant namespace-scoped Kubernetes writes.
Teleport must preserve the executor's ability to read its own request after
elevation. Blanket `access_request` list/read grants expose complete plans and
are omitted from the example. Existing review policies decide who may approve;
the example excludes submitters' read and write roles from reviewing. The app
creates no users or reviewer accounts.

The example read role also lets its human holders request the write role directly.
Approving such a request grants that human the role without a runner enforcing the
plan. A reviewer must verify the requester and understand the grant before approval;
the TUI cannot independently verify that the requester is the named executor.

The optional references [teleport/roles.yaml](teleport/roles.yaml) and
[examples/kubernetes-rbac.yaml](examples/kubernetes-rbac.yaml) use `YOUR_*`
placeholders. Administrators can adapt them or use existing roles, labels, and
Kubernetes bindings.
Audit-query permission is optional; without it, audit attribution is unavailable.

Environment variables override saved values: `CR_PROXY`, `CR_BEAM_ROLES`
(comma-separated), `CR_APPROVAL_ROLE`, `CR_KUBE_CLUSTER`, `CR_MODEL`,
`CR_BEAM_PHASE`, `CR_REQUEST_DURATION`, `CR_THINKING`, and `CR_ALERTMANAGER_SERVICE`.
An empty optional variable clears the corresponding saved
value. `--proxy` overrides the proxy selection within the single-profile limit.
[.oncallrc.example](.oncallrc.example) shows the file format. Noninteractive
commands require their settings in the file or environment and never prompt.

Investigations need a model available through your tenant's Beams gateway. You can
build an optional tools Phase from [phase.yaml](phase.yaml) and select it in setup.
Without one, bootstraps install kubectl v1.31.14 using pinned SHA-256 checksums;
keep it compatible with your cluster.
Plans and credentials do not belong in Phase images.

## Use

Run `npm run oncall` to open the TUI. Its three panes are Alerts, Investigations,
and Change Requests. Tab or 1 through 3 switches panes, arrows or j/k select items,
and [ / ] scrolls details. The footer shows actions for the selected item.
Press S to change settings, R to refresh, L to view operation logs, and q to quit.

Setup checks for Alertmanager services through the selected cluster. Press c in
Alerts to discover them again or select a different cluster. Discovery
requires permission to list services across namespaces and to access the chosen
service's Kubernetes proxy. If listing is restricted, enter the existing service
as `namespace/service:port` in setup. For a file, press o in Alerts or start with:

```sh
npm run oncall -- --alerts-file path/to/alerts.json
```

Select an alert and press i to investigate. A completed investigation shows its
draft or conclusion. For a draft, e opens your `VISUAL` or `EDITOR`, and s submits
it for approval after confirmation. Review the exact commands in Change Requests;
a separate reviewer uses a to approve or d to deny with their human Teleport login
and tenant policy. Approving grants the requester the listed roles directly; the
reviewer cannot verify that the requester is the plan's executor beam. When the
application executor's runner handles an operation, it compares the approved
request with its deployed plan and requires active approval. Then n executes the
next step, v verifies, and b rolls back. Execution, submission, and teardown ask
for confirmation.
x removes the selected executor; X in Investigations removes its investigator.

When available, related Teleport audit events and the query appear in the draft.
An event identifies an action, not necessarily its cause. Direct Kubernetes
changes outside Teleport may not appear in its audit log.

You can also use subcommands for scripts and individual operations. Supply one
Alertmanager-shaped alert object; [examples/alert.json](examples/alert.json) shows
its shape. For files, cluster selection uses `--cluster` first, then `labels.cluster`
in the alert, then the saved `kube_cluster`.
Live alerts target the cluster selected for the Alertmanager connection, even if
an alert's `cluster` label uses a different name. Use an Alertmanager whose alerts
refer to that cluster; automatic routing of aggregated multi-cluster alerts is not
supported. Alert details show the target and warn about a conflicting label.

```sh
npm run oncall -- investigate path/to/alert.json
```

The investigator runs once as a managed `beamctl` service using the general and
alert-specific [runbooks](runbooks). The CLI prints a command for following its
logs, then saves a draft or an evidence-backed conclusion under
`~/.oncall/proxies/PROFILE`. If evidence is missing, the conclusion says so
instead of proposing a speculative change. Failed or incomplete investigations
return an error.

Review and edit the saved YAML locally, then submit it with the printed
investigator alias:

```sh
npm run oncall -- submit path/to/change.yaml --parent INVESTIGATOR_BEAM
```

`--parent` routes executor creation through the investigator, preserving the
native delegation chain and the cluster selected during investigation. The
investigator beam is kept by default. Use `investigate ... --cleanup` to collect
the result and remove the beam immediately; submit that draft without `--parent`.
Hand-written plans also work without a
parent; [examples/change-request.yaml](examples/change-request.yaml) shows the
schema. Adapt its namespace, deployment, and previous replica count before use.
Standalone submissions use `kube_cluster` or an explicit `--cluster CLUSTER`.
The printed command includes the selected cluster when using `--cleanup`.

Submission deploys the immutable plan and files an Access Request as the
executor's native identity. Review its exact commands and scope in Teleport.
An authorized reviewer can approve using their normal human login:

```sh
tsh request review --approve --reason='Reviewed the plan' REQUEST_ID
npm run oncall -- exec REQUEST_ID
npm run oncall -- exec-status REQUEST_ID
npm run oncall -- verify REQUEST_ID
npm run oncall -- rollback REQUEST_ID
```

`exec` runs one pending step and verifies it. `verify` repeats verification;
`rollback` unwinds one completed step. `run REQUEST_ID` executes the plan and
rolls back after a failure. `--expect STEP_NAME` guards an individual operation
against an unexpected cursor. All changes, including rollback, require unexpired
approval. If it expires, submit a new reviewed plan.

Recovery of requests invisible to the human requires the local cache for the
current proxy. Removing a beam from another machine with `tsh beams rm` loses
its executor log and journal unless those records were saved first.

Commands execute as argv without a shell. Only `kubectl` is allowed; shell
operators and Kubernetes credential or connection overrides are rejected.
Variable expansion is rejected too; use literal values. Put unfamiliar flags
after the kubectl subcommand, and pass boolean shorthand flags separately.
Before a `--` separator, write a directly preceding flag with an explicit value,
for example `--save-config=true --` rather than `--save-config --`.
Plans support up to 12 steps and must fit Teleport's 4096-byte request-reason
limit, including executor metadata added at submission.

Beam owners have shell access and must be trusted to administer the runner.
Teleport and Kubernetes RBAC enforce the access boundary. The runner's checks
protect its workflow; they cannot confine a beam owner's shell to the plan.
See [docs/native-beams.md](docs/native-beams.md) for identity and approval details.

## Cleanup and records

```sh
npm run oncall -- teardown REQUEST_ID
tsh beams rm INVESTIGATOR_UUID
```

Teardown exports the executor log, journal, and execution summary to the proxy's
`~/.oncall/proxies/PROFILE` directory, then deletes that executor by UUID.
If either record cannot be saved, teardown retains the executor; fix the copy
failure and retry the same command.
After finishing any submissions, remove the selected investigator using its
printed UUID. Removing beams does not undo
workload changes; perform an approved rollback first when needed. Teleport
retains Access Request and audit records according to your tenant's policy.

The executor journal survives reconnects and uses an exclusive process lock.
A retry with the same invocation ID returns the recorded result. An interrupted
command leaves an uncertain outcome and blocks further operations: inspect the
workload and audit records, then submit a new reviewed plan. Never clear a lock
or reset state to force a retry. Beam deletion or expiry removes the journal.
Keep local cached plans and logs private.

## Development

```sh
npm run typecheck
npm test
npm run bundle:plan-runner
npm run bundle:investigate
npm run bundle:submit
shellcheck -x scripts/*.sh investigator/*.sh plan-runner/*.sh
```

Tests use local fixtures and stub Teleport/Kubernetes executables, so they need no
live infrastructure. [AGENTS.md](AGENTS.md) records the project invariants.

For local development, [docs/kind.md](docs/kind.md) describes a separate kind
test-environment script with Prometheus and Alertmanager. It also creates an
isolated web availability fault for exercising reviewed changes. The script runs
separately from the app and setup wizard.
