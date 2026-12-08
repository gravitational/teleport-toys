# beams-oncall

Investigate a Kubernetes alert in a read-only beam, then run the fix only after a person approves it.

beams-oncall is a terminal app that runs on your computer. When an alert fires, it starts a beam where an agent reads the cluster with read-only access and drafts a change request: a short list of `kubectl` commands, with a command to verify each change and one to roll it back. When you submit the change request, a second beam asks Teleport for temporary write access. Nothing in the cluster changes until a reviewer approves that access request, and then you run the steps one at a time.

## How it works

- **The investigator beam** starts from the `oncall-tools` phase with the roles you give it in setup, `beam-user` and `oncall-reader`, and without your connected accounts. The agent runs once as a `beamctl` service. It reads the cluster through `tsh proxy kube`, with a `kubectl` filter that allows only reads, follows the files in `runbooks/`, and calls the model through your cluster's LLM gateway. It writes a draft change request, or a conclusion with no change when the evidence doesn't support one. When the agent finds related Teleport audit events, the draft lists them.
- **The executor beam** starts when you submit. When you submit from the app, the investigator creates it, so its owners are you and the investigator. It runs `tsh request create --roles oncall-writer --nowait` with the whole change request as the request's reason. Until someone approves the request, it has only read access.
- **The reviewer** reads the commands in the request and approves or denies it from their own Teleport login.
- **Each step** runs only after a check. Before the first command, the executor checks that the request is approved, unexpired, and holds the change request it deployed, then takes the approved access with `tsh login --request-id`. Before each later command, it checks that its certificate still carries that request and hasn't expired. It runs the step's command as plain arguments with no shell, then its `verify` command. A journal on the executor's disk records every step, so no step runs twice, and rollback runs the `rollback` commands in reverse order.

Teleport roles and Kubernetes RBAC decide what each beam can do. The executor adds order, checks and rollback on top. It can't stop a beam owner who opens a shell in the executor.

## Prerequisites

- A cluster with Beams enabled and agentic access requests turned on. Your user holds `beam-user`.
- Permission to create roles and phases and to edit users, for example with the `editor` role.
- A Kubernetes cluster enrolled in Teleport. [Enroll a Kubernetes cluster](https://www.beams.run/docs/guides/kubernetes/) shows how. Step 1 needs `kubectl` with admin access to it.
- Alertmanager in that cluster, for live alerts. The examples expect the kube-prometheus-stack Helm chart, installed as release `monitoring` in namespace `monitoring`. [Try it with a demo alert](#try-it-with-a-demo-alert) shows the command. Without Alertmanager, you can load alerts from a JSON file.
- A second person to review requests. The reviewer role refuses anyone who holds `oncall-reader` or `oncall-writer`, so you can't approve your own change requests, unless another of your roles can review `oncall-writer` requests.
- Node.js 22 or later, npm, git, `kubectl` and `jq` on the computer that runs the app.

**Install the client tools and sign in**

Beams is a [Teleport](https://goteleport.com) project and uses [official Teleport client tools](https://goteleport.com/download/client-tools/). Cluster: `example.beams.run`. Edit this example to use your cluster name. Add `--auth=passwordless` for a passkey, or `--user=you@example.com` for a password and MFA.

**Local terminal**

```sh
tsh version
tsh login --proxy='example.beams.run'
```

An administrator does steps 1 and 2 once for the cluster. Each on-call person does step 3 once on their own computer. Steps 4 to 7 happen for every alert, with the reviewer doing step 5.

## 1. Create the roles

Clone the repository:

**Local terminal**

```sh
git clone https://github.com/gravitational/teleport-toys.git
cd teleport-toys/beams-oncall
```

[teleport/roles.yaml](teleport/roles.yaml) defines three Teleport roles:

| Role | Give it to | It allows |
| --- | --- | --- |
| `oncall-reader` | Every on-call person. Every beam the app starts carries it. | Read every Kubernetes resource in the cluster, and Alertmanager's API through service `alertmanager-operated` in namespace `monitoring`, as group `oncall-readers`. Request `oncall-writer` for up to 30 minutes. Query the whole cluster's audit log. The agent sends what it reads to the model. |
| `oncall-writer` | Nobody. Teleport grants it only through an approved request. | Change resources in namespace `oncall-example`, as group `oncall-writers`. |
| `oncall-reviewer` | The reviewer. | Review requests for `oncall-writer`, unless the reviewer holds `oncall-reader` or `oncall-writer`. |

The reader and writer roles apply only to Kubernetes clusters with the Teleport label `beams-access: example-k8s`. Add that label when you enroll the cluster, with `--set labels.beams-access=example-k8s` on the Teleport agent's Helm chart, or change `kubernetes_labels` in both roles to a label your cluster already has. To let the writer change another namespace, edit `oncall-writer`.

[examples/kubernetes-rbac.yaml](examples/kubernetes-rbac.yaml) sets up the cluster side. It creates namespace `oncall-example` and binds `oncall-readers` to the built-in `view` role, which can't read secrets, so the investigator can't either. It lets `oncall-readers` read Alertmanager through `alertmanager-operated:9093` in namespace `monitoring`. If your Alertmanager runs somewhere else, change that service and namespace here and in `oncall-reader`. If you have no Alertmanager, delete the two `oncall-alertmanager` documents first. The file also lets `oncall-writers` change workloads in `oncall-example`.

Create the roles and apply the bindings:

**Local terminal**

```sh
tctl create -f teleport/roles.yaml
kubectl apply -f examples/kubernetes-rbac.yaml
```

You can delegate only roles you hold. Add `oncall-reader` to your user while keeping your existing roles:

**Local terminal**

```sh
user=$(tsh status --format=json | jq -r .active.username)
roles=$(tctl get "users/$user" --format=json | jq -r '.[0].spec.roles | join(",")')
tctl users update "$user" --set-roles="$roles,oncall-reader"
```

Run the same lines for every other on-call person, with their username in `user=`. Give `oncall-reviewer` to the reviewer:

**Local terminal**

```sh
user=reviewer@example.com
roles=$(tctl get "users/$user" --format=json | jq -r '.[0].spec.roles | join(",")')
tctl users update "$user" --set-roles="$roles,oncall-reviewer"
```

For SSO users, add the roles to your SSO role mapping instead. Everyone who got a role signs in again, so their sessions include it.

**Warning:** Never add `oncall-writer` to anyone's standing roles or to the app's beam roles. The app refuses to submit a change request from a beam that already holds it.

### Who can approve a change

The executor beam files the access request as its own `bot-beam-…` user. Teleport refuses a review from the user who filed a request, but that user is the beam, so Teleport alone would let the person who submitted a change approve it. The `where` rule in `oncall-reviewer` stops that:

- `!contains(reviewer.roles, "oncall-reader")` refuses every on-call person, the submitter included, and every beam the app starts, since beams carry `oncall-reader`.
- `!contains(reviewer.roles, "oncall-writer")` refuses anyone who holds `oncall-writer` as a standing role, which nobody should.

The approver must hold `oncall-reviewer` and neither of the other two roles, for example a team lead or an engineer on another rotation. Teleport checks a person's standing roles, so a role from an approved access request doesn't count. The rule limits only `oncall-reviewer`, so a reviewer whose other roles can also review `oncall-writer` requests isn't bound by it.

To change who counts, edit `where`. It can test `reviewer.roles`, `reviewer.traits`, `request.roles`, `request.reason` and `request.system_annotations`, but not who filed the request or who started the beam. Swap `oncall-reader` for another role, or test a trait in `reviewer.traits`, as long as everyone who can submit still fails the test. Dropping the `oncall-reader` half lets on-call people approve their own changes. Dropping the `oncall-writer` half matters only if someone holds the write role without a request.

Slack shows only the first 400 bytes of the reason, which hold the steps' `run` commands and the summary. Rollbacks, manifests passed on stdin and the owner list don't reach Slack, so open the full request with `tsh request show` or the web UI before you approve.

## 2. Build the tools phase

A phase is an image your cluster builds from a file and rebuilds every 24 hours. See [Phases](https://www.beams.run/docs/phases/getting-started/). The investigator and executor beams start from the `oncall-tools` phase, which adds `kubectl` to the default image. If `oncall-tools` already exists in your cluster, skip this step.

`phase.yaml` pins `kubectl` with `version=v1.37.3`. Kubernetes supports `kubectl` within one minor version of the cluster, so check your cluster's version with `kubectl version` and change the pin if it's further away.

The build runs with the roles you can delegate, `editor` included, and `tsh phase apply` can't narrow them. This build uses no Teleport access. To build a phase with fewer roles, create it with `tsh phase add --roles` instead.

Build the phase:

**Local terminal**

```sh
tsh phase apply -f phase.yaml --no-console
```

The command prints `Stage 1/1: rebuild Phase "oncall-tools"`, then `Applied 1 Phases.` when the image is ready.

## 3. Set up the app

**Local terminal**

```sh
npm ci
npm run oncall
```

The app asks for its settings the first time it needs each one. It uses your current `tsh` login, looks up the Kubernetes clusters, Alertmanager services and models you can use, and picks one by itself when there's only one choice. Answer the rest:

| When | It asks for | Answer |
| --- | --- | --- |
| First start | Kubernetes cluster | Your cluster, such as `example-k8s` |
| First start | Alertmanager service | The one it found, such as `monitoring/alertmanager-operated:9093` |
| First start | Investigation model | A model from the list, such as `anthropic/claude-sonnet-5` |
| First investigation | Beam roles | `beam-user,oncall-reader` |
| First investigation | Tools phase that provides kubectl | `oncall-tools` |
| First submission | Write role to request for this change | `oncall-writer` |

The app creates nothing in Teleport or in the cluster while it asks. It saves your answers in `~/.oncallrc`, in the format of [.oncallrc.example](.oncallrc.example). To change them, press `S` in the app or run `npm run oncall -- setup`. The variables `CR_KUBE_CLUSTER`, `CR_ALERTMANAGER_SERVICE`, `CR_MODEL`, `CR_BEAM_ROLES`, `CR_BEAM_PHASE` and `CR_APPROVAL_ROLE` override the file, and `ONCALLRC` points the app to another file. `CR_PROXY` must match the saved proxy.

## 4. Investigate an alert

The app has three panes: **Alerts**, **Investigations** and **Change Requests**. Tab or `1` to `3` switches panes, the arrow keys or `j` and `k` select, and `[` and `]` scroll the details. The footer lists the keys for the selected item. `R` refreshes, `L` shows the app's log, and `q` quits.

If no alert is firing, [create a demo alert](#try-it-with-a-demo-alert).

1. In Alerts, select an alert and press `i`. The app starts the investigator beam and adds a row to Investigations. An investigation stops after 20 minutes.
2. When the investigation ends, the row shows a draft or a conclusion. A draft has the same shape as [examples/change-request.yaml](examples/change-request.yaml):

   ```yaml
   kind: change-request
   summary: scale api from one to three replicas and wait for availability
   risk: low
   steps:
     - name: scale-up
       run: kubectl -n workload scale deploy/api --replicas=3
       rollback: kubectl -n workload scale deploy/api --replicas=1
       verify: kubectl -n workload wait --for=jsonpath='{.status.availableReplicas}'=3 deploy/api --timeout=90s
   ```

   Each step has one `run` command. A `rollback` command undoes it, and a `verify` command waits for the new state and fails if it doesn't arrive. Both are optional, and a step that only reads has no `rollback`.
3. Press `e` to edit the draft in your `$VISUAL` or `$EDITOR`.
4. Press `s` and type `yes` to submit it. The app starts the executor beam, which files the access request. The request appears in Change Requests as `PENDING`.

Without Alertmanager, press `o` in Alerts to load an alert file, or start the app with `npm run oncall -- --alerts-file examples/alert.json`. [examples/alert.json](examples/alert.json) shows the format.

From a script, `npm run oncall -- investigate alert.json` runs the same investigation, saves the result in a folder under `~/.oncall/`, and prints the `submit` command for the draft. `--fingerprint FINGERPRINT` takes the firing alert with that fingerprint from your Alertmanager instead of a file. With `--json`, `investigate` and `submit` end their output with one line of JSON for scripts.

## 5. Review and approve

Get the request ID from Change Requests and send it to the reviewer. The reviewer signs in from their own computer and checks who asked for the request, the role (`oncall-writer`), and every command in the change request. An executor beam shows as a `bot-beam-…` user. From a laptop, `executor.owner` in the reason is the person who submitted the change. From a beam, such as a Slack thread's, it's that beam's `bot-beam-…` user, and the person appears only in `executor.owners`. `executor.owners` lists everyone Beams lets open a shell in the executor, and the executor refuses to run if that list changes. The reason starts with comment lines that list each step's `run` command and then the summary, because Teleport's Slack plugin shows only the first 400 bytes of a reason. When not every step fits, the last comment line says how many were left out. The executor runs only a request whose reason is exactly the text it deployed, comment lines included. In their terminal they run `tsh request show`, then one of the review commands:

**Reviewer's terminal**

```sh
tsh request show REQUEST_ID
tsh request review --approve --reason='Reviewed the change request' REQUEST_ID
```

**Reviewer's terminal**

```sh
tsh request review --deny --reason='Scale-up is not the right fix' REQUEST_ID
```

They can also open `https://example.beams.run/web/requests/REQUEST_ID`. Or they can install the app with the commands from step 3 and press `a` or `d` in Change Requests, which lists the requests they can review.

Approval gives `oncall-writer` to the executor until the request expires, after 30 minutes at most with these roles.

## 6. Run the change

Back in your app, select the request in Change Requests. After approval, use these keys, and type `yes` to confirm each one:

- `n` runs the next step and its `verify` command.
- `v` runs the `verify` command of the last completed step again.
- `b` rolls back the last completed step. It appears once every step has passed or one has failed.

When every step has passed, the details show `Executor: COMPLETE`. The alert leaves Alerts once Alertmanager sees it resolve. Press `R` to refresh.

From a script, `npm run oncall -- run REQUEST_ID` runs every step and rolls back if one fails. `exec`, `verify` and `rollback` each run one operation, and `--expect STEP_NAME` makes the command stop if the next step isn't the one you expect. `npm run oncall -- status REQUEST_ID` prints the request, its change request and the executor's progress.

Every command, rollback included, needs an approval that hasn't expired. If it expires, submit a new change request.

## 7. Remove the beams

In Change Requests, press `x` to remove the executor. The app first saves the executor's log, journal and a summary to a folder under `~/.oncall/`, then deletes the beam. In Investigations, press `X` to remove the investigator. From a script:

**Local terminal**

```sh
npm run oncall -- teardown REQUEST_ID
tsh beams rm INVESTIGATOR_UUID
```

`npm run oncall -- investigate` prints the investigator's UUID, and `teardown` prints the summary it saved. Removing beams doesn't undo changes in the cluster, so roll back first if you need to.

## Try it with a demo alert

If no alert is firing, [scripts/example-up.sh](scripts/example-up.sh) creates a real one. It needs Prometheus, Alertmanager and the Prometheus Operator in the cluster. The kube-prometheus-stack Helm chart installs all three. The script expects Helm release `monitoring` in namespace `monitoring`:

**Local terminal**

```sh
helm repo add prometheus-community https://prometheus-community.github.io/helm-charts
helm install monitoring prometheus-community/kube-prometheus-stack --namespace monitoring --create-namespace
```

The script runs `kubectl` through your current Teleport login, so the fault shows up in the audit log. It uses its own kubeconfig and leaves `~/.kube/config` alone. `oncall-reader` and `oncall-writer` can't create the demo, so the person who runs it needs a temporary extra role, `oncall-demo`, on top of `oncall-reader`. Remove the role and its RBAC after the demo, as [Clean up](#clean-up) shows.

1. Save this Teleport role as `oncall-demo.yaml`. It allows any change in `oncall-example`, reading the Alertmanager service, and managing alert rules in `monitoring`:

   ```yaml
   kind: role
   version: v8
   metadata:
     name: oncall-demo
   spec:
     allow:
       kubernetes_labels:
         beams-access: example-k8s
       kubernetes_groups:
         - oncall-demo
       kubernetes_resources:
         - kind: "*"
           api_group: "*"
           namespace: oncall-example
           name: "*"
           verbs: ["*"]
         - kind: services
           api_group: ""
           namespace: monitoring
           name: alertmanager-operated
           verbs: [get]
         - kind: prometheusrules
           api_group: monitoring.coreos.com
           namespace: monitoring
           name: "*"
           verbs: [get, list, create, patch, delete]
   ```

2. Save the matching Kubernetes RBAC as `oncall-demo-rbac.yaml`. It binds group `oncall-demo` to the built-in `edit` role in `oncall-example`, and to a role in `monitoring` for the same service and alert rules:

   ```yaml
   apiVersion: rbac.authorization.k8s.io/v1
   kind: RoleBinding
   metadata:
     name: oncall-demo
     namespace: oncall-example
   subjects:
     - kind: Group
       name: oncall-demo
       apiGroup: rbac.authorization.k8s.io
   roleRef:
     kind: ClusterRole
     name: edit
     apiGroup: rbac.authorization.k8s.io
   ---
   apiVersion: rbac.authorization.k8s.io/v1
   kind: Role
   metadata:
     name: oncall-demo
     namespace: monitoring
   rules:
     - apiGroups: [""]
       resources: ["services"]
       resourceNames: ["alertmanager-operated"]
       verbs: ["get"]
     - apiGroups: ["monitoring.coreos.com"]
       resources: ["prometheusrules"]
       verbs: ["get", "list", "create", "patch", "delete"]
   ---
   apiVersion: rbac.authorization.k8s.io/v1
   kind: RoleBinding
   metadata:
     name: oncall-demo
     namespace: monitoring
   subjects:
     - kind: Group
       name: oncall-demo
       apiGroup: rbac.authorization.k8s.io
   roleRef:
     kind: Role
     name: oncall-demo
     apiGroup: rbac.authorization.k8s.io
   ```

3. Create both, then add `oncall-demo` to the person who runs the demo. For yourself:

   **Local terminal**

   ```sh
   tctl create -f oncall-demo.yaml
   kubectl apply -f oncall-demo-rbac.yaml
   user=$(tsh status --format=json | jq -r .active.username)
   roles=$(tctl get "users/$user" --format=json | jq -r '.[0].spec.roles | join(",")')
   tctl users update "$user" --set-roles="$roles,oncall-demo"
   ```

4. Sign in again with `tsh login`, so your session includes `oncall-demo`.

Run the script:

**Local terminal**

```sh
CR_KUBE_CLUSTER=example-k8s bash scripts/example-up.sh
```

`CR_KUBE_CLUSTER` is the cluster's name in Teleport. If you installed kube-prometheus-stack under another release name or namespace, set `CR_MONITORING_RELEASE` and `CR_MONITORING_NAMESPACE` to match. The operator loads only the alert rules labeled with its release name.

The script deploys `web`, an nginx deployment with two replicas, and its service in namespace `oncall-example`. It adds a rule that fires `OncallExampleWebUnavailable` 30 seconds after fewer than two replicas are available. It checks that `web` serves traffic, then scales it to zero, and ends like this:

```text
Verified oncall-example/web serves traffic with two available replicas.
Example fault active: oncall-example/web has been scaled to zero through Teleport.
In the TUI, refresh Alerts and investigate OncallExampleWebUnavailable (allow about a minute).
Review the resulting draft, submit it, then arrange approval in Change Requests.
Remove only this example with: KUBECONFIG=/home/you/.oncall/example-example-k8s/kubeconfig kubectl delete -f /home/you/.oncall/example-example-k8s/example-resources.json
```

Continue from step 4. The expected fix scales `web` back to two replicas, and the alert clears about a minute after the step passes. Running the script again re-arms the fault. It refuses to change resources it didn't create. [Clean up](#clean-up) shows how to remove it.

## Troubleshooting

- **`Investigation could not prepare read access to Kubernetes cluster example-k8s`.** The investigator beam has only the beam roles from setup, and none of them can read the cluster. Check that the beam roles are `beam-user,oncall-reader`, that you signed in again after you got `oncall-reader`, and that the cluster has the label the roles expect.
- **`kubectl not found. Start beams from the tools phase built from phase.yaml.`** The tools phase in setup has no `kubectl`. Press `S` in the app, or run `npm run oncall -- setup`, and set the tools phase to `oncall-tools`.
- **`Your user's Teleport role does not allow Kubernetes access`, right after you got a role.** Setup's Alertmanager search or `tsh proxy kube` on your computer still uses your old login. Sign in again with `tsh login`. Beams get your current roles, so they don't need this.
- **`Could not discover Alertmanager services`, or `No accessible Alertmanager API found`.** Your login can't list services or read Alertmanager through the Kubernetes service proxy. Check the Alertmanager service in `examples/kubernetes-rbac.yaml`, enter the service as `namespace/service:port` in setup, or load alerts from a file.
- **`The requested write role oncall-writer is already a standing role on beam ...`.** Remove `oncall-writer` from the beam roles in setup and from your user's roles.
- **`Missing settings: ...`.** A script command needs a setting you haven't saved. Run `npm run oncall -- setup`, or set the matching `CR_*` variable.
- **`Invalid configuration in ...`.** The settings file has a mistake, or comes from an older version of the app. Fix or delete the file, then run `npm run oncall -- setup`.
- **`stopped waiting for approval of request ... after 15 minutes`.** Nobody reviewed the request in time. After a reviewer approves it, run `npm run oncall -- run REQUEST_ID` again.
- **`access request expired at ...`.** The approval ran out. Submit a new change request.
- **`previous operation was interrupted; outcome uncertain` or `another operation is running or was interrupted`.** A command started and its result was lost. The executor then blocks every later operation, because it can't tell whether the command ran. Check the workload and the audit log, then submit a new change request. Don't remove the lock or reset the journal.
- **`Executor retained; retry teardown after archiving succeeds`.** The app couldn't copy the executor's log or journal. Check that the beam still runs with `tsh beams ls`, then retry.
- **The investigation fails with a quota error.** Built-in inference has [token quotas](https://www.beams.run/docs/llm/budgets/). Wait, or press `S` and pick another model.

## Limitations

- **Approval gives `oncall-writer` to whoever asked.** The change request in the reason doesn't limit the role. A person who holds `oncall-reader` can also request `oncall-writer` directly, and approving that gives them write access with no executor involved. The reviewer's copy of the app can't confirm that the requester is an executor beam, so check the requester before approving.
- **Beam owners can open a shell in the executor.** Nothing in the executor limits that shell. Teleport and Kubernetes RBAC set the limit.
- **Changes made outside Teleport aren't in its audit log,** so the investigator can't tie them to a person. An audit event doesn't prove the action caused the alert.
- **A change request has at most 12 steps.** It runs only `kubectl`, takes literal values with no variables or shell operators, and must fit in Teleport's 4096-byte request reason, comment lines included. The investigator keeps a draft to 3456 bytes, which leaves room for the executor block that submit adds.
- **Deleting a request doesn't take back access the executor already took.** The executor's certificate carries the request until it expires, at most 30 minutes with the roles from step 1.
- **Expiry doesn't stop a running command.** A command the Kubernetes API already accepted can finish after the approval ends.
- **The journal lives in the executor beam.** If the beam expires, or someone removes it with `tsh beams rm` instead of `x` or `teardown`, its log and journal are gone.
- **One cluster per Alertmanager.** Live alerts go to the cluster chosen in setup, whatever their `cluster` label says.
- **One Teleport cluster per settings file.** To switch, run `npm run oncall -- setup --proxy` with the other cluster's address.

## Clean up

Take each role off its users before you delete the role. To take a role off a user, set `user=` and `role=`, then run the other two lines:

**Local terminal**

```sh
user=reviewer@example.com role=oncall-reviewer
roles=$(tctl get "users/$user" --format=json | jq -r --arg role "$role" '[.[0].spec.roles[] | select(. != $role)] | join(",")')
tctl users update "$user" --set-roles="$roles"
```

To remove the demo alert, run the `kubectl delete` command the script printed, then `rm -rf ~/.oncall/example-example-k8s`. The namespace stays, because the bindings from step 1 use it too. Take `oncall-demo` off the person who ran the demo, then delete its RBAC and role:

**Local terminal**

```sh
kubectl delete -f oncall-demo-rbac.yaml
tctl rm roles/oncall-demo
```

To remove everything else this guide created, delete the phase and the bindings. Deleting the bindings also deletes namespace `oncall-example` and everything in it:

**Local terminal**

```sh
tsh phase rm oncall-tools
kubectl delete -f examples/kubernetes-rbac.yaml
```

Take `oncall-reader` off every on-call person and `oncall-reviewer` off the reviewer, then delete the roles:

**Local terminal**

```sh
tctl rm roles/oncall-reader
tctl rm roles/oncall-writer
tctl rm roles/oncall-reviewer
```

Teleport keeps the access requests and audit events according to your cluster's retention settings.

## What's next?

- Write a runbook for your alerts. For each alert, the investigator reads `runbooks/<alertname>.md`, or `runbooks/_default.md` when no file matches, plus every other file whose name starts with `_`. Editing these files changes how the investigator works.
- Write a change request by hand, starting from [examples/change-request.yaml](examples/change-request.yaml). Change its namespace to one `oncall-writer` can change, such as `oncall-example`, and submit it with `npm run oncall -- submit my-change.yaml --cluster example-k8s`.
- Add tools to the beams: edit `phase.yaml` and run `tsh phase apply` again. See [Phases](https://www.beams.run/docs/phases/getting-started/).
- Read how reviews work in [Access requests](https://www.beams.run/docs/identity/access-requests/), and which roles a beam carries in [Delegation](https://www.beams.run/docs/identity/delegation/).
- Run the tests with `npm test`. They use stand-in `tsh` and `kubectl` programs and need no cluster.
