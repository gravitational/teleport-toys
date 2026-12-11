# Usage

The normal workflow is deliberately small:

```sh
tsh login
swarm init
swarm experiment new my-test
# edit experiments/my-test.yaml
swarm run my-test
```

`swarm run` handles Teleport authentication checks, Beam discovery/provisioning, leases, guest runtime setup and the experiment lifecycle. Use `swarm doctor` only when you want diagnostics.

## Provider and model

Experiments record the inference choice as two separate fields: **Provider** identifies the harness/provider such as Claude or Codex, while **Model** records the concrete model ID when one is pinned. If no model is pinned, the dashboard shows **Provider default** rather than treating the provider name as a model.

## Experiments

An experiment defines the goal, world, population and independent verification.

```yaml
id: my-test
goal: >
  Describe the objective.

research:
  communication: board

verifier:
  scope: guest
  checks:
    - type: file
      path: /home/beams/swarm/work/result.txt
      nonempty: true

limits:
  agents: 2
  deadline: 20m
```

Researchers choose their own route and tools. The harness does not assign tasks or solution strategies.

Every accepted YAML field is listed in [EXPERIMENT.md](EXPERIMENT.md). There is no JSON Schema file; the contract is `Experiment.validate()` in `internal/swarm/experiment.go`.

Put the brief in `goal`. Do not add a sibling `.context.md`. `context:` is only for a rare guest-side contract that must stay off the prompt and the board.

## Prepared Beam images

A [Beam Phase](https://goteleport.com/docs/beams/#building-reusable-images-with-phases) is a reusable filesystem image. Swarm can start the controller, its successor, and researcher Beams from one, so the same tools are already installed. This needs `tsh` 18.11.9 or newer. Older clients keep the stock image.

The stock image already has Claude Code, Codex, git, curl, python3 and jq, so you need a Phase only for tools beyond those. Write a Phase file:

```yaml
version: v1
metadata:
  name: my-phase
commands:
  - comment: Tools the researchers need
    shell: |
      export DEBIAN_FRONTEND=noninteractive
      apt-get update
      apt-get install -y --no-install-recommends ripgrep
```

Commands run as root and must leave `/home` unchanged. Then build it and start from it:

```sh
swarm phase apply my-phase.yaml
swarm init --phase my-phase
```

`swarm phase apply` runs `tsh phase apply -f`. `deploy/swarm-up.sh --phase my-phase` passes the same flag through to `swarm init`.

The name is stored on the controller and used for later Beams, including the successor. An experiment can override it for its own researchers:

```yaml
id: my-test
phase: my-phase
goal: >
  Describe the objective.
```

A run reuses a live Beam only when that Beam's image matches. A Beam created from `my-phase` is not reused by an experiment that asks for the stock image, and the reverse is also true. Beams do not change image after they are created. `tsh phase snapshot` does not save changes from a Beam started with `tsh beams add`; use `tsh phase add` or `tsh phase edit` when the image itself should keep new files.

The Beams page shows each Beam's Phase. `Default` is the stock image.

## Collective knowledge propagation

Peer messages remain concise evidence on the board. Two additional collaboration surfaces are opt in:

```yaml
research:
  communication: board
  artifacts: shared
  memory: experiment
  memory_namespace: my-research-program
```

With `artifacts: shared`, files a researcher writes under `/home/beams/swarm/artifacts` are mirrored to peers under `/home/beams/swarm/shared/<researcher>/`. The supervisor transports the files without interpreting or routing their meaning.

With `memory: experiment`, reusable notes written to `/home/beams/swarm/work/MEMORY.md` are retained under the explicit memory namespace and seeded into later runs under `/home/beams/swarm/memory`. Memory is off by default, and unrelated namespaces do not inherit it.

Artifact publication/delivery and memory seeding/persistence are journaled, so they appear in normalized run traces. Neither feature assigns tasks, chooses strategies, or changes verifier truth.

## Observe and control

```sh
swarm init
# Open the printed cluster dashboard URL, then Launch swarm, Hold, Resume or Stop.
# The same verbs from the CLI:
swarm runs
swarm show run-abc
swarm tail run-abc
swarm hold run-abc
swarm resume run-abc
swarm stop run-abc
```

Multiple runs may execute concurrently. Each has an isolated run directory and leases its Beams atomically.

Select a researcher to inspect full reports and worker results, reported usage,
connection freshness, and linked evidence. “New result” is browser-tab attention;
marking it viewed cannot change a verifier result. Arrow keys navigate the
researcher list. See [Observer telemetry and suite controls](OBSERVER.md) for
coverage, timing, context/session semantics, and transport limits.

## Repeatable suites

Suites define variants and repeated trials around an experiment:

```yaml
schema_version: 1
id: collaboration-ablation
experiment: smoke-single
repeats: 10
seed: 42

variants:
  - id: solo
    agents: 1
    communication: off
  - id: collaborative
    agents: 8
    communication: board
```

Run with:

```sh
swarm suite run collaboration-ablation
swarm suite summary collaboration-ablation
```

Suites default to `order: interleaved` and `memory_policy: off`. `frozen` snapshots
each opted-in memory namespace before the first trial; `inherit` allows later
trials to receive earlier output. Standalone experiment memory is unchanged.
Variants may override `population`, `subagents`, and `deadline`; provider and
worker limits still apply. Seeds are paired across variants unless overridden.

```sh
swarm suite show runtime-ablation  # validate the plumbing fixture without models
```

The runtime ablation compares primary CLI populations and a bounded-worker
configuration. Existing infrastructure failover can change the provider used. All
model processes remain on Beams. The fixture has a visible answer and does not
measure a collaboration advantage.

A trial is valid when the harness completed normally. Failure to solve the objective is a valid failed trial. Infrastructure failures, cancellation and incomplete runs are recorded as invalid and excluded from suite success-rate denominators.

Summaries show valid/invalid counts, invalid reasons, success fractions and 95% Wilson intervals, plus median first-pass time among successful valid trials and its timing coverage. Reported resource use includes invalid trials. Configured agent-time budgets are not matched compute budgets. See [Runtime integrity](RUNTIME_INTEGRITY.md#performance-and-comparisons) for the interval assumptions.

## Grading

The primary `verifier` decides pass/fail from observable reality. Optional `graders` record additional objective scores but never replace the primary verdict.

Guest pass claims are rechecked using supervisor-held definitions before credit. Set `verifier.require_independent: true` to require the existing supervisor/external verification path; this requires at least one check in that scope. Guest votes then cannot inflate independent confirmations. The flag alone does not guarantee verifier isolation.

```yaml
graders:
  - id: service-healthy
    type: verifier
    scope: external
    checks:
      - type: http
        url: https://lab.example.test/health
        status: 200
```

## Traces and annotations

Completed runs materialize a normalized `trace.ndjson` containing observable journal events, peer messages and provider events. Hidden model reasoning is not recorded.

```sh
swarm trace run-abc
swarm annotate run-abc --label interesting --note "independent convergence"
swarm annotate run-abc --blocker missing_input --note "Required dataset is absent"
swarm annotate run-abc --resolve-blocker <observation-id> --note "Dataset supplied"
```

Annotations are human metadata and cannot change verifier truth.

Blockers require a note and support `missing_input`, `unavailable_service`, `objective_unachievable`, or `other`. Use optional `--researcher <alias>` for a current member. Active blockers appear in CLI/dashboard views; regenerate the trace after adding observations to a completed run.

## Validation

If an experiment contains a hidden oracle, validate the lab and verifier independently:

```sh
swarm experiment validate my-test
```

Researchers never receive the oracle.

## Diagnostics

```sh
swarm doctor
swarm leases
swarm status
swarm cleanup
```

Cleanup after an interrupted run is automatic: `swarm run` and `swarm dashboard` stop leftover researchers, remove the run's network rules and release its Beams, retrying with backoff. `swarm cleanup` retries now and also removes stale swarmlab network rules from idle Beams.

## Running the supervisor on a controller Beam

Live swarm state (experiments, runs, leases, `swarm.json`) lives on a controller Beam, not on a laptop. This keeps control, identity, and execution inside the Beams model. Bootstrap it with:

```sh
swarm init
```

`swarm init` reads the active Teleport profile from `tsh status --format=json`, creates the controller Beam, copies `experiments/`, installs the linux `swarm` and `swarm-guest` binaries, writes the discovered proxy, cluster and owner into `.swarm/swarm.json`, starts the dashboard on port 8080, publishes it through Teleport, and prints the cluster URL. There is no separate cluster configuration file. The laptop is only the bootstrap; do not treat a local `.swarm` as the live store.

The controller dashboard, dashboard-launched supervisors, and long-running researcher work use the Beam `beam-init` service API. Short `tsh beams exec` calls remain a remote control/bootstrap mechanism, but SSH sessions do not own the long-running processes. Beams owns their status, logs, stop/prune lifecycle, and cleanup.

A controller Beam lasts 24 hours. Three hours before expiry the primary starts one successor, copies state, publishes the successor dashboard, and marks itself handed off. Two hours before expiry it drains: it refuses new runs. The successor stands by until the previous controller has handed off or disappeared, then it becomes primary. `controller.lock` is a process flock on that Beam; `swarm.json` generation and role stop two Beams writing at once.

A badge in the dashboard's top bar shows the controller Beam alias and time left. Opening it shows whether new swarms are accepted, when they pause, and the successor during handover.

The supervisor hides its own Beam from discovery, so it never claims, resets or deletes the machine it runs on. It finds that Beam from `BEAM_ALIAS` and `BEAM_ID`, which every Beam sets; `SWARM_CONTROLLER_BEAM=<ID>` overrides them.

The controller Beam already carries the delegated Teleport identity of the user who created it, so it needs no copied credentials or separate login configuration. Swarm discovers that identity from Teleport and records the runtime profile in `swarm.json`.

Your browser has to log in to Teleport to open the published URL. Operator routes admit only the swarm owner, the user who ran `swarm init`, and only while they hold the `swarm-operator` role. Researcher Beams reach only the controller's capability-bound agent endpoints, and a signed Beam identity is refused on dashboard and operator routes even if it holds `swarm-operator`. Apply [`deploy/teleport/swarm-operator.yaml`](../deploy/teleport/swarm-operator.yaml) or map that role through your identity provider.

### Without the setup script

`deploy/swarm-up.sh --grant-operator` is the easy path. To do the same by hand (for example with SSO, or when roles are managed centrally):

1. Create the roles: `tctl create -f deploy/teleport/swarm-operator.yaml` and `tctl create -f deploy/teleport/researcher.yaml`
2. Give your user `swarm-operator` and `swarm-researcher`. `tctl users update <user> --set-roles=...` replaces all of a user's roles, so list the roles stored on your user (`tctl get user/<user>`; `tsh status` also shows roles from access requests) plus the two new ones. With SSO, map the roles in your identity provider instead.
3. Run `tsh login` again so the roles are in your session.
4. Build and start: `go build -o bin/swarm ./cmd/swarm && ./bin/swarm init`

Swarms creates every researcher Beam with `tsh beams add --roles=swarm-researcher`. That role lets a researcher call model apps and your Beam apps, which is how it reaches the controller. It grants no SSH, Beam or cluster access. A Beam can only be given roles its creator holds, so your user needs `swarm-researcher` too; the role has no deny rules, so it takes nothing away from you. The controller Beam keeps all of your roles, because it creates, runs and deletes the researcher Beams. A run reuses an idle Beam you own only when it uses the same image and holds only `swarm-researcher`. A Beam made without `--roles` keeps all of your roles, so a run never uses it as a researcher.

Without Go on the laptop, `swarm init` installs a prebuilt `swarm-linux-<arch>` beside the executable.
