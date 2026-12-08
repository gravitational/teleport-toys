# Slack: Run agents in your beams

Ask for work in Slack. A bot does it in one of your beams, as you, and asks before it changes anything.

Teleport Beams Bot runs Claude Code or Codex in your beams from a Slack thread. Mention it with a task, read its plan, and reply "yes". It does the work and replies with the result or a link to a page it published. It also answers quick questions without a beam, and lists, creates and deletes your beams.

> @Teleport Beams Bot build a status page for our API and publish it

Every action runs under the Teleport identity of the person who asked. The bot reaches only what that person can reach, the beams it creates belong to them, and Teleport's audit log records each step under their name.

## How it works

The bot is Teleport's Slack access plugin with a Beams app added. It runs in Docker Compose next to `tbot`, which keeps the bot's Machine ID identity current. It connects to Slack over Socket Mode, so it needs no inbound port or public URL.

The bot never acts on beams as itself:

1. It matches each Slack user to the Teleport user with the same email address. That user needs the role set in `required_role`, which is `beam-user` in the example config.
2. The first time someone asks for work, the bot sends them a `tsh delegation create-session` command in a direct message. Only the user can create that session, and Teleport asks for MFA. The user replies with the session ID.
3. For each command, the bot uses the session to get a short-lived certificate for that user, then runs `tsh` as them. Quick answers go to the cluster's `anthropic` or `openai` app with the same kind of certificate.

Claude Code starts in plan mode and changes nothing until the user approves its plan.

To reach the bot, mention it, send it a direct message, start a channel message with "Teleport Beams Bot", or reply in a thread it's working in. Besides work in a beam, you can ask it to:

- **Use Codex.** Start with "use codex to ...". Codex works without a plan step.
- **Read attachments.** The bot copies attached files into the beam under `/tmp/slack-attachments/`. Small images also go to the model.
- **Answer a quick question.** "What's the curl command to check a site's certificate?" goes to the cluster's `anthropic` app (`openai` after "use codex"), with no beam. If the model finds that the request needs a computer, it hands it to a beam along with the conversation so far.
- **Tell someone.** In a new thread, `tell <name> the site is down` posts the message right away, in the thread or as a direct message. When the request also needs work in a beam, or the thread already works in one, the agent in the beam sends the message when its run finishes. With Claude Code, that is the run after you approve the plan.
- **Manage beams.** "How many beams do I have?", "create a new beam", `delete <beam-name>`, "delete this beam" or "delete all my beams".

## Prerequisites

- A Beams cluster, and permission to create bots and join tokens.
- A Slack workspace where you can install apps.
- Docker with Compose, on a machine that stays on. The bot runs all the time, and beams expire after 11 hours, so it can't run in a beam.
- For each person who will use the bot: a Teleport user whose username is their Slack email address and who has the `beam-user` role, and `tsh` with MFA on their computer.
- Someone who signs in with SSO has to sign in to Teleport once before the bot can find them. If your usernames aren't email addresses, map Slack users to Teleport users in `[beams.users]` (see [Settings](#settings)).

**Install the client tools and sign in**

Beams is a [Teleport](https://goteleport.com) project and uses [official Teleport client tools](https://goteleport.com/download/client-tools/), which include `tsh` and `tctl`. Cluster: `example.beams.run`. Edit this example to use your cluster name. Add `--auth=passwordless` for a passkey, or `--user=you@example.com` for a password and MFA.

**Local terminal**

```sh
tsh version
tsh login --proxy='example.beams.run'
```

## 1. Create the Slack app

Clone the repository. It holds the Slack app manifest and icon that this step uses.

**Local terminal**

```sh
git clone https://github.com/gravitational/teleport-toys.git
cd teleport-toys/beams-slack-plugin
```

1. At <https://api.slack.com/apps>, click **Create New App**, choose **From a manifest**, pick your workspace, and paste the contents of `slack-app-manifest.yaml`.
2. Under **Basic Information → App-Level Tokens**, generate a token with the `connections:write` scope. Copy the `xapp-...` token.
3. Under **Basic Information → Display Information**, upload `assets/icon.png` as the app icon.
4. Click **Install to Workspace**. Under **OAuth & Permissions**, copy the **Bot User OAuth Token** (`xoxb-...`).

## 2. Create the Teleport bot

The bot gets `access-plugin`, which lets it look up Teleport users by email address, and `beam-user`.

**Teleport administrator terminal**

```sh
tctl bots add teleport-beams-bot --roles=access-plugin,beam-user
```

The command prints a join token. Copy it for the next step. `tbot` uses it only for its first join.

## 3. Configure the bot

In the `beams-slack-plugin` folder:

**Local terminal**

```sh
cp config.toml.example config.toml
```

In `config.toml` and `tbot.yaml`, replace `example.beams.run` with your cluster's address. Then save your two Slack tokens and the join token:

```sh
mkdir -p secrets
printf '%s' 'xoxb-...'     > secrets/slack-bot-token
printf '%s' 'xapp-...'     > secrets/slack-app-token
printf '%s' '<join-token>' > secrets/tbot-token
```

Git ignores `config.toml` and `secrets/`, so the tokens stay out of commits.

## 4. Start the bot

**Local terminal**

```sh
docker compose up -d --build
docker compose logs -f
```

The first build clones Teleport and takes a few minutes. On the first start the plugin may exit with `identity: no such file or directory` until `tbot` writes its identity. Docker restarts it, and it connects once the identity is there. The bot is ready when the log shows `Receiving Socket Mode events`. Press Ctrl-C to stop following the log. The bot keeps running.

## 5. Connect your Slack account

In a Slack channel, invite the bot and ask it for something you can open:

```text
/invite @Teleport Beams Bot
@Teleport Beams Bot build a web page that says Hello from Slack, and publish it
```

The first time, the bot says in the thread that it sent you a direct message. The message holds a command like this one:

```sh
tsh delegation create-session --proxy=example.beams.run:443 --user=you@example.com --bot=teleport-beams-bot --allow-all --session-ttl=168h
```

Run it on your computer. Teleport asks for MFA and prints a session ID. Reply to the bot's direct message with that ID, and the bot picks up your request in its thread. `/beams connect <session-id>` works too.

The session lasts 7 days, the most Teleport allows. Each person who uses the bot does this once. When the session expires, the bot sends a new command.

## 6. Approve the plan and open the result

The bot works in your newest beam. If you have none, it creates one first, and a new beam can take up to 3 minutes to accept connections. Claude Code then looks at your request in plan mode and replies with a plan that ends with this line:

```text
Reply *yes* to go ahead, or tell me what to change.
```

Reply "yes" to go ahead, "no" to cancel, or anything else to change the plan.

When the work is done, the bot replies with a link to the published page. Open it. Teleport serves it like any other app, so only people whose roles allow it can open it.

Check that the beam belongs to you:

**Local terminal**

```sh
tsh beams ls
```

The beam the bot worked in is in your list. Reply in the same thread to keep going ("make the heading bigger"). The bot stays in the same beam and the agent remembers the conversation.

## Slash commands

The bot's replies to `/beams` are visible only to you.

| Command | What it does |
| --- | --- |
| `/beams help` | Lists these commands |
| `/beams connect [<session-id>]` | Saves a session ID, or with no ID sends you the command that creates one |
| `/beams disconnect` | Makes the bot forget your session |
| `/beams status` | Shows whether you're connected, and as which Teleport user |
| `/beams ls` | Lists your beams |
| `/beams add [--region=<region>] [--phase=<phase>]` | Creates a beam, from a phase if you name one |
| `/beams exec <name> <command...>` | Runs a shell command in a beam |
| `/beams claude <name> [--continue] <prompt...>` | Runs Claude Code in a beam, with no plan step |
| `/beams codex <name> [--continue] <prompt...>` | Runs Codex in a beam |
| `/beams publish <name> [--tcp]` | Publishes the beam's port 8080 |
| `/beams unpublish <name>` | Stops publishing |
| `/beams rm <name>` | Deletes a beam |

`exec` runs a single shell string, so quote commands that use `&&` or pipes, and put a command's flags after `--`, as in `/beams exec <name> -- ls -la`.

## Settings

All settings are under `[beams]` in `config.toml`. These are the ones you might change. The rest have working defaults.

| Key | Default | What it does |
| --- | --- | --- |
| `bot_name` | none, required | The Teleport bot from step 2 |
| `required_role` | none | The role a Slack user's Teleport user needs. The example sets `beam-user`. |
| `[beams.users]` | none | `"<slack-user-id>" = "<teleport-user>"` pairs for users whose Teleport username isn't their Slack email. These users skip the role check. |
| `chat_claude_model`, `chat_codex_model` | the first model the cluster's app lists | Models for quick answers |
| `disable_chat` | `false` | Sends every request to a beam |
| `delegation_ttl` | `168h` | Session length in the command the bot sends |
| `[beams.sre]` `phase` | none | Turns on the on-call commands `investigate`, `submit`, `run` and `done` in alert threads, and starts each thread's beam from this phase. The commands need a mention or a DM, even in a thread the bot follows. Other requests use a beam from this phase only when they name it. The [Teleport Slack SRE](https://github.com/gravitational/teleport-toys/tree/main/beams-slack-sre) guide sets this up. |
| `[beams.sre]` `roles` | the default roles for new beams | Comma-separated roles for each thread's beam |
| `[beams.sre.env]` | none | `CR_*` settings for the `oncall` command in the thread's beam |

You need `required_role`, `[beams.users]`, or both. Restart the bot after a change with `docker compose restart`.

## Approve access requests in Slack

The bot posts each new Teleport access request to the channels in `[role_to_recipients]`. With review on, those messages get **Approve** and **Deny** buttons. A click submits the review in Teleport on behalf of the person who clicked, so their own roles decide whether they may review it, and Teleport records their name.

1. Give the Teleport bot the role that may submit reviews for other users:

   **Teleport administrator terminal**

   ```sh
   tctl bots update teleport-beams-bot --add-roles=access-plugin-with-review
   ```

2. In `config.toml`, under `[review]`, uncomment `enabled = true` and `allow_email_username_match = true`. With that second line, a click counts for the Teleport user whose username is exactly the clicker's Slack email address. The buttons ignore `[beams.users]`, so someone mapped only there gets `Request has already been resolved or expired` on every click. To match by Slack user ID instead, give each Teleport user a trait that holds their Slack user ID, and set `slack_user_id_trait` under `[review]` to the trait's name. The buttons check that trait first.
3. Invite the bot to each channel in `[role_to_recipients]`, for example `/invite @Teleport Beams Bot`.
4. Restart the bot with `docker compose restart`.

A reviewer whose roles can't review the request gets `Insufficient permissions to review request`, visible only to them.

## Security and audit

- Teleport roles and beam ownership apply, because every command runs as the user who asked. The bot writes each per-command certificate to a temporary file only it can read, and deletes it after use.
- Work in a beam is an SSH command, so Teleport's audit log records the full command, prompt included. Quick answers show up as app sessions, and the bot also writes each question and answer into the user's newest beam so the text reaches the audit log.
- The bot logs one `Beams bot request` line per request: who asked, the Teleport user it ran as, the kind of request and the request text. Set `omit_request_text = true` to leave the text out. Session IDs are never logged.
- With review on, a click on **Approve** counts as a Teleport review by the Teleport user matched to the Slack account. Teleport asks for no sign-in or MFA, so whoever controls a Slack account can approve requests as that Teleport user. The `access-plugin-with-review` role lets the bot submit reviews for any user (`submit_for_users: ["*"]`), so whoever holds the bot's identity file can approve requests in the name of anyone whose roles allow the review.
- After you approve a plan, Claude Code runs with permission checks off, so it uses any tool without asking. Codex, `/beams claude` and `/beams codex` run that way from the start. Whoever writes a prompt can reach anything the beam can reach, so give `beam-user` only to people you would trust with a shell in a beam.

## Troubleshooting

- **`no Teleport user "<email>"; sign in to Teleport once, then retry`.** No Teleport user has that Slack email address. SSO users must sign in once. If the username is something else, add the Slack user to `[beams.users]`.
- **`Teleport user "<email>" does not have the "beam-user" role`.** Give the user the role, or change `required_role`.
- **`your Slack profile has no email address`, or `Slack did not return the file; the app needs the files:read scope`.** The Slack app is missing a scope. Compare its scopes with [`slack-app-manifest.yaml`](https://github.com/gravitational/teleport-toys/blob/main/beams-slack-plugin/slack-app-manifest.yaml) and reinstall it.
- **`Your authorization has expired.`** Your session ran out. Run the new command in the message, and reply with the new session ID.
- **A quick answer fails with `model API returned 400 Bad Request` and `requested model ... is not supported`.** `chat_claude_model` or `chat_codex_model` names a model your cluster doesn't have. Remove the setting, or set a model your cluster lists (see [Built-in inference](https://www.beams.run/docs/llm/built-in/)).
- **The bot never logs `Receiving Socket Mode events`.** Run `docker compose logs tbot`. If the join token expired or was already used, make a new one with `tctl bots instances add teleport-beams-bot`, save it in `secrets/tbot-token`, and run `docker compose up -d` again.
- **`API health check failed` with `invalid_auth` in the logs.** Slack refused the bot token, and the plugin keeps restarting. Check that `secrets/slack-bot-token` holds the `xoxb-...` token, not the `xapp-...` one, then run `docker compose restart`.
- **`permission denied` in the logs for `config.toml`, `tbot.yaml` or a file in `secrets/`.** Your umask made the files readable only by you, and the containers run as UID 10001. Run `sudo chown -R 10001 secrets` and `chmod a+r config.toml tbot.yaml`, then `docker compose up -d`. `config.toml` and `tbot.yaml` hold only paths, no secrets. After the `chown`, you need `sudo` to read or change files in `secrets/`, for example to save a new join token.

## Limitations

- The bot works on one request per person in each thread at a time. If you send more while it works, it keeps only the newest and runs it next.
- Replies longer than 2,800 bytes are cut off with `… output truncated`.
- `/beams disconnect` and stopping the bot don't end a session. `tsh` has no command to revoke one, so it stays valid until it expires.

## Clean up

Stop the bot and delete its volumes, which hold its identity and everyone's saved sessions:

**Local terminal**

```sh
docker compose down -v
```

Remove the Teleport bot:

**Teleport administrator terminal**

```sh
tctl bots rm teleport-beams-bot
```

Delete the Slack app at <https://api.slack.com/apps>. Remove the beams the bot made for you with `tsh beams ls` and `tsh beams rm <beam-name>`. Sessions expire on their own.

## What's next?

- Publish a service from a beam yourself, over HTTP or TCP: [Publish](https://www.beams.run/docs/runtime/publish/).
- See which models your cluster serves for quick answers: [Built-in inference](https://www.beams.run/docs/llm/built-in/).
- Let an agent ask for temporary access to a resource, with a human review: [Access requests](https://www.beams.run/docs/identity/access-requests/).
- Build your team's tools into a beam image with a [phase](https://www.beams.run/docs/phases/getting-started/). Start a beam from it with `/beams add --phase=<phase>`, then name that beam in your request.

## Development

Run the tests with `make test`. The first run clones Teleport into `.teleport/`.

## License

AGPL-3.0, the same license as the Teleport source this project extends. See [LICENSE](https://github.com/gravitational/teleport-toys/blob/main/beams-slack-plugin/LICENSE).
