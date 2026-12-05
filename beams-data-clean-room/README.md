# Data clean room

Analyze sensitive HR data in a disposable beam and release only privacy-checked, org-level results.

A small web app on your computer sends HR data into a fresh worker beam for each run. A fixed script computes org-health measures there, and Claude writes insights from those measures. The app copies the measures and Claude's reply back to your computer, and a privacy gate in the app checks every string before it is shown or saved. Then the app deletes the beam and prints a receipt of what went in and what came out.

All data in this repository is fictional. The measures, thresholds and privacy rules are a starting point, not HR or legal advice. Before you use real HR data, review the project with your HR, legal, privacy and security teams, and check the laws and policies that apply to you, such as data protection, employment and works council rules.

## How it works

- Each run starts a new worker beam from the `clean-room-worker` phase, an image that holds the metrics script and the playbook Claude follows, and no data. The beam gets only the `beam-user` role, or the roles you choose, and none of your connected accounts.
- The app copies the data into the beam: the sample CSV, or a view with no names that the beam reads from PostgreSQL through Teleport.
- `worker/compute_metrics.py` computes 14 measures per org inside the beam. It hides any number that describes fewer than 5 people, including one you could work out by subtracting two released numbers.
- In an Org Health run, the app deletes the raw data from the beam. Claude then writes up to 3 insights per org from the measures and `worker/playbook.md`, with read-only tools.
- A privacy gate in the app checks every string before release. It blocks employee and manager codes, dollar amounts, phrases about small groups ("two engineers", "3 in Sales left this year"), and SSN, bank and email patterns. In an Org Health run, Claude gets the reason and up to 3 tries.
- The app deletes the beam, confirms with `tsh beams ls` that it's gone, and prints a receipt.

## Prerequisites

- A cluster with Beams enabled, and the `beam-user` role, so you can create beams and phases and delegate `beam-user` to a beam.
- macOS or Linux, Python 3 with the `venv` module, and git.
- For steps 6 to 8 only: permission to create roles and edit your own user, for example with the `editor` role, and `jq`.

**Install the client tools and sign in**

Beams is a [Teleport](https://goteleport.com) project and uses [official Teleport client tools](https://goteleport.com/download/client-tools/), version 18.11.10 or later. Cluster: `example.beams.run`. Edit this example to use your cluster name. Add `--auth=passwordless` for a passkey, or `--user=you@example.com` for a password and MFA.

**Local terminal**

```sh
tsh version
tsh login --proxy='example.beams.run'
```

## 1. Get the code

**Local terminal**

```sh
git clone https://github.com/gravitational/teleport-toys.git
cd teleport-toys/beams-data-clean-room
python3 -m venv .venv
source .venv/bin/activate
pip install flask
```

## 2. Build the worker image

A phase is a beam image that Beams builds from a YAML file. Every beam you start from it gets the same files. `phase.yaml` copies the `worker` folder into `/opt/clean-room` in the image, and nothing else from this repository. No data goes into the image.

**Local terminal**

```sh
tsh phase apply -f phase.yaml
```

The command streams build logs and returns when the image is ready. A phase build gets every role you can delegate. The builds in this guide use no Teleport access, and `tsh phase add --roles` narrows a phase's build roles.

Rebuild the image the same way after any change in `worker/`. At the start of each Org Health run, the app compares the image's files with the ones in the repository. If they differ, it stops before any data goes into the beam.

## 3. Start the app

**Local terminal**

```sh
python3 app.py
```

```text
Clean Room running on http://127.0.0.1:8080
Worker beams start from the clean-room-worker image (Phase) with roles beam-user. Rebuild after editing worker/: tsh phase apply -f phase.yaml
```

Open http://localhost:8080. The app has no login, so it listens only on `127.0.0.1`.

To watch worker beams appear and disappear, run `tsh beams ls` in a second terminal.

## 4. Run the Org Health Dashboard

Click **Run Org Health Dashboard**. The app runs on about 300 fictional employees in 5 orgs, and the page shows each step as it happens in the beam. A run takes about 2 minutes.

If the gate blocks Claude's first draft, the page shows the rule that fired, for example `Product insight 2 what: reference to a very small group`, and Claude tries again. The page never shows the blocked text.

Each org then gets a red, yellow and green scorecard and up to 3 insights. Red measures show as **Act**, and hidden numbers show as **Suppressed (<5)**. The sample data has problems planted in it. At its reference date, 2026-10-01, you should see these:

| Org | Red flags | Suppressed |
| --- | --- | --- |
| Engineering | Regretted attrition (R2), top performers paid low (C2) | R1, R4, C4 |
| Product | Narrow spans (M1), very small teams (M2), manager churn (M3) | R1, R2, R4, P2, P3, C3 |
| Sales | First-year attrition (R3), pay compression (C3) | R1, R2, R4, M3, C2 |
| Marketing | Rating skew (P1), promotion rate (P2) | R1, R2, R4, M3, P3, C3 |
| G&A | None. This is the healthy org to compare with. | R1, R2, R4, M3, P3, C3 |

The company column hides R2, P2, C2 and C4, because together with the org figures they would reveal a suppressed number.

The run ends with a receipt. It names the beam and the image, says whether the beam's removal was confirmed, and lists the fingerprint of the data copied in, the files released and the outcome. Step 8 shows a full one. The released files are linked on the page and saved in `reports/`.

## 5. Watch the privacy gate block a report

Click **Run naive report (watch the gate)**. This run copies an 8-person salary table with the names removed into a new beam, and asks Claude for a plain summary by department and title. With 8 people, each title is one person, so any salary in the report belongs to someone.

The gate blocks the report. Which rules fire depends on Claude's reply, for example:

```text
Privacy gate blocked this output: currency amount; reference to a very small group
```

The receipt shows that nothing was released and the beam is gone. It includes these lines:

```text
  image:       clean-room-worker (Phase)
  teardown:    removed (confirmed: no longer in tsh beams ls)
  copied in:   data.csv (sha256 f7596b7f7a5288fb)
  released:    nothing
  outcome:     blocked by privacy gate, nothing released
```

Run `tsh beams ls`. No worker beam is left from either run.

## 6. Create the database roles

Steps 6 to 8 are optional. They move the Org Health data from the sample CSV to a PostgreSQL database that runs in its own beam, as in the [PostgreSQL guide](https://www.beams.run/docs/guides/postgres/). The worker beam reads a view with no names through Teleport, and the rows never reach your computer.

You need two roles:

- `clean-room-db-host` lets the database beam sign its database certificate and create its own join token. It has the same rules as the PostgreSQL guide's `postgres-demo-host` role, under its own name, so this guide never replaces or deletes that role.
- `clean-room-reader` is the only role the worker beam gets in database mode. It allows the sample database only as `readonly_analyst`, a PostgreSQL user that can read the view but not the `people` table. It also allows the cluster's LLM endpoints, so Claude can run in the beam:

```yaml
version: v8
kind: role
metadata:
  name: clean-room-reader
spec:
  allow:
    db_labels:
      env: dummy-hr
    db_users:
      - readonly_analyst
    db_names:
      - hr_demo
    app_labels:
      teleport.internal/beams/app-type: llm
```

1. Create both roles. `tctl create -f` replaces a role that already has the same name:

   **Local terminal**

   ```sh
   tctl create -f database/clean-room-db-host.yaml
   tctl create -f database/clean-room-reader.yaml
   ```

2. You can delegate only roles that you hold. Add both roles to your user while keeping your existing roles. `unique` keeps a second run from listing a role twice:

   **Local terminal**

   ```sh
   me=$(tsh status --format=json | jq -r .active.username)
   roles=$(tctl get "users/$me" --format=json | jq -r '.[0].spec.roles + ["clean-room-db-host", "clean-room-reader"] | unique | join(",")')
   tctl users update "$me" --set-roles="$roles"
   ```

3. Log in again, so that your session includes the new roles.

**Warning:** `clean-room-db-host` can create and replace join tokens of any type. Give it only to the database beam, never to a worker beam.

## 7. Start the database beam

`database/phase.yaml` is the PostgreSQL guide's phase with the sample HR data in place of its demo table. A phase stage either copies files or runs commands, so the seed file gets its own stage. It builds two phases: `clean-room-postgres-seed` holds `database/people_seed.sql`, and `clean-room-postgres` loads it into a database named `hr_demo`:

- The `people` table holds the raw data, including names, emails and SSNs.
- The `v_people_coded` view leaves those columns out and shows people and managers as short codes.
- `readonly_analyst` can read the view but not the `people` table.

Build the phases, which takes about 2 minutes, then start a beam from `clean-room-postgres`, delegating only `clean-room-db-host`:

**Local terminal**

```sh
tsh phase apply -f database/phase.yaml
tsh beams add --phase=clean-room-postgres --roles=clean-room-db-host --no-share-connected-accounts --no-console
```

Within a minute, `tsh db ls` lists `hr-demo-db` with the label `env=dummy-hr`.

Check what a worker beam can read. Start a beam with the role the app gives worker beams in step 8, and open its shell:

**Local terminal**

```sh
tsh beams add --roles=clean-room-reader --no-share-connected-accounts
```

**Inside the beam**

```sh
db="host=hr-demo-db.db.$TELEPORT_CLUSTER port=5432 user=readonly_analyst dbname=hr_demo sslmode=disable"
psql -w "$db" -c 'SELECT current_user, current_database(), count(*) FROM v_people_coded;'
psql -w "$db" -c 'SELECT full_name FROM people LIMIT 1;'
```

The view works, and the table with names doesn't:

```text
   current_user   | current_database | count
------------------+------------------+-------
 readonly_analyst | hr_demo          |   359
(1 row)

ERROR:  permission denied for table people
```

Type `exit`, then remove this beam with `tsh beams rm <beam>`, using the name in the **ID** column of `tsh beams ls`.

## 8. Run against the database

Stop the app with Ctrl+C, and start it again in database mode:

**Local terminal**

```sh
CLEAN_ROOM_DATA_SOURCE=database \
CLEAN_ROOM_BEAM_ROLES=clean-room-reader \
CLEAN_ROOM_REFERENCE_DATE=2026-10-01 \
python3 app.py
```

```text
Clean Room running on http://127.0.0.1:8080
Database mode: Org Health reads v_people_coded from hr-demo-db through Teleport.
Worker beams start from the clean-room-worker image (Phase) with roles clean-room-reader. Rebuild after editing worker/: tsh phase apply -f phase.yaml
```

`CLEAN_ROOM_REFERENCE_DATE` keeps the sample's date, so the dashboard matches step 4. Without it, database mode uses the latest quarter start.

Click **Run Org Health Dashboard**. The page says `Pulling the no-names view from hr-demo-db through Teleport, inside the beam...`, and the dashboard matches step 4. The receipt now names the database instead of the CSV file:

```text
RUN RECEIPT
  beam:        early-trace
  image:       clean-room-worker (Phase, toolkit matches repo)
  started:     2026-12-05 01:50:00 UTC
  teardown:    removed (confirmed: no longer in tsh beams ls)
  destroyed:   2026-12-05 01:51:43 UTC
  copied in:   hr-demo-db/v_people_coded via Teleport, 359 rows (sha256 e08998314bd575f4)
  released:    dashboard.html, insights.json, metrics.json
  outcome:     released
  query audit: see the Teleport audit log for this beam's session
```

The naive report still uses its sample CSV.

To use your own HR data:

1. [Enroll your database in Teleport](https://goteleport.com/docs/enroll-resources/database-access/enrollment/).
2. Create a view with the columns in `worker/playbook.md`, section 3. Leave out names, emails, government IDs and bank details.
3. Make the codes from a secret salt that the agent and the read-only user can't read. The sample codes come from a public salt, `md5('lark-' || emp_id)`, so anyone can rebuild them.
4. Grant `SELECT` on the view, and only the view, to a read-only user.
5. Change the labels, user and database name in `clean-room-reader`, and set the `CLEAN_ROOM_DB` settings below.

## Settings

| Setting | Default | Meaning |
| --- | --- | --- |
| `CLEAN_ROOM_PHASE` | `clean-room-worker` | Phase that worker beams start from. |
| `CLEAN_ROOM_BEAM_ROLES` | `beam-user` | Comma-separated roles each worker beam gets. Empty also means `beam-user`. |
| `CLEAN_ROOM_DATA_SOURCE` | `csv` | `csv` copies the sample file in. `database` reads the view through Teleport. |
| `CLEAN_ROOM_DB` | `hr-demo-db` | Database name in `tsh db ls`. |
| `CLEAN_ROOM_DB_USER`, `CLEAN_ROOM_DB_NAME`, `CLEAN_ROOM_DB_VIEW` | `readonly_analyst`, `hr_demo`, `v_people_coded` | PostgreSQL user, database and view. |
| `CLEAN_ROOM_REFERENCE_DATE` | `2026-10-01` for the sample CSV, the latest quarter start for a database | Date the "last 12 months" measures count back from. It must be the first day of a quarter. |
| `CLEAN_ROOM_PORT` | `8080` | Port the app listens on. |
| `CLEAN_ROOM_LOCAL` | off | `1` runs practice mode, without beams or Claude. |

## Customize the measures

| To change | Edit | Keep in sync with |
| --- | --- | --- |
| Measures, definitions, thresholds | `worker/playbook.md` | `worker/compute_metrics.py`, which computes the numbers and the red, yellow and green cutoffs |
| Org names | `ORGS` in `worker/compute_metrics.py` | `ORGS` in `app.py`, and your data's `org` values |
| Measures the app releases | `METRIC_IDS` in `app.py` | `THRESHOLDS` in `worker/compute_metrics.py`. The app drops anything it doesn't list. |
| Rating scale (top performer) | `TOP` in `worker/compute_metrics.py` | The scale in `worker/playbook.md`, section 3 |
| Minimum group size | `MIN_GROUP` in `worker/compute_metrics.py` | `MIN_GROUP` in `app.py` |
| Privacy gate rules | The pattern lists in `app.py` | `worker/playbook.md`, section 5 |
| Subtraction checks | `protect_company()` and `HEADCOUNT_N` in `worker/compute_metrics.py` | `subtraction_check()`, `ADDITIVE_N`, `HEADCOUNT_N` and `PLAIN_RATES` in `app.py`. A new measure goes in these lists, and its `groups=` argument lists every group its value reveals. |

Try a change without beams in practice mode. It runs every step on your computer, with placeholder insights instead of Claude:

**Local terminal**

```sh
CLEAN_ROOM_LOCAL=1 python3 app.py
```

The page header says `Practice mode: no beams, placeholder insights instead of Claude`.

Then rebuild the worker image with `tsh phase apply -f phase.yaml`. Run the tests with `python3 test_privacy.py` in this folder, with Flask installed.

## Troubleshooting

- **`unknown long flag '--roles'` or `'--phase'`.** Your `tsh` is older than 18.11.10. Install the current client tools.
- **`The clean-room-worker image is out of date`.** The image's files differ from `worker/`. Rebuild it with `tsh phase apply -f phase.yaml`.
- **`couldn't read the worker toolkit` with `Permission denied`.** The image keeps each file's permissions. Run `chmod -R a+rX worker`, then rebuild the image.
- **`tsh phase apply` says `You do not have permission to delegate the following roles`.** A phase keeps the roles you held when you first built it. If one of them has since been taken off your user, delete the phase with `tsh phase rm` (a database phase before its seed phase) and build it again.
- **`Claude failed inside the beam (exit 1)`.** The beam's Claude Code may be too old for `--restricted`. Check with `claude --help` in a new beam.
- **`Port 8080 is in use by another program`.** Start the app on another port, for example `CLEAN_ROOM_PORT=8090 python3 app.py`, and open that port.
- **The receipt says `teardown: NOT removed`.** Run the `tsh beams rm` command it prints.
- **`hr-demo-db` doesn't appear in `tsh db ls`.** Read the setup log in the database beam with `tsh beams exec <database-beam> -- beamctl logs database-setup`.
- **`database pull failed inside the beam`.** psql failed in the worker beam. The app hides psql's message, because it can quote values from your view. To see it, run the psql check from step 7 in a beam with the same roles.
- **`couldn't reach hr-demo-db from the beam within 90 s`.** The worker beam has no role that allows the database. Check that `CLEAN_ROOM_BEAM_ROLES` includes `clean-room-reader`, and that `tsh db ls` lists `hr-demo-db`.

## Limitations

- **An agent can get past the gate on purpose.** Look-alike letters or shortened codes can slip through. The gate also doesn't detect names, so keep them out of the data with the view.
- **Beams can reach the public internet.** The gate controls what the app releases, but it can't stop an agent in the beam from sending data out. See [Egress](https://www.beams.run/docs/runtime/egress/).
- **Two dashboards can single people out.** If only a few people joined, left or were promoted in an org during a quarter, the difference between two quarters' dashboards may describe them. In database mode, running a quarter again after back-dated changes can do the same. Release one dashboard per quarter, and limit who can run the app.
- **The sample database resets.** Its beam ends after at most 11 hours, and a new one starts again from the sample data.

## Clean up

1. Delete the worker image, and the released files on your computer:

   **Local terminal**

   ```sh
   tsh phase rm clean-room-worker
   rm -rf reports
   ```

2. If you did steps 6 to 8, delete the database beam and its two phases, `clean-room-postgres` first:

   **Local terminal**

   ```sh
   tsh beams ls
   tsh beams rm <database-beam>
   tsh phase rm clean-room-postgres
   tsh phase rm clean-room-postgres-seed
   ```

   `hr-demo-db` can stay in `tsh db ls` for about 20 minutes after its beam is gone.

3. Remove the roles from your user, then delete them:

   **Local terminal**

   ```sh
   me=$(tsh status --format=json | jq -r .active.username)
   roles=$(tctl get "users/$me" --format=json | jq -r '[.[0].spec.roles[] | select(. != "clean-room-db-host" and . != "clean-room-reader")] | join(",")')
   tctl users update "$me" --set-roles="$roles"
   tctl rm roles/clean-room-db-host
   tctl rm roles/clean-room-reader
   ```

The database beam's join token expires 12 hours after the beam starts. To delete it sooner:

**Local terminal**

```sh
tctl get tokens --format=json | jq -r '.[].metadata.name | select(startswith("clean-room-postgres-"))'
tctl rm token/TOKEN_NAME
```

## What's next?

- See how the database beam signs its certificate and joins your cluster: [PostgreSQL](https://www.beams.run/docs/guides/postgres/).
- Connect a beam to a database you already run: [Databases](https://www.beams.run/docs/connectivity/databases/).
- Choose which roles a beam gets: [Delegation](https://www.beams.run/docs/identity/delegation/).
- Build your own images: [Phases](https://www.beams.run/docs/phases/getting-started/).
