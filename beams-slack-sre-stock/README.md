# Teleport Slack SRE without custom code

Handle a Kubernetes alert with no custom code. Alertmanager posts the alert to Slack with commands to paste, Claude Code investigates it in a read-only beam, and the fix runs only after a reviewer approves it in Slack.

This guide does the job of [Teleport Slack SRE](https://github.com/gravitational/teleport-toys/tree/main/beams-slack-sre) with config and commands only: Teleport roles, Kubernetes RBAC, a phase, Helm values for Alertmanager, and Teleport's own Slack access plugin. In exchange, an engineer pastes each step into a terminal, and an approval covers one deployment and one verb, a scale, for up to 30 minutes, not an exact list of commands. To approve exact commands, each with a check and a rollback, you need extra code, such as [beams-oncall](https://github.com/gravitational/teleport-toys/tree/main/beams-oncall), which adds a Node.js app on each engineer's computer.

## How it works

- **Alert.** Alertmanager's Slack receiver posts each alert to `#sre-alerts` as its own message, with its fingerprint, Alertmanager's 16-character ID for the alert, and the commands to paste.
- **Investigation.** The engineer pastes the first block into a terminal. It starts a beam with `beam-user`, `sre-reader` and `sre-limits`, and runs `claude -p` in the beam. The model reads the alert and the cluster with `kubectl` and writes a diagnosis and a plan. It can't change anything itself, because `sre-reader` allows only reads, and the Claude Code settings in the phase keep it from running `tsh`. The block then removes the beam.
- **Request.** The engineer starts a second beam, the fix beam, which also holds `sre-requester`. In it, `tsh request create` asks for `sre-patch` on one deployment, with the plan as the reason. The engineer posts the request ID and the beam's name in the alert's thread.
- **Review.** Teleport's Slack access plugin posts the request to `#sre-approvals` with **Approve** and **Deny** buttons. A reviewer who holds `sre-reviewer`, and none of the engineers' roles, checks the ID and the beam's name, and approves it.
- **Fix.** In the fix beam, `tsh login --request-id` takes the approval. The engineer runs the planned `kubectl` commands through `tsh proxy kube`, gives the approval back, and checks that the alert clears.
- **Record.** The engineer removes the fix beam. Teleport's audit log keeps the request, the review, the commands sent to each beam, and every Kubernetes call that Teleport let through.

## Prerequisites

- A cluster with Beams enabled and agentic access requests turned on. Engineers hold `beam-user`.
- Permission to create roles and phases and to edit users, for example with the `editor` role.
- A Kubernetes cluster enrolled in Teleport with the label `beams-access: example-k8s`. [Enroll a Kubernetes cluster](https://www.beams.run/docs/guides/kubernetes/) shows how.
- Alertmanager from the kube-prometheus-stack Helm chart, installed as release `monitoring` in namespace `monitoring`. You also need `helm`, `kubectl` with admin access to that cluster, and `jq`.
- Teleport's [Slack access plugin](https://goteleport.com/docs/identity-governance/access-requests/plugins/slack/), v18.11.0 or later, that you host yourself. Teleport's hosted Slack plugin has no **Approve** and **Deny** buttons.
- Reviewers whose Slack email address is their Teleport username, who will hold `sre-reviewer`, and who don't hold `sre-reader` or `sre-requester`.
- Two Slack channels: one for alerts, and one for access requests. This guide calls them `#sre-alerts` and `#sre-approvals`.

**Install the client tools and sign in**

Beams is a [Teleport](https://goteleport.com) project and uses [official Teleport client tools](https://goteleport.com/download/client-tools/). Cluster: `example.beams.run`. Edit this example to use your cluster name. Add `--auth=passwordless` for a passkey, or `--user=you@example.com` for a password and MFA.

**Local terminal**

```sh
tsh version
tsh login --proxy='example.beams.run'
```

## 1. Create the roles

Clone the repository:

**Local terminal**

```sh
git clone https://github.com/gravitational/teleport-toys.git
cd teleport-toys
```

[roles.yaml](https://github.com/gravitational/teleport-toys/blob/main/beams-slack-sre-stock/roles.yaml) defines five Teleport roles:

| Role | Give it to | It allows |
| --- | --- | --- |
| `sre-reader` | Every engineer. Both beams carry it. | Read what Kubernetes' built-in `view` role allows in every namespace (no Secrets), and Alertmanager's API through service `alertmanager-operated` in namespace `monitoring`, as group `sre-readers`. Claude Code in the beam sends what it reads to your cluster's LLM Gateway. |
| `sre-requester` | Every engineer. Only the fix beam carries it. | Ask for `sre-patch` for up to 30 minutes, with a reason. The pasted line asks for one deployment. Teleport also accepts other deployments, several at once, or the whole Kubernetes cluster, so the reviewer checks Resource(s). |
| `sre-patch` | Nobody. Teleport grants it only through an approved request. | Read and patch deployments in namespace `sre-example`, as group `sre-patchers`. The request narrows it to the resources it names, and Kubernetes RBAC narrows the patch to a scale. |
| `sre-reviewer` | The reviewers. | Review requests for `sre-patch`, unless the reviewer holds `sre-reader` or `sre-requester`, or is a beam. |
| `sre-limits` | Every engineer. Every beam carries it. | Nothing. It keeps `access`, `editor` and `auditor` out of every beam the engineer starts. |

The roles apply only to Kubernetes clusters with the Teleport label `beams-access: example-k8s`. To use another label, change `kubernetes_labels` in `sre-reader` and `sre-patch`. To let the fix beam patch another namespace, change `namespace` in `sre-patch` and in [kubernetes-rbac.yaml](https://github.com/gravitational/teleport-toys/blob/main/beams-slack-sre-stock/kubernetes-rbac.yaml).

A beam carries the roles you name with `--roles`, plus a role Beams creates for it, named `delegation-beam-…`. With that role, the beam can file an access request for a resource, and Teleport adds your other roles that reach it. Without `sre-limits`, a beam with only `sre-reader` could file a request for a deployment that carries your `access` role and lasts 12 hours, and you could approve it alone. Before you create the roles, add every broad role your engineers hold to the list in `sre-limits`, such as admin roles or roles for databases. A broad role missing from the list can still reach a beam this way. In exchange, engineers can't give those roles to any beam, and because `sre-limits` has a deny rule, every `tsh beams add --roles=...` they run, for this guide or any other, must name it. Without it, Teleport refuses to start the beam with `You must delegate the following roles: [sre-limits]`.

`kubernetes-rbac.yaml` sets up the cluster side. It creates namespace `sre-example`, binds `sre-readers` to the built-in `view` role, which can't read secrets, and lets `sre-readers` read Alertmanager through `alertmanager-operated:9093`. It lets `sre-patchers` scale deployments in `sre-example` and nothing else, so Kubernetes refuses any other patch, such as a new image.

Other fixes need a wider Role. With `deployments` in its resources, the fix beam can patch the whole deployment, including its pod template, and Kubernetes starts new pods from it. While an approval lasts, the fix beam could then run any image or command in `sre-example`, as any service account there, with any Secret there mounted. Kubernetes' [RBAC good practices](https://kubernetes.io/docs/concepts/security/rbac-good-practices/) explain this under "Workload creation". If you widen the Role, keep service accounts and Secrets that the fix beam must not reach out of `sre-example`.

Create the roles and apply the bindings:

**Teleport administrator terminal**

```sh
tctl create -f beams-slack-sre-stock/roles.yaml
```

**Local terminal**

```sh
kubectl apply -f beams-slack-sre-stock/kubernetes-rbac.yaml
```

`sre-reader` lets a login read every kind of object as far as Teleport is concerned. Kubernetes' `view` role, through group `sre-readers`, is what keeps Secrets out. Teleport combines the Kubernetes groups of every role a login holds, so if another role gives an engineer a broader group on this cluster, such as `system:masters`, and limits it to a few objects, a login that holds both roles can read everything that group can, Secrets included. Check each engineer's other roles for this cluster before you add `sre-reader`.

A beam can carry only roles you hold. Add `sre-reader`, `sre-requester` and `sre-limits` to every engineer, keeping their existing roles. Set `user=` to each engineer's username in turn:

**Teleport administrator terminal**

```sh
user=engineer@example.com
roles=$(tctl get "users/$user" --format=json | jq -r '.[0].spec.roles | join(",")')
tctl users update "$user" --set-roles="$roles,sre-reader,sre-requester,sre-limits"
```

Give `sre-reviewer` to each reviewer the same way:

**Teleport administrator terminal**

```sh
user=reviewer@example.com
roles=$(tctl get "users/$user" --format=json | jq -r '.[0].spec.roles | join(",")')
tctl users update "$user" --set-roles="$roles,sre-reviewer"
```

For SSO users, add the roles to your SSO role mapping instead. Everyone who got a role signs in again.

**Warning:** Never give `sre-patch` to anyone, and keep the roles of `sre-limits` up to date when engineers get new roles.

## 2. Build the tools phase

Every beam in this guide starts from the `sre-stock-tools` phase. [phase.yaml](https://github.com/gravitational/teleport-toys/blob/main/beams-slack-sre-stock/phase.yaml) adds `kubectl` to the default image, which already has `tsh`, `beamctl`, `claude` and `jq`. It pins `kubectl` with `version=v1.37.3`. Kubernetes supports `kubectl` within one minor version of the cluster, so change the pin if your cluster is further away.

The phase also writes the investigation's prompt to `/etc/sre/prompt.txt` and Claude Code's permission rules to `/etc/sre/claude-settings.json`, which step 5 explains. If your Kubernetes cluster's name in Teleport isn't `example-k8s`, change it in the prompt too.

**Local terminal**

```sh
tsh phase apply -f beams-slack-sre-stock/phase.yaml --no-console
```

The command prints `Stage 1/1: rebuild Phase "sre-stock-tools"`, then `Applied 1 Phases.` when the image is ready.

## 3. Turn on reviews in the Slack plugin

Install the plugin with Teleport's [Slack plugin guide](https://goteleport.com/docs/identity-governance/access-requests/plugins/slack/) if you haven't yet. Then add what this flow needs. Teleport's [Slack native reviews](https://goteleport.com/docs/identity-governance/access-requests/plugins/slack-review/) guide has the details.

1. At <https://api.slack.com/apps>, open the plugin's Slack app:
   - Under **Socket Mode**, turn it on. Create an app-level token with the `connections:write` scope, and save the token (`xapp-...`) in a file that only the plugin's user can read (`chmod 600`).
   - Under **Interactivity & Shortcuts**, turn Interactivity on, so that clicks on **Approve** and **Deny** reach the plugin.
   - Under **OAuth & Permissions**, check that the bot token has `chat:write`, `users:read` and `users:read.email`, the scope that matches a reviewer's Slack email to their Teleport user. Reinstall the app if you added a scope.
2. Invite the app to `#sre-approvals`:

   ```text
   /invite @your-plugin-app
   ```

3. Give the plugin's Teleport identity the preset role `access-plugin-with-review`. It lets the plugin submit a review in the name of the person who clicks. The command is for a plugin that runs as a Machine ID bot. Replace `slack-plugin` with the bot's name:

   **Teleport administrator terminal**

   ```sh
   tctl bots update slack-plugin --add-roles=access-plugin-with-review
   ```

4. Add the sections in [slack-plugin.toml](https://github.com/gravitational/teleport-toys/blob/main/beams-slack-sre-stock/slack-plugin.toml) to your `teleport-slack.toml`. Each section can appear only once, so merge them with yours. Set `app_token` to the file from step 1:

   ```toml
   [review]
   enabled = true
   app_token = "/var/lib/teleport/plugins/slack/app-token"
   allow_email_username_match = true

   [role_to_recipients]
   "*" = ["access-requests"]
   "sre-patch" = ["sre-approvals"]
   ```

   With `allow_email_username_match = true`, a click counts for the Teleport user whose username is the clicker's Slack email address.

5. Restart the plugin. It's ready when its log shows `Receiving Socket Mode events...` and `Plugin is ready`.

## 4. Send alerts to Slack

Alertmanager posts to Slack with a Slack app of its own, which can only post. The plugin's token can read every member's email address, so it stays out of the cluster.

1. At <https://api.slack.com/apps>, click **Create New App**, choose **From scratch**, name it `Alertmanager`, and pick your workspace. Under **OAuth & Permissions**, add the bot token scope `chat:write`. Click **Install to Workspace**, and copy the **Bot User OAuth Token** (`xoxb-...`).
2. Invite the app to the alerts channel:

   ```text
   /invite @Alertmanager
   ```

3. Find the alerts channel's ID. In Slack, open the channel's details. The ID, such as `C0123456789`, is at the bottom of the **About** tab.
4. Store the token as a Kubernetes secret in the `monitoring` namespace. `read -rs` reads it without showing it, so it stays out of your shell history and off your disk. Run the first line, paste the token, and press Enter:

   **Local terminal**

   ```sh
   read -rs token
   printf '%s' "$token" | kubectl -n monitoring create secret generic alertmanager-slack --from-file=token=/dev/stdin
   unset token
   ```

5. In [alertmanager-values.yaml](https://github.com/gravitational/teleport-toys/blob/main/beams-slack-sre-stock/alertmanager-values.yaml), replace `C0123456789` with the channel's ID. If your names differ, also replace `example-k8s` with your Kubernetes cluster's name in Teleport, and `example.beams.run` with your Teleport cluster's name, which `tsh status` shows under `Cluster`. The file mounts the secret, sends every alert to Slack, and uses `group_by: ['...']`, so each alert arrives as its own message. The chart's `Watchdog` alert still goes nowhere.
6. Apply the file to the chart you already run. `--version` keeps the chart at its installed version, and `--reuse-values` keeps your other settings.

   **Warning:** Helm replaces lists, so this file replaces Alertmanager's whole receiver list and its default receiver. If your Alertmanager already sends alerts somewhere, such as a pager, add `slack-sre` to your own configuration instead, or those alerts stop going there.

   **Local terminal**

   ```sh
   helm repo add prometheus-community https://prometheus-community.github.io/helm-charts
   version=$(helm get metadata monitoring -n monitoring -o json | jq -r .version)
   helm upgrade monitoring prometheus-community/kube-prometheus-stack -n monitoring \
     --version "$version" --reuse-values -f beams-slack-sre-stock/alertmanager-values.yaml
   ```

   Helm prints `Release "monitoring" has been upgraded. Happy Helming!`. It can take ten minutes or more to return. Alertmanager loads the new configuration and logs `Completed loading of configuration file`.

If no alert is firing, create the [demo alert](#try-it-with-a-demo-alert). An alert appears in `#sre-alerts` about 30 seconds after it fires, with the alert's name as its title. Its text starts like this, and two blocks of commands follow:

```text
Example web service has fewer than two available replicas
Namespace: sre-example
Fingerprint: FINGERPRINT
Investigate in a read-only beam:
```

The commands hold the alert's fingerprint and its `namespace` and `deployment` labels. The template uses a label only if it holds nothing but lowercase letters, digits, `.` and `-`, the characters of a Kubernetes name, and leaves it out otherwise, so a label can't add shell text to a pasted command. The template also removes backticks, `<`, `>`, `&` and line breaks from the summary and namespace it shows above the commands, so an alert's text can't add a block of its own.

## 5. Investigate the alert

Copy the first block from the alert and paste it into a terminal. Paste it in one go into a shell with bracketed paste, such as bash 5.2 or zsh 5.8, which runs a multi-line paste as one block. In a shell or terminal without bracketed paste, `tsh beams exec` reads the rest of the pasted text as its own input, so only the first two lines run. Paste the lines one at a time there, and run `tsh beams rm "$B"` at the end. Each line is explained below, with `FINGERPRINT` in place of the alert's 16-character fingerprint.

The first line starts the investigation beam from the phase, with `beam-user`, `sre-reader` and `sre-limits`, and keeps its name in `B`. `--no-share-connected-accounts` keeps your GitHub and other connected accounts out of it. The second line waits until the beam accepts commands. A new beam can refuse them for a few seconds with `is not ready to accept SSH connections`, and the loop prints that error until it's ready:

**Local terminal**

```sh
B=$(tsh beams add --phase=sre-stock-tools --roles=beam-user,sre-reader,sre-limits --no-share-connected-accounts --no-console -f json | jq -r .id)
until tsh beams exec "${B:?}" -- true; do sleep 2; done
```

Always pass `--roles`. Without it, the beam also carries every other role you hold that `sre-limits` lets through, `sre-requester` included, so it isn't read-only.

`"${B:?}"` is the beam's name. If `tsh beams add` failed, `B` is empty, and the shell skips every line that uses it. Bash prints `B: parameter null or not set` and zsh prints `B: parameter not set`, below the error from `tsh beams add`.

To check first that the alert is still firing, paste only the block's first two lines, run this line, then paste the rest. It reads the alert from Alertmanager through Teleport, as the beam, and isn't in the alert's message:

**Local terminal**

```sh
tsh beams exec "${B:?}" -- 'tsh proxy kube example-k8s --exec-cmd=kubectl --exec-arg=get --exec-arg=--raw --exec-arg=/api/v1/namespaces/monitoring/services/alertmanager-operated:9093/proxy/api/v2/alerts | jq -c ".[] | select(.fingerprint == \"FINGERPRINT\") | {fingerprint, state: .status.state, startsAt, labels, summary: .annotations.summary}"'
```

Teleport prints a few lines about the local proxy it starts and stops, then the alert, with `"state":"active"`:

```text
{"fingerprint":"FINGERPRINT","state":"active","startsAt":"2026-12-09T14:58:56.380Z","labels":{"alertname":"SreExampleWebUnavailable",...},"summary":"Example web service has fewer than two available replicas"}
```

The third line of the block uses `beamctl` to run `tsh proxy kube` in the background in the beam, under the name `kube`, so plain `kubectl` works there. It uses port 18443, because 8443 is taken in a beam. The rest of the line waits up to 30 seconds for the proxy to print its `export KUBECONFIG=` line. If the proxy fails, the line prints its log instead:

**Local terminal**

```sh
tsh beams exec "${B:?}" -- 'beamctl start --name kube -- tsh proxy kube example-k8s --port 18443; timeout 30 sh -c "until beamctl logs kube | grep -q ^export.KUBECONFIG=; do sleep 1; done" || beamctl logs kube'
```

It prints `Started service kube`.

The fourth line points `kubectl` at that proxy and runs Claude Code. The prompt comes from `/etc/sre/prompt.txt` in the phase, and the line adds the alert's fingerprint to its end. The prompt says which commands the model may run, and asks for a diagnosis and a plan:

**Local terminal**

```sh
tsh beams exec "${B:?}" -- 'export KUBECONFIG=$(beamctl logs kube | sed -n "s/^export KUBECONFIG=\"\(.*\)\"\$/\1/p"); claude -p "$(cat /etc/sre/prompt.txt) Fingerprint: FINGERPRINT" --settings /etc/sre/claude-settings.json'
```

`--settings` loads the phase's `/etc/sre/claude-settings.json`, which decides which commands the model may run:

- `allow` lets it run `kubectl get`, `kubectl describe` and `kubectl logs`, written with the subcommand first. `kubectl -n NAMESPACE get ...` doesn't match.
- `deny` refuses every `tsh` command, including one chained after an allowed command with `&&` or `;`.
- `"defaultMode": "dontAsk"` refuses every other command instead of asking, such as `kubectl scale` or `bash -c "tsh status"`.

`--allowedTools` added to the line can't undo the `deny` rule. Claude Code's [permissions page](https://code.claude.com/docs/en/permissions) says: "If a tool is denied at any level, no other level can allow it." Other changes to the line can still loosen the rules for one run, such as dropping `--settings` or adding `--permission-mode`, so the rules hold only when the engineer runs the line as written. They aren't in Claude Code's managed settings file, `/etc/claude-code/managed-settings.json`, because a phase can't change `/etc/claude-code`. The folder is read-only while a phase builds, so a write to it fails the build. The [phase reference](https://www.beams.run/docs/api/phase/) lists it among the files a phase never saves.

With `tsh` allowed, the model could file a request for `sre-patch` itself. `Bash(kubectl get *)` also allows `kubectl get --server=...`, which sends a request to any host the beam can reach, and text the model reads in the cluster, such as logs and annotations, can steer its plan. Teleport still keeps the investigation beam read-only until a reviewer approves a request.

`claude -p` prints the answer when it finishes, 20 to 50 seconds later for the demo alert. In a terminal, Claude Code first prints `Warning: no stdin data received in 3s, proceeding without it.` You can ignore it. The answer has a diagnosis with the evidence the model saw, then a plan. For the demo alert, the plan should look like this:

```text
kubectl -n sre-example scale deployment/web --replicas=2
kubectl -n sre-example rollout status deployment/web --timeout=120s
kubectl -n sre-example scale deployment/web --replicas=0
```

The first line fixes the fault, the second checks the fix, and the third undoes it. Read the diagnosis before you trust the plan. If the plan does more than scale one deployment in `sre-example`, an approval from this guide can't run it.

The last line removes the investigation beam:

**Local terminal**

```sh
tsh beams rm "${B:?}"
```

Remove it before you ask for the fix. It can file the same request for `sre-patch` as the fix beam, because you hold `sre-requester` and the role Beams creates for the beam passes that on. An approval would give it the same write access. Only Claude Code's settings stop the model from filing one. Once the beam is gone, no request it filed can be used.

## 6. Ask for the fix

Write the plan in a file named `reason.txt`, in the folder where you run the commands. The reviewer reads it, so start with the alert and what's wrong:

```text
alert FINGERPRINT (SreExampleWebUnavailable): deployment web in sre-example is scaled to 0; its policy is 2 replicas.
run: kubectl -n sre-example scale deployment/web --replicas=2
verify: kubectl -n sre-example rollout status deployment/web --timeout=120s
rollback: kubectl -n sre-example scale deployment/web --replicas=0
```

Slack shows only the first 400 bytes of a reason. Keep the plan shorter, or tell the reviewer to open the full request.

The second block in the alert starts the fix beam with `sre-requester` added, keeps its name in `F`, waits until it accepts commands, and copies `reason.txt` into it. Paste it the same way as the first block. As in step 5, `"${F:?}"` skips each line if `tsh beams add` failed:

**Local terminal**

```sh
F=$(tsh beams add --phase=sre-stock-tools --roles=beam-user,sre-reader,sre-requester,sre-limits --no-share-connected-accounts --no-console -f json | jq -r .id)
until tsh beams exec "${F:?}" -- true; do sleep 2; done
tsh beams scp reason.txt "${F:?}":/home/beams/reason.txt
```

The last line of the block files the request for `sre-patch`, with the plan as the reason. Its resource ID names the deployment from the alert's `namespace` and `deployment` labels. For the demo, that's `sre-example` and `web`:

**Local terminal**

```sh
tsh beams exec "${F:?}" -- 'tsh request create --resource=/example.beams.run/kube:ns:deployments.apps/example-k8s/sre-example/web --roles=sre-patch --reason="$(cat /home/beams/reason.txt)" --nowait'
```

```text
Creating request...
Request ID:     0193b2c4-5d6e-7f80-9a1b-2c3d4e5f6a7b
Username:       bot-beam-...
Roles:          sre-patch
Resources:      ["/example.beams.run/kube:ns:deployments.apps/example-k8s/sre-example/web"]
...
Access Expires: Wed, 09 Dec 2026 15:44:07 UTC
Status:         PENDING
```

Check that `Roles` reads `sre-patch` and nothing else. Without `--roles`, Teleport also adds your other roles that reach the deployment, if `sre-limits` lets them into beams. A reviewer can approve that mix only if their roles cover every role in it, and an approval would give the beam those roles too. You can't withdraw it, so it stays pending until it expires 30 minutes later.

Check that `Resources` names the deployment your plan scales, because the alert's labels chose it.

If the alert has no `namespace` or `deployment` label, that part of the resource ID is empty, and `tsh request create` refuses the ID with `subresource "sre-example/" must include a non-empty name: <namespace>/<name>`, or `must include a non-empty namespace` for a missing namespace. Find the deployment's resource ID from the fix beam:

**Local terminal**

```sh
tsh beams exec "$F" -- tsh request search --kind=kube_resource --kube-kind=deployments --kube-api-group=apps --kube-cluster=example-k8s --namespace=sre-example
```

The search lists `web` and suggests a command:

```text
To request access to these resources, run
> tsh request create --resource /example.beams.run/kube:ns:deployments.apps/example-k8s/sre-example/web \
    --reason <request reason>
```

Don't run the suggested command as it is, because it has no `--roles=sre-patch`. Run the last line of the alert's block again, with the namespace and name from the search filled in after `example-k8s/`.

Post the `Request ID` and the fix beam's name in the alert's thread, so the reviewer knows which request to approve. `echo "$F"` prints the name. Only the beam and reviewers can see the request, so `tsh request show` from your own login says `no access request matching`.

The 30 minutes start now, not at approval, so a slow review leaves less time to run. File the request when a reviewer is ready. Add `--max-duration=10m` for less than 30 minutes.

## 7. Review the request

The request appears in `#sre-approvals` within seconds, with **Approve** and **Deny** buttons. The reviewer checks it before approving:

- **ID** matches the one the engineer posted in the alert's thread.
- **Role** is `sre-patch`, and nothing else.
- **Resource(s)** is the one deployment the reason names, in `sre-example`. Teleport also accepts a request for a deployment in another namespace, for several resources, or for the whole Kubernetes cluster, so this check is the reviewer's. Deny a request that names anything else.
- **Reason** is the plan, and the plan fixes what the alert says.

A request from another of the engineer's beams looks the same in Slack: same role, same resource, and a different `bot-beam-…` user. The beam's name shows only in the request's JSON. Before approving, the reviewer checks it against the fix beam the engineer named:

**Reviewer's terminal**

```sh
tsh request show REQUEST_ID -f json | jq -r '.spec.delegation.chain[1].bot.beam.alias'
```

It prints the beam's name. Deny the request if the name doesn't match.

The reviewer clicks **Approve** or **Deny**. As Teleport's [Slack native reviews](https://goteleport.com/docs/identity-governance/access-requests/plugins/slack-review/) guide describes, the plugin submits the review for the Teleport user bound to the reviewer's Slack account, and Teleport checks that user's roles. The message's status changes to APPROVED or DENIED, the buttons go away, and a reply under the message names the reviewer. Teleport's audit log records the review under the reviewer's name, submitted by the plugin.

A reviewer can also review from their own Teleport login:

**Reviewer's terminal**

```sh
tsh request show REQUEST_ID
tsh request review --approve --reason='Plan matches the alert' REQUEST_ID
```

```text
Successfully submitted review.  Request state: APPROVED
```

**Warning:** A review from Slack is tied to the reviewer's Slack account. It skips Teleport sign-in and MFA, so anyone who takes over a reviewer's Slack account can approve requests. With email matching, a Slack admin who changes a member's email to a reviewer's address can approve as that reviewer. Whoever holds the plugin's Teleport identity can approve any `sre-patch` request in any reviewer's name, so protect it like an approver's credentials.

### Who can approve

The fix beam files the request as its own `bot-beam-…` user, not as the engineer. Teleport refuses a review from the user who filed a request. It also lets the engineer who started a beam review that beam's requests, but only when the engineer already holds every role in the request. Nobody holds `sre-patch`, so this rule never lets an engineer approve their own fix, and Teleport refuses it with `cannot review request`. Giving anyone `sre-patch` outside a request would change that.

The `where` rule in `sre-reviewer` refuses anyone who holds `sre-reader` or `sre-requester`, which covers every engineer, so an engineer who also held `sre-reviewer` still couldn't approve. It also refuses every beam, through the role `beam` that each beam carries, so a beam that a reviewer starts can't approve either. For a person, Teleport checks the roles stored on their user, not roles from an access request. For a beam, it checks the roles the beam carries.

The `where` rule is part of `sre-reviewer` only. If another role lets a person review `sre-patch` requests, the rule doesn't stop them.

## 8. Run the fix

Take the approval in the fix beam. Replace `REQUEST_ID` with the ID from step 6:

**Local terminal**

```sh
tsh beams exec "$F" -- tsh login --request-id=REQUEST_ID
```

It prints `Approval received`, then the beam's new status. `Roles` now includes `sre-patch`, `Allowed Resources` lists the deployment, and `Valid until` shows when the approval ends. If the request is still pending, the command waits for a decision.

Run the plan's commands through `tsh proxy kube`, one `--exec-arg=` for each argument of `kubectl`:

**Local terminal**

```sh
tsh beams exec "$F" -- tsh proxy kube example-k8s --exec-cmd=kubectl --exec-arg=-n --exec-arg=sre-example --exec-arg=scale --exec-arg=deployment/web --exec-arg=--replicas=2
tsh beams exec "$F" -- tsh proxy kube example-k8s --exec-cmd=kubectl --exec-arg=-n --exec-arg=sre-example --exec-arg=rollout --exec-arg=status --exec-arg=deployment/web --exec-arg=--timeout=120s
```

After Teleport's lines about the local proxy, the first command prints `deployment.apps/web scaled`, and the second ends with `deployment "web" successfully rolled out`.

Don't start a long-running proxy with `beamctl` in the fix beam, as step 5 does in the investigation beam, because such a proxy can keep answering after its login expires. To end an approval early, an administrator can run `tctl lock --access-request=REQUEST_ID --ttl=30m`. Every call from a login that holds the approval then gets `access denied`, and `tsh login --request-id` gets `lock targeting AccessRequest:"REQUEST_ID" is in force`. In the fix beam, `tsh request drop` fails too, so run `tsh beams exec "$F" -- tsh login` to get the read-only login back. Keep the lock until the request's `Access Expires` time. Once it's removed, the beam can take the approval again.

While the fix beam holds the approval, it can read only the approved deployment. A read of anything else, such as `get pods` or the alert, gets `Forbidden`. Give the approval back when the fix is done:

**Local terminal**

```sh
tsh beams exec "$F" -- tsh request drop
```

`Roles` no longer lists `sre-patch`, and the beam can read the cluster again. `Valid until` stays at the request's end, so the beam's login now ends when the approval would have, not 12 hours after the beam started. To get the beam's read-only login back for the rest of its life, sign it in again:

**Local terminal**

```sh
tsh beams exec "$F" -- tsh login
```

It prints the beam's status again. `Roles` doesn't list `sre-patch`, and `Valid until` is back at the beam's own end, hours away.

Check the alert from the fix beam:

**Local terminal**

```sh
tsh beams exec "$F" -- 'tsh proxy kube example-k8s --exec-cmd=kubectl --exec-arg=get --exec-arg=--raw --exec-arg=/api/v1/namespaces/monitoring/services/alertmanager-operated:9093/proxy/api/v2/alerts | jq -c ".[] | select(.fingerprint == \"FINGERPRINT\") | {fingerprint, state: .status.state, startsAt, labels, summary: .annotations.summary}"'
```

Once Alertmanager sees the alert resolve, a minute or two after the fix, the command prints no alert.

Alertmanager doesn't post to Slack when the alert resolves, and nothing posts the fix's output there. Post in the alert's thread yourself.

## 9. Remove the fix beam

**Local terminal**

```sh
tsh beams rm "$F"
```

It prints `Beam "NAME" successfully deleted.` Removing a beam doesn't undo changes in the cluster.

Teleport's audit log is the incident record. It holds:

- The access request with its full reason, and the review with the reviewer's name.
- Each `tsh beams exec` as a session in the beam under your name, with its whole command line. The log doesn't hold the output.
- Every Kubernetes call that Teleport let through from each beam. The fix beam's calls carry the request ID. A call Teleport refused has no `kube_request` row.
- Each beam's removal, and who removed it.

To list the fix beam's changes, replace `BOT_USER` with the `Username` from step 6:

**Teleport administrator terminal**

```sh
tctl audit query exec --days=7 "SELECT time, verb, request_path, response_code, access_requests FROM kube_request WHERE user = 'BOT_USER' AND verb <> 'GET' ORDER BY time" | jq -c '.[].data'
```

```text
["time","verb","request_path","response_code","access_requests"]
["2026-12-09T15:16:17.010Z","PATCH","/apis/apps/v1/namespaces/sre-example/deployments/web/scale","200","[0193b2c4-5d6e-7f80-9a1b-2c3d4e5f6a7b]"]
```

## Try it with a demo alert

[demo.yaml](https://github.com/gravitational/teleport-toys/blob/main/beams-slack-sre-stock/demo.yaml) creates deployment `web` with two replicas in `sre-example`, and a Prometheus rule that fires `SreExampleWebUnavailable` 30 seconds after `web` has fewer than two available replicas. It needs the namespace from step 1 and the Prometheus Operator from kube-prometheus-stack. The rule carries the label `release: monitoring`, because the chart loads only rules labeled with its release name. Change it if your release has another name.

Create the demo, wait until `web` is ready, then break it:

**Local terminal**

```sh
kubectl apply -f beams-slack-sre-stock/demo.yaml
kubectl -n sre-example rollout status deployment/web --timeout=120s
kubectl -n sre-example scale deployment/web --replicas=0
```

The last command prints `deployment.apps/web scaled`. The alert reaches `#sre-alerts` about two minutes later. Continue from step 5. To break it again after the fix, run the last command again.

## Clean up

1. Remove any beams you still have. `tsh beams ls` lists them:

   **Local terminal**

   ```sh
   tsh beams ls
   tsh beams rm BEAM_NAME
   ```

2. Remove the demo:

   **Local terminal**

   ```sh
   kubectl delete -f beams-slack-sre-stock/demo.yaml
   ```

3. Roll Alertmanager back to the release before step 4, and delete the secret. `helm history` lists the releases:

   **Local terminal**

   ```sh
   helm history monitoring -n monitoring
   helm rollback monitoring REVISION -n monitoring
   kubectl -n monitoring delete secret alertmanager-slack
   ```

   `helm rollback` can also take ten minutes or more.

4. Delete the `Alertmanager` app at <https://api.slack.com/apps>.
5. In `teleport-slack.toml`, delete the `sre-patch` line in `[role_to_recipients]`, and restart the plugin. If you don't use Slack reviews for other requests, also delete `[review]`, set the plugin's roles back, and turn off Socket Mode and Interactivity in its Slack app:

   **Teleport administrator terminal**

   ```sh
   tctl bots update slack-plugin --set-roles=access-plugin
   ```

6. Delete the phase and the bindings. Deleting the bindings also deletes namespace `sre-example` and everything in it:

   **Local terminal**

   ```sh
   tsh phase rm sre-stock-tools
   kubectl delete -f beams-slack-sre-stock/kubernetes-rbac.yaml
   ```

7. Take the roles off every user. Set `user=` to each user in turn:

   **Teleport administrator terminal**

   ```sh
   user=engineer@example.com
   roles=$(tctl get "users/$user" --format=json | jq -r '[.[0].spec.roles[] | select(IN("sre-reader", "sre-requester", "sre-limits", "sre-reviewer") | not)] | join(",")')
   tctl users update "$user" --set-roles="$roles"
   ```

8. Delete the roles:

   **Teleport administrator terminal**

   ```sh
   tctl rm role/sre-limits
   tctl rm role/sre-reviewer
   tctl rm role/sre-requester
   tctl rm role/sre-patch
   tctl rm role/sre-reader
   ```

Teleport's audit log keeps the request and review events according to your cluster's retention settings.

## Troubleshooting

- **`"phase" "sre-stock-tools" does not exist`.** Build the phase, as in step 2.
- **`tsh beams exec` fails with `is not ready to accept SSH connections`, or `tsh beams scp` with `unable to locate node`.** The beam is still starting. Run the `until` line from step 5 or 6, then the command again.
- **`You must delegate the following roles: [sre-limits]`.** The `--roles` list doesn't name `sre-limits`. Add it.
- **`B: parameter null or not set` in bash, or `B: parameter not set` in zsh.** `tsh beams add` failed, so the lines after it didn't run. Its error is above them. Fix the cause and paste the block again. The same goes for `F` in step 6.
- **The third line of step 5 prints the proxy's log after 30 seconds, or Claude Code can't reach the cluster.** If the log ends with `bind: address already in use`, the port is taken. Use another one, such as 18444, in the third line of step 5. Otherwise run `tsh beams exec "$B" -- beamctl list`. If it shows `kube (failed with exit status: 1)`, the proxy stopped, and `tsh beams exec "$B" -- beamctl logs kube` shows why.
- **`kubernetes cluster "kubectl" not found`.** The command used `tsh proxy kube example-k8s --exec -- kubectl ...`. Pass `kubectl` with `--exec-cmd=kubectl` and each of its arguments with `--exec-arg=`.
- **`expected argument for flag '--exec-arg'`.** Write each one as `--exec-arg=VALUE`, with `=`, so values that start with `--` stay values.
- **`cannot get software key PEM for private key of type *hardwarekey.Signer`.** `kubectl` in a beam doesn't work with a kubeconfig from `tsh kube login`. Use `tsh proxy kube`.
- **In the fix beam, `cannot patch resource "deployments"` and `Ask your Teleport admin to ensure that your Teleport role includes access to the deployments/scale in "kubernetes_resources" field`.** The beam hasn't taken the approval yet, has dropped it, or the approval has ended. `tsh beams exec "$F" -- tsh status` shows `[EXPIRED]` next to `Valid until` when it has. File a new request.
- **In the fix beam, a change other than a scale gets `deployments.apps "web" is forbidden: User "bot-beam-…" cannot patch resource "deployments" in API group "apps" in the namespace "sre-example"`, with no `Ask your Teleport admin` line after it.** Kubernetes allows only a scale. `kubectl set image` prints the same text after `error: failed to patch image update to pod template:`. Teleport's refusal in the entry above says `deployments "web"`, without `.apps`, and adds an `Ask your Teleport admin` line. Change the plan, or widen the Role as step 1 describes.
- **In the fix beam, `Forbidden` on a read, such as `cannot list resource "pods"`.** While the beam holds the approval, it can read only the approved deployment. Run `tsh beams exec "$F" -- tsh request drop` first.
- **The request's `Roles` lists another role besides `sre-patch`.** The request was filed without `--roles=sre-patch`. A reviewer can approve it only if their roles cover every role in it. You can't withdraw it, so it stays pending until it expires, 30 minutes after it was filed. File a new one with `--roles=sre-patch`.
- **The request never appears in `#sre-approvals`.** Invite the plugin's app to the channel, and check that `[role_to_recipients]` maps `sre-patch` to it.
- **The request has no Approve or Deny buttons.** `enabled = true` is missing from `[review]`, or you use Teleport's hosted plugin, which has no buttons.
- **A click gets `Insufficient permissions to review request`.** The reviewer lacks `sre-reviewer` or holds `sre-reader` or `sre-requester`, or the plugin lacks `access-plugin-with-review`. If a click gets any other error, check that the reviewer's Slack email is a Teleport username and that the app has `users:read.email`.
- **The plugin logs `Failed to post one or more messages` with `channel_not_found` when a request is filed, and `user was not found, cant directly notify` after each review.** The plugin also tries to message whoever filed a request, and here that's the fix beam, which has no Slack account. The request still reaches `#sre-approvals`, so you can ignore these lines.
- **No alerts appear in `#sre-alerts`.** Read Alertmanager's log with `kubectl -n monitoring logs -l app.kubernetes.io/name=alertmanager -c alertmanager`. A `Notify failed` line ends with Slack's error: `invalid_auth` means the token in the secret is wrong. Invite the Alertmanager app to the channel if it isn't there.

## Limitations

- **An approval covers a deployment and a verb, not a plan.** For up to 30 minutes from when the request was filed, the fix beam may read and scale that one deployment. Teleport refuses other verbs, other objects, other namespaces, and any call after the 30 minutes, and Kubernetes refuses any patch that isn't a scale. On that deployment, it can scale to any number of replicas, as often as it likes. The audit log shows an unplanned scale the same way as the planned one.
- **The plan is free text.** Nothing checks the reason against the commands that run. The audit log shows both, for a person to compare.
- **Nothing posts results back to Slack.** The plan, the fix's output and the alert's resolution stay out of the thread unless someone posts them.
- **The audit log keeps command lines, not output.** `tsh beams exec` sessions have no recordings. The commands the model runs inside `claude -p` show up only as the Kubernetes calls they make.
- **Every beam an engineer starts must name `sre-limits`.** That holds for any beam, not only this guide's, and the engineer can't give the roles it lists to any beam.
- **Nothing in this flow revokes an approval.** Removing the fix beam removes its `bot-beam-…` user, so no login can use the approval after that. To cut it off sooner, an administrator locks the request, as step 8 shows. The audit log keeps the request and its review.
- **Role changes apply within seconds, with no new login.** Whoever can edit `sre-patch` can widen an approval after a reviewer approved it.
- **A review from Slack carries no reason.** The message has only **Approve** and **Deny** buttons, with no field for one.

## What's next?

- To approve exact commands with a check and a rollback for each, try [beams-oncall](https://github.com/gravitational/teleport-toys/tree/main/beams-oncall), or the [Teleport Slack SRE](https://github.com/gravitational/teleport-toys/tree/main/beams-slack-sre) guide, which runs it from a Slack thread.
- Bind reviewers by Slack user ID instead of email. Slack admins can change a member's email, and a user ID can't be reassigned. Set `slack_user_id_trait` in `[review]` and give each reviewer that trait. See Teleport's [Slack native reviews](https://goteleport.com/docs/identity-governance/access-requests/plugins/slack-review/).
- Read how requests work from a beam in [Access requests](https://www.beams.run/docs/identity/access-requests/), and which roles a beam carries in [Delegation](https://www.beams.run/docs/identity/delegation/).
