# Working on oncall

This is a self-contained Teleport Beams project intended to live under
`teleport-toys`. Run commands from this directory, even inside a larger
repository. Keep the README focused on setup, usage, and cleanup; do not restore
hackathon journals or tenant-specific configuration.

## Project map

- `cli/`: terminal UI, CLI, first-run setup, proxy profiles, beam creation, submission, and teardown.
- `investigator/`: agent, prompt, read-only tools, and beam bootstrap.
- `plan-runner/`: native command runner, approval checks, durable journal, and state machine.
- `shared/`: CR schema, configuration, and Teleport commands.
- `runbooks/`: Kubernetes and alert-specific investigation guidance.
- `phase.yaml`: optional reusable tools image; never include per-run credentials.
- `teleport/`, `examples/`, `scripts/`: access roles, portable inputs, and local test-environment provisioning.
- `test/fixtures/`: local-only plans and executable stubs; keep them out of user flows.

## Invariants

- Tenant roles, cluster labels, models, and optional Phases have no application
  defaults. Store settings by normalized proxy; one saved proxy is supported.
  Never apply a saved profile or execution cache to a different proxy.
- Setup only writes the local configuration after every answer validates. It
  creates no infrastructure, leaves existing files intact on cancellation, and
  never prompts in noninteractive commands. Keep saved configuration private.
  Actions reuse the active proxy and ask only for missing required settings.
  First-run discovery is read-only, scoped to the chosen proxy and cluster, and
  verifies Alertmanager access before offering it. Never guess between multiple
  clusters, services, or models; allow manual entry when discovery is unavailable.
  Open the full wizard only for an explicit settings action.
- A live alert's investigation uses its Alertmanager connection's Teleport cluster.
  Preserve the original cluster label and show a mismatch. File-based alerts
  may select a cluster by label or explicit override.
- Investigation Kubernetes access stays read-only. A filed CR's steps are
  immutable and must match the executor's deployed plan.
- Only an approved, unexpired request permits execution. Preserve requester
  checks, the executable allowlist, shell-free argv parsing, one operation at a
  time, ordered execution, and reverse-order rollback.
- Preserve the native login-agent environment for workload operations. Clear it
  when switching to a human reviewer profile. Never introduce per-run enrollment
  secrets, secondary bots, or shared-caller exceptions.
- Quote every command argument passed through `tsh beams exec`; SSH joins the
  arguments into shell text on the remote side.
- Teardown removes resources belonging to the selected run. Never delete every
  visible beam or sweep bots by a broad name prefix.
- Enroll Kubernetes agents with the `kubernetes` join method and an exact
  service-account rule. Local kind uses public JWKS verification; never replace
  this with a shared bearer join secret.
- Never reset durable executor state or steal a stale lock. Persist command intent
  before launching it and reuse invocation IDs across transport retries. Native
  SSH ownership must match the bound plan; never trust a caller argument.
- Use `beamctl` for managed services. Investigation runs once and writes a
  completed result atomically; submission and execution are explicit CLI actions.
  The default entry point is the TUI. Keep demo cluster provisioning out of the
  app, setup wizard, and runtime profiles. The development helper in
  `scripts/kind-up.sh` runs only when invoked explicitly, with its own environment
  variables; `scripts/monitoring-up.sh` adds Prometheus and Alertmanager.
  `scripts/example-up.sh` verifies a healthy web workload, then scales it to zero
  for the change-request workflow. Refuse unrelated resource collisions and never
  inject a fault after a failed baseline check. Test Kubernetes group bindings
  must be explicitly selected, never assumed; write bindings target only the
  example deployment. Keep tenant policy out of example defaults.
  Do not restore the chat API, tmux hooks, or recording client.
- Read [docs/native-beams.md](docs/native-beams.md) before changing identity or
  approval flows. Role approval alone does not enforce a CR's command sequence.

## Validation

Use `npm ci` with Node.js 22+, then run `npm run typecheck`, `npm test`,
`npm run bundle:plan-runner`, `npm run bundle:investigate`, and
`npm run bundle:submit`. For shell changes, also run:

```sh
shellcheck -x scripts/*.sh investigator/*.sh plan-runner/*.sh
```

Tests use separate local runner processes and stub Teleport/Kubernetes
executables. Use focused regressions for approval, identity isolation, execution
state, and cleanup. Do not turn a local check into an infrastructure deployment.

Keep state, identity files, generated token-bearing scripts, `.tfvars`, and API
keys out of Git. Examples use `teleport.example.com` and `you@example.com`.
Cluster enrollment scripts and Teleport resource commands act on real systems.
Run them only when the user authorizes a live test or deployment. Local tests and
bundles do not require that authorization.
