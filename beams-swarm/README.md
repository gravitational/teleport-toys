# Teleport Swarms

![Teleport Swarms: many Beams, one goal.](docs/media/swarms-poster.jpg)

**Many Beams. One goal.**

Teleport Swarms runs a team of autonomous AI researchers toward a single outcome. Every researcher works on its own [Teleport Beam](https://goteleport.com/docs/beams/): an isolated environment with Teleport identity, controlled access, inference and audit. You describe what must be true. The researchers find the way, and the verifier checks the result against observable evidence.

## How it works

1. **Define the outcome.** Describe the goal, the allowed world and what success looks like. Not the steps.
2. **Launch the swarm.** Each root researcher gets the full goal and a Beam of its own.
3. **Researchers collaborate.** They share evidence and artifacts, ask each other questions, challenge weak claims and hand off useful routes.
4. **Watch it live.** A live summary with cited evidence shows what the swarm has found and what changed, while it runs.
5. **Verify.** The result is judged on what actually happened, not on an agent saying it is done.

There is no central planner. The supervisor manages the experiment; the researchers provide the intelligence. **Reality provides the score.**

## Quick start

You need Go 1.24+, `tsh`, `tctl` and a Teleport cluster with Beams enabled.

```sh
git clone https://github.com/gravitational/teleport-toys.git
cd teleport-toys/beams-swarm
tsh login
deploy/swarm-up.sh --grant-operator
```

The script adds the `swarm-operator` and `swarm-researcher` roles to your user (the dashboard needs the first; researcher Beams get only the second), then starts your swarm. Adding roles takes cluster-admin rights. If it asks you to log in again, do that and rerun it. To set up the roles yourself instead, see [Usage](docs/USAGE.md#without-the-setup-script).

It prints the dashboard URL:

```text
Swarm

╔══════════════════════════════════════════════════════════════╗
║                                                              ║
║                  # Welcome to your Swarm #                   ║
║                                                              ║
║            Collective research on Teleport Beams.            ║
║                                                              ║
║                             ---                              ║
║                                                              ║
║    A controller Beam hosts the dashboard and live state.     ║
║   Create experiments and launch swarms from the URL below.   ║
║                                                              ║
║                             ---                              ║
║                                                              ║
║             Open the dashboard in your browser.              ║
║                                                              ║
╚══════════════════════════════════════════════════════════════╝
  Swarm ID:          swarm-0123456789abcdef
  Controller:        orbital-asteroid
  Beam UUID:         00000000-0000-4000-8000-000000000000
  Expires:           2026-10-07T13:43:28Z
  Dashboard:         https://orbital-asteroid-0000.example.beams.run
```

Open the URL, click **Add New** to create an experiment, then launch it.

`swarm init` reads your active Teleport profile, creates the controller Beam, starts the dashboard and prints its URL. `swarm run` handles Beam provisioning, the researcher lifecycle and cleanup. See [Usage](docs/USAGE.md) for the full guide.

The stock Beam image already has Claude Code, Codex, git, curl, python3 and jq. If researchers need more, install it once in a [Beam Phase](docs/USAGE.md#prepared-beam-images) and start from it. This needs `tsh` 18.11.9 or newer.

```sh
swarm phase apply my-phase.yaml
swarm init --phase my-phase
```

An experiment can name a different image with `phase:`. See [Prepared Beam images](docs/USAGE.md#prepared-beam-images).

## What you get

- **A Beam per researcher.** Every root researcher runs in its own Teleport-governed environment, with no copied long-lived credentials.
- **Prepared images.** A Beam Phase keeps installed tools, so new Beams start from that image instead of a blank one.
- **Controller Beam.** The supervisor itself runs on a Beam, with separate operator and researcher roles.
- **Your choice of harness.** Claude Code and Codex CLI, including mixed teams and failover.
- **Peer collaboration.** Durable evidence on a shared board, direct messages, shared artifacts and optional experiment memory.
- **Local teams.** Each researcher can spin up bounded local workers for extra parallelism.
- **Live summary.** A cited, continuously updated account of the swarm's progress, with its own spend line.
- **Objective verification.** Checks against files, services, endpoints and Teleport resources, with human review where a result cannot be machine graded.
- **Suites and comparisons.** Repeated runs and ablations against single-researcher baselines.
- **A Teleport-styled dashboard.** Runs, researchers, board, evidence, budget and traces in one place.

## Architecture

```text
                              OPERATOR
                                 |
                                 | Teleport identity
                                 v
                        +------------------+
                        | Controller Beam  |
                        |                  |
                        | experiment       |
                        | lifecycle        |
                        | evidence         |
                        | verification     |
                        +---------+--------+
                                  |
                  +---------------+---------------+
                  |               |               |
                  v               v               v
           +-------------+ +-------------+ +-------------+
           | Researcher  | | Researcher  | | Researcher  |
           | Beam A      | | Beam B      | | Beam C      |
           +------+------+ +------+------+ +------+------+
                  |               |               |
                  +------- peer evidence ----------+
                                  |
                                  v
                   Teleport-governed infrastructure,
                   data, services and inference
                                  |
                                  v
                       observable result -> VERIFIER
```

## Design principles

- **Beams first.** Trusted agent execution against real systems is the point. Models and harnesses are interchangeable; the Beam around them is not.
- **Outcome over choreography.** Describe the goal and the world, not an agent graph.
- **No central research intelligence.** The supervisor handles infrastructure and evidence, never strategy.
- **Identity, access and audit stay in Teleport.** Protected resources remain behind the intended policy boundary.
- **Evidence beats self-reporting.** A claim is not a verdict.
- **Measure honestly.** Swarm runs are compared against single-researcher and isolated baselines.

## Try an experiment

Experiments are YAML files in [`experiments/`](experiments). Three ship with the repo:

| Experiment | What it does |
|---|---|
| [`puffin`](experiments/puffin.yaml) | A three-minute demo: three researchers hunt for the best puffin photo on the internet, with a $5-per-researcher spending guardrail, and a human judges the result. |
| [`smoke-single`](experiments/smoke-single.yaml) | One researcher finds a planted token. The quickest check that your setup works. |
| [`smoke-collaboration`](experiments/smoke-collaboration.yaml) | Two researchers find the token and share it on the board. |

A budget is a guardrail, not a hard cap. It estimates the cost of model calls that pass through the Beam's budget gateway and stops new calls once the allowance is used. The Beam's environment still holds the real inference endpoint and token, so an agent can skip the gateway, and the prices are estimates. See [`research.budget`](docs/EXPERIMENT.md#research).

```sh
bin/swarm run puffin
bin/swarm experiment new my-study --from smoke-collaboration
```

Write your own from the dashboard (**Add New**) or by hand; [Experiment fields](docs/EXPERIMENT.md) covers every field.

## Layout

```text
cmd/swarm          laptop/controller CLI: init, run, observe, suites
cmd/swarm-guest    runtime that drives Claude Code / Codex on each researcher Beam
internal/swarm     supervisor, lifecycle, board, verifier, budget, dashboard API
internal/core      shared protocol types
internal/ui        terminal rendering
web/               React dashboard (built and embedded into the binary)
deploy/            setup script, Beam Phase and Teleport roles
experiments/       bundled experiments
suites/            repeatable comparisons and ablations
```

## Development

```sh
go test ./...                     # no Teleport cluster or model key needed
go vet ./...
cd web && npm ci && npm run build # rebuilds internal/swarm/dashboard; commit the result
CI=1 npm test                     # Playwright dashboard suite
```

CI runs from [`.github/workflows/beams-swarm.yml`](../.github/workflows/beams-swarm.yml) at the repo root. See [AGENTS.md](AGENTS.md) for the rules that matter.

## Documentation

- **[Usage](docs/USAGE.md)**: install, configure, run, observe and operate
- **[Experiment fields](docs/EXPERIMENT.md)**: every experiment YAML field
- **[Observer telemetry](docs/OBSERVER.md)**: dashboard metrics, traces, live summary and suite controls
- **[Runtime integrity](docs/RUNTIME_INTEGRITY.md)**: lifecycle, containment and verification guarantees, and what suite comparisons prove
- **[Dashboard development](web/README.md)**: Teleport UI component provenance and frontend development

---

> **Teleport Beams gives an autonomous agent a trusted place to work on real systems. Swarms lets a team of those agents pursue one outcome, with identity, policy, evidence and audit built in.**

## License

AGPL-3.0, the same license as the Teleport UI source the dashboard embeds. See
[LICENSE](LICENSE).
