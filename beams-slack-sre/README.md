# Teleport Slack SRE

Handle a Kubernetes alert in one Slack thread. Alertmanager posts the alert, an agent investigates it in a beam, a reviewer approves the fix with a button, and the fix runs in a beam that gets write access only after that approval.

This guide joins two others. [Slack: Run agents in your beams](https://github.com/gravitational/teleport-toys/tree/main/beams-slack-plugin) sets up a Slack bot that works in beams as the person who asked. [beams-oncall](https://github.com/gravitational/teleport-toys/tree/main/beams-oncall) investigates an alert with read-only access and runs a fix only after a person approves it. Here the bot runs the on-call app for you, from the alert's thread:

```text
@Teleport Beams Bot investigate
@Teleport Beams Bot submit
@Teleport Beams Bot run
@Teleport Beams Bot done
```

Between `submit` and `run`, a reviewer clicks **Approve** on the access request in your approvals channel.

## How it works

- **Alert.** Alertmanager posts each alert to the alerts channel as its own message, with the alert's fingerprint.
- **`investigate`.** The bot reads the message at the top of the thread and takes the fingerprint. It starts a beam for the thread from the `slack-sre` phase, as you, with `beam-user` and `oncall-reader`. Only the fingerprint comes from Slack. In that beam, `oncall` fetches the firing alert with that fingerprint from Alertmanager through Teleport. It then starts the investigator beam from the on-call guide. When the investigation ends, the bot posts the draft change request or the conclusion in the thread.
- **`submit`.** The investigator starts the executor beam, which asks Teleport for `oncall-writer`. The bot posts that access request in the approvals channel with **Approve** and **Deny** buttons.
- **Review.** A reviewer clicks **Approve**. The bot submits the review on the reviewer's behalf, so Teleport checks the reviewer's own roles and records the reviewer's name.
- **`run`.** The executor checks the approval, then runs each step and its `verify` command, and rolls back if a step fails. The bot posts the output in the thread.
- **`done`.** The bot removes the executor, the investigator and the thread's beam, and posts the executor's step summary in the thread as the incident record.

Every command runs as the Slack user who typed it, through that person's delegation session. The bot matches each command as a fixed word, and no model decides what it runs. A model runs only in the investigator, with read-only access.

## Prerequisites

- You've finished [Slack: Run agents in your beams](https://github.com/gravitational/teleport-toys/tree/main/beams-slack-plugin). The bot runs, and every engineer who will type commands has connected their Slack account ([step 5](https://github.com/gravitational/teleport-toys/tree/main/beams-slack-plugin#5-connect-your-slack-account)).
- You've finished steps [1](https://github.com/gravitational/teleport-toys/tree/main/beams-oncall#1-create-the-roles) and [2](https://github.com/gravitational/teleport-toys/tree/main/beams-oncall#2-build-the-tools-phase) of [beams-oncall](https://github.com/gravitational/teleport-toys/tree/main/beams-oncall). The three roles exist, each engineer holds `oncall-reader`, and the `oncall-tools` phase is built. You don't need the app on your computer, so skip step 3.
- Alertmanager from the kube-prometheus-stack Helm chart, installed as release `monitoring` in namespace `monitoring`, as in the on-call guide. You also need `helm` and `kubectl` with admin access to that cluster, `jq`, and Node.js for the demo alert.
- Reviewers whose Slack email address is their Teleport username, who hold `oncall-reviewer`, and who don't hold `oncall-reader` or `oncall-writer`. An SSO user's Teleport user is temporary, so they can review from Slack only until it expires. Then they sign in to Teleport again.
- Two Slack channels: one for alerts, and one for access requests. This guide calls them `#sre-alerts` and `#sre-approvals`.

**Install the client tools and sign in**

Beams is a [Teleport](https://goteleport.com) project and uses [official Teleport client tools](https://goteleport.com/download/client-tools/). Cluster: `example.beams.run`. Edit this example to use your cluster name. Add `--auth=passwordless` for a passkey, or `--user=you@example.com` for a password and MFA.

**Local terminal**

```sh
tsh version
tsh login --proxy='example.beams.run'
```

## 1. Build the SRE phase

The thread's beam starts from the `slack-sre` phase. [phase.yaml](https://github.com/gravitational/teleport-toys/blob/main/beams-slack-sre/phase.yaml) builds it in two stages on top of `oncall-tools`. `slack-sre-files` copies the `beams-oncall` folder from your clone into the image. `slack-sre` installs its dependencies, prebuilds the app, and puts `oncall` on the `PATH`.

If you ran `npm ci` in `beams-oncall` for the on-call guide, delete `beams-oncall/node_modules` first. The build installs its own, and the copy would upload yours. Update your clone of the repository, then build the phase from its top folder:

**Local terminal**

```sh
cd teleport-toys
git pull
tsh phase apply -f beams-slack-sre/phase.yaml --no-console
```

The command prints `Stage 1/2: copy Phase "slack-sre-files"` and `Stage 2/2: rebuild Phase "slack-sre"`, then `Applied 2 Phases.` when the image is ready, about a minute later.

The image holds the `beams-oncall` folder as it was when you ran the command, runbooks included. Run the command again after you change a runbook.

## 2. Update the Slack app

1. At <https://api.slack.com/apps>, open **Teleport Beams Bot**, then **App Manifest**. Check that `interactivity` has `is_enabled: true`, which the **Approve** and **Deny** buttons need. If it's `false`, your app predates this guide. Replace the manifest with the contents of `beams-slack-plugin/slack-app-manifest.yaml` from your updated clone, and click **Save Changes**. The bot reads the message at the top of a thread with the history scopes it already has.
2. The bot reads and posts only in channels it belongs to. Invite it to both channels:

   ```text
   /invite @Teleport Beams Bot
   ```

## 3. Configure the bot

1. Give the Teleport bot the `access-plugin-with-review` role, which lets it submit reviews in the name of any Teleport user. The bot uses it for the person who clicks a button:

   **Teleport administrator terminal**

   ```sh
   tctl bots update teleport-beams-bot --add-roles=access-plugin-with-review
   ```

2. Edit `beams-slack-plugin/config.toml` so the sections below read as shown. In a file made from the current `config.toml.example`, uncomment `enabled` and `allow_email_username_match` under `[review]`, the `[beams.sre]` and `[beams.sre.env]` lines, and the `oncall-writer` line under `[role_to_recipients]`. Each section can appear only once in the file, or the bot won't start:

   ```toml
   [review]
   app_token = "/var/lib/teleport/plugins/slack/slack-app-token"
   enabled = true
   allow_email_username_match = true

   # On-call commands in alert threads: investigate, submit, run, done.
   [beams.sre]
   phase = "slack-sre"
   roles = "beam-user,oncall-reader"
   # Settings for the oncall command in the thread's beam.
   [beams.sre.env]
   CR_KUBE_CLUSTER = "example-k8s"
   CR_ALERTMANAGER_SERVICE = "monitoring/alertmanager-operated:9093"
   CR_MODEL = "anthropic/claude-sonnet-5"
   CR_BEAM_ROLES = "beam-user,oncall-reader"
   CR_BEAM_PHASE = "oncall-tools"
   CR_APPROVAL_ROLE = "oncall-writer"

   [role_to_recipients]
   "*" = ["beams-access"]
   "oncall-writer" = ["sre-approvals"]
   ```

   `[beams.sre]` sets the phase and roles of each thread's beam. The bot passes `[beams.sre.env]` to `oncall` in that beam as environment variables, the `CR_*` settings from [step 3 of the on-call guide](https://github.com/gravitational/teleport-toys/tree/main/beams-oncall#3-set-up-the-app). Use your cluster's name in Teleport for `CR_KUBE_CLUSTER`, and a model your cluster serves for `CR_MODEL`. Never put `oncall-writer` in either list of roles.

   With `allow_email_username_match = true`, a click counts for the Teleport user whose username is the reviewer's Slack email address, the same match the bot uses for everyone else. The buttons ignore `[beams.users]`.

3. Rebuild the bot, which picks up the on-call commands if your copy predates this guide. Recreate both containers, so the bot reads the new settings and `tbot` gets the new role:

   **Local terminal**

   ```sh
   cd beams-slack-plugin
   docker compose up -d --build --force-recreate
   docker compose logs -f
   ```

   The bot is ready when the log shows `Receiving Socket Mode events`, as before. Press Ctrl-C to stop following the log.

## 4. Send alerts to Slack

Alertmanager posts to Slack with a Slack app of its own. The bot's token can read channel history and email addresses, so it stays out of the cluster.

1. At <https://api.slack.com/apps>, click **Create New App**, choose **From scratch**, name it `Alertmanager`, and pick your workspace. Under **OAuth & Permissions**, add the bot token scope `chat:write`. Click **Install to Workspace**, and copy the **Bot User OAuth Token** (`xoxb-...`).
2. Invite the app to the alerts channel:

   ```text
   /invite @Alertmanager
   ```

3. Find the alerts channel's ID. In Slack, open the channel's details. The ID, such as `C0123456789`, is at the bottom of the **About** tab. Alerts have to go to a channel both apps are in. Sent to a user ID, they land in the Alertmanager app's direct messages, where the bot can't read them.
4. Save the token in a file named `alertmanager-slack-token` with your editor, so it stays out of your shell history. Store it as a Kubernetes secret in the `monitoring` namespace, then delete the file:

   **Local terminal**

   ```sh
   kubectl -n monitoring create secret generic alertmanager-slack --from-file=token=alertmanager-slack-token
   rm alertmanager-slack-token
   ```

5. In [alertmanager-values.yaml](https://github.com/gravitational/teleport-toys/blob/main/beams-slack-sre/alertmanager-values.yaml), replace `C0123456789` with the channel's ID. The file mounts the secret, sends every alert to Slack, and uses `group_by: ['...']`, so each alert arrives as its own message, with its fingerprint. The chart's `Watchdog` alert still goes nowhere.
6. From the top folder of your clone, apply the file to the chart you already run. `--version` keeps the chart at its installed version, and `--reuse-values` keeps your other settings:

   **Local terminal**

   ```sh
   helm repo add prometheus-community https://prometheus-community.github.io/helm-charts
   version=$(helm get metadata monitoring -n monitoring -o json | jq -r .version)
   helm upgrade monitoring prometheus-community/kube-prometheus-stack -n monitoring \
     --version "$version" --reuse-values -f beams-slack-sre/alertmanager-values.yaml
   ```

   Alertmanager restarts with the new configuration and logs `Completed loading of configuration file`.

If no alert is firing, create the on-call guide's [demo alert](https://github.com/gravitational/teleport-toys/tree/main/beams-oncall#try-it-with-a-demo-alert). An alert appears in `#sre-alerts` about 30 seconds after it fires (the chart's `group_wait`), with a red bar, the alert's name as its title, and text like this one from the demo alert:

```text
Example web service has fewer than two available replicas
Namespace: oncall-example
Fingerprint: 5d07194abccb609e
```

The bot looks for the word `fingerprint` and the 16 hex characters after it, in any case, anywhere in the thread's first message.

## 5. Investigate the alert

Reply in the alert's thread:

```text
@Teleport Beams Bot investigate
```

The bot takes a message as an on-call command when the whole text after the mention is `investigate`, `submit`, `run` or `done`, in any case, or `investigate` and one more word, which must be a fingerprint. Anything longer, such as "investigate the payments alert", goes to the bot's usual work. In a channel, every on-call command needs the mention, even in a thread the bot already follows.

The bot answers each on-call command with `Just a moment while I look into this.` first. Then it replies ``Investigating alert `<fingerprint>`. This can take 20 minutes or more.`` It starts the thread's beam, which can take up to 3 minutes, then runs the investigation, which stops after 20 minutes. When it ends, the bot posts the investigation's summary and the draft change request in a code block, with the steps it would run, and ends with ``Say `submit` to file it for approval, or `done` to drop it.`` If the investigator finds that no change is needed, the bot posts its conclusion the same way and ends with ``Say `done` to clean up.``

If your delegation session is missing or has expired, the bot first sends you a new command to connect, as in [step 5 of the Slack guide](https://github.com/gravitational/teleport-toys/tree/main/beams-slack-plugin#5-connect-your-slack-account).

If the message at the top of the thread holds more than one fingerprint, the bot asks you to name one. Copy it from the message:

```text
@Teleport Beams Bot investigate <fingerprint>
```

The investigation runs in your beam, so only you can `submit`, `run` or `done` in that thread, and nobody else can start another investigation there. Anyone else who tries gets a reply that names you. To investigate again yourself, type `done` first.

## 6. Submit the change request

Read the draft. If its steps are right, submit it:

```text
@Teleport Beams Bot submit
```

Next, the bot replies ``Filing the change request. Starting the beam that will run it takes a few minutes.`` The executor beam starts and asks for `oncall-writer`. The request appears in `#sre-approvals` with **Approve** and **Deny** buttons, and the bot replies in the thread with the request's ID.

If `submit` fails after Teleport filed the request, the bot tells you, and `done` still removes the executor.

## 7. Review the request

The reviewer opens the request in `#sre-approvals` and checks it before clicking anything:

- **User** is a `bot-beam-…` user, the executor beam.
- **Role** is `oncall-writer`.
- **Reason** starts with the `run` command of each step, then `# summary:` and the change request's summary. Slack shows only the first 400 bytes of a reason. When not every step fits, the last line says how many steps aren't shown.

The preview leaves out each step's `rollback` command, manifests passed on stdin and the executor's owner list. Before approving, the reviewer opens the request with the message's **Link**, or runs `tsh request show REQUEST_ID`, and reads the whole change request. Its `executor.owners` lists the engineer, the thread's beam and the investigator.

The reviewer clicks **Approve** or **Deny**. Teleport checks the reviewer's own roles. The message's status changes to APPROVED or DENIED, the buttons go away, and a reply under the message names the reviewer. Teleport's audit log records the review under the reviewer's name, submitted by the bot.

The approval gives `oncall-writer` to the executor until 30 minutes after `submit` at most, so a slow review leaves less time to run.

### Who can approve

Approvers are people who hold `oncall-reviewer` and neither `oncall-reader` nor `oncall-writer`, such as team leads or a second rotation. Teleport blocks people from reviewing their own requests, but the executor beam files this one, so that block doesn't stop the engineer who submitted it. `oncall-reviewer` refuses anyone who could have submitted. To change who can approve, see [Who can approve a change](https://github.com/gravitational/teleport-toys/tree/main/beams-oncall#who-can-approve-a-change) in the on-call guide.

**Warning:** A review from Slack is tied to the reviewer's Slack account. It skips Teleport sign-in and MFA, so anyone who takes over a reviewer's Slack account can approve requests. A Slack admin who changes a member's email address changes whose name that member's clicks carry. Whoever holds the bot's identity can approve any `oncall-writer` request in any reviewer's name, so protect the bot's Docker volumes, which hold its identity and everyone's saved sessions, like an approver's credentials. A reviewer can still review with their own Teleport login: `tsh request review --approve REQUEST_ID`, or the request's page.

## 8. Run the change

In the alert's thread:

```text
@Teleport Beams Bot run
```

`run` waits up to 15 minutes for the approval, so you can type it before the reviewer clicks, and the bot's next reply says so. After approval, the executor runs each step and its `verify` command. If a step fails, it rolls back the completed steps in reverse order.

The bot posts nothing more until `run` ends. Then it posts the output in a code block: each command, its output, and last the change request's final state, such as `change request REQUEST_ID: COMPLETE`. Longer output keeps its last 2,800 bytes.

If the request is denied, skip to `done`.

## 9. Close the incident

```text
@Teleport Beams Bot done
```

The bot posts what `oncall teardown` prints. That's the executor's step summary: the time window, the final state, each command with its exit code, and where to look in Teleport's audit log. Teardown removes the executor. The bot then deletes the investigator and the thread's beam, and says which beams it deleted. Removing the beams doesn't undo changes in the cluster.

Teleport's audit log keeps the rest:

- Each command the bot ran, as an SSH session into the thread's beam under the engineer's name, with the whole command line, `CR_*` settings included, and its exit code. The log doesn't hold the commands' output.
- The sessions the on-call app opened between its beams.
- Every Kubernetes API call the investigator and the executor made. The executor's calls list `oncall-writer` among their roles.
- The access request with its full reason, and the review.
- Each beam's removal, and who removed it.

## Clean up

1. Type `done` in every thread that still has a beam. Remove any other beams the bot started with `tsh beams ls` and `tsh beams rm <beam-name>`.
2. Roll Alertmanager back to the release before step 4, and delete the secret. `helm history` lists the releases:

   **Local terminal**

   ```sh
   helm history monitoring -n monitoring
   helm rollback monitoring REVISION -n monitoring
   kubectl -n monitoring delete secret alertmanager-slack
   ```

3. Delete the `Alertmanager` app at <https://api.slack.com/apps>. If you keep the bot, remove it from both channels.
4. In `beams-slack-plugin/config.toml`, comment out the `[beams.sre]` and `[beams.sre.env]` lines and `enabled` and `allow_email_username_match` under `[review]`, and delete the `oncall-writer` line in `[role_to_recipients]`. Keep `app_token`, which the bot needs for its Slack connection. If you use Slack reviews for other requests, keep `[review]` and the bot's role as they are. Otherwise set the bot's roles back. Then restart the bot from the `beams-slack-plugin` folder:

   **Teleport administrator terminal**

   ```sh
   tctl bots update teleport-beams-bot --set-roles=access-plugin,beam-user
   ```

   **Local terminal**

   ```sh
   docker compose up -d --force-recreate
   ```

5. Delete the two phases from step 1, `slack-sre` first, since it builds on `slack-sre-files`. Delete both before `oncall-tools`, which they build on:

   **Local terminal**

   ```sh
   tsh phase rm slack-sre
   tsh phase rm slack-sre-files
   ```

To remove the roles, the `oncall-tools` phase and the Kubernetes bindings, follow [Clean up in the on-call guide](https://github.com/gravitational/teleport-toys/tree/main/beams-oncall#clean-up). To remove the bot, follow [Clean up in the Slack guide](https://github.com/gravitational/teleport-toys/tree/main/beams-slack-plugin#clean-up).

## Troubleshooting

- **The request has no Approve or Deny buttons.** `enabled = true` is missing from `[review]`.
- **A click shows an error, and the bot logs nothing.** Interactivity is off in the Slack app. Update the manifest as in step 2.
- **Every click gets `Request has already been resolved or expired`.** The reviewer's Slack email isn't a Teleport username, or the reviewer's SSO user has expired, so they sign in to Teleport again. The buttons ignore `[beams.users]`.
- **A click gets the reply `Insufficient permissions to review request`.** The reviewer lacks `oncall-reviewer` or holds `oncall-reader`, or the Teleport bot lacks `access-plugin-with-review`.
- **The request never appears in `#sre-approvals`.** Invite the bot to the channel, and check that `[role_to_recipients]` maps `oncall-writer` to it.
- **The bot logs `Failed to post one or more messages` when a change request is filed, and `user was not found, cant directly notify` after each review.** The bot also tries to message whoever filed a request, and here that's the executor beam, which has no Slack account. The request still reaches `#sre-approvals`, so you can ignore these lines.
- **No alerts appear in `#sre-alerts`.** Read Alertmanager's log with `kubectl -n monitoring logs -l app.kubernetes.io/name=alertmanager -c alertmanager`. A `Notify failed` line ends with Slack's error: `invalid_auth` means the token in the secret is wrong. Invite the Alertmanager app to the channel if it isn't there.
- **``I couldn't find an alert fingerprint at the top of this thread.``** Type the command in the thread of an Alertmanager message, or name the fingerprint: `investigate <fingerprint>`.
- **`no firing alert with fingerprint ... in Alertmanager ...`.** The alert has resolved, or it's silenced or inhibited. Only firing alerts can be investigated. Type `done` to remove the thread's beam.
- **`stopped waiting for approval of request ... after 15 minutes`.** Nobody reviewed the request in time. After a reviewer approves it, type `run` again.
- **`access request expired at ...`.** The approval ran out before every step ran. The thread keeps its old request, so `submit` won't file another. Type `done`, then `investigate` and `submit` again.
- **The investigation fails.** The investigator works as it does in the on-call guide, and so do its errors. See [Troubleshooting in the on-call guide](https://github.com/gravitational/teleport-toys/tree/main/beams-oncall#troubleshooting).

## Limitations

- **A review from Slack carries no reason.** The button records only who approved or denied, and when.
- **The draft can't be edited in Slack.** If a step is wrong, don't submit it. Type `done`, which removes the investigator and the thread's beam, improve the runbook, build the phase again (step 1), and investigate again.
- **Only the engineer who typed `investigate` can go on with it.** Nobody can take it over, because it runs in that engineer's beam.
- **One request per thread at a time.** An investigation can take 20 minutes, and `run` can wait 15 for approval. If you send more in that thread meanwhile, the bot keeps only the newest message and runs it next, as the [Slack guide](https://github.com/gravitational/teleport-toys/tree/main/beams-slack-plugin#limitations) describes.
- **A cluster or role with `disconnect_expired_cert: true` cuts off commands that outlast the bot's per-command certificate.** The certificate lasts `identity_ttl` under `[beams]`, 15 minutes by default, and an investigation can take 20. Set `identity_ttl = "1h"`, the maximum.
- **Everything the bot posts stays in the alert thread.** Every member of the alerts channel can read the draft, its audit evidence with Teleport usernames, the run output and the step summary, and Slack keeps them.
- **The summary in the thread is the only incident record.** The executor's full log and journal go away with its beam, and a summary longer than 2,800 bytes is cut off. Slack shows the summary's `#` headings as typed.
- **The alert's title links to Alertmanager's address inside the cluster,** such as `http://monitoring-kube-prometheus-alertmanager.monitoring:9093`, which doesn't open from Slack.
- **The thread's beam expires after 11 hours, like any beam.** Type `done` before then. After it expires, `done` can't save the change request's log or post its summary, but it still deletes the executor and the investigator.
- **The on-call app's limitations apply.** Approval gives `oncall-writer` to whoever asked, and a beam's owners can open a shell in it. See [Limitations in the on-call guide](https://github.com/gravitational/teleport-toys/tree/main/beams-oncall#limitations).

## What's next?

- Write runbooks for your alerts in `beams-oncall/runbooks/`, as the [on-call guide](https://github.com/gravitational/teleport-toys/tree/main/beams-oncall#whats-next) describes, then build the `slack-sre` phase again.
- Bind reviewers by Slack user ID instead of email. Slack admins can change a member's email, and a user ID can't be reassigned. Set `slack_user_id_trait` in `[review]` and give each reviewer that trait. See Teleport's [Slack native reviews](https://goteleport.com/docs/identity-governance/access-requests/plugins/slack-review/).
- Move this flow to Beams [execution plans](https://www.beams.run/docs/identity/execution-plans/) once they ship. They do the on-call executor's job in Beams itself. An agent proposes a plan, a person or a model reviews it, and only an executor beam gets access after approval.
