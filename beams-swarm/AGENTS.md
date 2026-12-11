# AGENTS.md

Guidance for AI coding agents (and humans) working on **Teleport Swarms**: a supervisor that
runs a team of autonomous AI researchers, one per Teleport Beam, toward a single verified goal.
`CLAUDE.md` just points here.

Yes, you are probably an agent editing the code that runs agents. Enjoy the recursion, then
keep the boundaries below intact. The researchers are supposed to be clever; the supervisor is
supposed to be boring, honest and hard to fool.

## Mental model

- **Supervisor** (`cmd/swarm`, `internal/swarm`): runs on your laptop or on a controller Beam.
  It creates Beams, ships the guest runtime, runs the board, records evidence, enforces deadlines
  and budgets, and verifies results. It never plans research. No strategy lives here.
- **Guest** (`cmd/swarm-guest`): a static Linux binary copied to each researcher Beam
  (`/home/beams/swarm/swarm-guest`). It drives Claude Code or Codex, posts to the board and runs
  guest-side checks. The supervisor builds it on demand (`GOOS=linux CGO_ENABLED=0`) or uses a
  prebuilt `swarm-guest-linux-<arch>` next to the `swarm` binary.
- **Experiment** (`experiments/*.yaml`): the goal, scope, verifier, limits and typed fixtures.
  Every field is documented in [docs/EXPERIMENT.md](docs/EXPERIMENT.md).
- **Dashboard** (`web/`): a React app built with public Teleport components, compiled and
  **embedded** into the Go binary from `internal/swarm/dashboard/`.
- **State**: everything local lives under `.swarm/` (or `$BEAM_SWARM_DIR`): runs, keys, the
  controller's experiment catalog. It is gitignored. Keep it that way.

## Layout

```
cmd/swarm             CLI: init, run, observe, hold/resume/stop, suites, phase
cmd/swarm-guest       researcher runtime on each Beam
internal/swarm        supervisor, lifecycle, board, verifier, budget, dashboard API
internal/core         shared tsh/Beam types
internal/ui           terminal output
web/                  dashboard source; vendor/teleport holds pinned upstream files
deploy/               swarm-up.sh, the Beam Phase, Teleport roles
experiments/          bundled examples: puffin, smoke-single, smoke-collaboration
suites/               repeatable ablations (they use smoke-single)
budget-estimate.yaml  shared model price table experiments reference with pricing_file
```

## Commands

```bash
go build -o bin/swarm ./cmd/swarm
go test ./...              # no Teleport cluster, Beam or model key needed. Keep it that way.
go test -race ./...        # CI runs this
go vet ./...
gofmt -l .                 # must print nothing
# CI also runs golang.org/x/tools/cmd/deadcode@v0.37.0 on ./cmd/... for linux/darwin x amd64/arm64

cd web
npm ci
npm run build              # tsc, vite, then regenerates ../internal/swarm/dashboard
npm run verify-upstream    # checks vendored files' SHA-256 against vendor/teleport/manifest.json
CI=1 npm test              # the full Playwright suite, as CI runs it
```

CI lives at the repo root in `.github/workflows/beams-swarm.yml`, not in this directory. For each
pull request and push to main that touches `beams-swarm/`, it runs the Go checks above and, in
`web/`, `npm ci`, `verify-upstream`, the build, a check that the build left
`internal/swarm/dashboard/` unchanged, and the full Playwright suite.

## Rules that matter

**The verifier is the source of truth.**
- A researcher saying "done" is a claim, never a verdict. Guest-reported results are rechecked by
  the supervisor from its own recorded check definitions before they score. Don't add a path
  where guest output becomes a score without that recheck.
- Don't count invalid trials as failures or successes, and don't hide their cost. See
  [docs/RUNTIME_INTEGRITY.md](docs/RUNTIME_INTEGRITY.md) before changing suites or scoring.

**Teleport is the boundary.**
- Researchers get Beams with Teleport identity; never copy long-lived credentials onto a Beam.
- Researcher Beams are created with `--roles=swarm-researcher` and nothing else (`addBeamRequest`).
  The controller Beam and its successor keep the owner's roles.
- Delegated Beam identities must stay refused on dashboard/operator routes, even if they
  inherited `swarm-operator`. Researcher access is only through the capability-bound agent endpoint.
- Operator routes admit only the swarm owner recorded in `swarm.json`; a role alone is not enough.
- Changing what a Beam can reach means changing `deploy/teleport/*.yaml` and the docs together.
- Setup and teardown are typed fixtures (`file`, `http_canary`, ...). Never add a shell fixture.

**Generated dashboard files are committed.**
- Any change under `web/src`, `web/tests`, `web/vendor` or `web/scripts`, or to the web README,
  config or package files, needs `npm run build`, with the
  regenerated `internal/swarm/dashboard/` (`observer.js`, `ui-source.tar.gz`, ...) in the same
  commit. CI fails on stale assets.
- Reused Teleport UI comes from the pinned public commit in `web/vendor/teleport/manifest.json`.
  Only public source; no Teleport Enterprise code.

**Supervisor and guest ship together.**
- The run protocol (`supervisor.lock`, journals, board, artifacts) is versioned with the binary.
  If you change a message on one side, change the other and keep the tests on both sides passing.

**This is a public repo.**
- Placeholders only: `example.beams.run`, `example.teleport.sh`, `alice@example.com`,
  documentation IP ranges, all-zero UUIDs. Never a real tenant, cluster, user, email, IP or token.
- Model credentials come from the Beam's inference proxy. Never add API keys anywhere.
- Operator experiments are local: `.gitignore` tracks only the bundled examples in `experiments/`.
  If you add a bundled example, add it to `.gitignore` and to `bundledLabExperiments` in
  `internal/swarm/workspace_view.go` if it is plumbing rather than a demo.
- No offensive security workflows: no experiments targeting third-party systems, bug bounties or
  sandbox escapes. Swarms is about verifiable collaboration, not attack tooling.

**Style**
- Go 1.24+, standard library first, `gofmt`. Error messages are lower case, one line, and say
  what to do next when they can.
- Tests are hermetic: fake transports, `t.TempDir()`, `t.Setenv("BEAM_SWARM_DIR", ...)`. A test
  must never read `.swarm/`, call a real `tsh`, or need the network.
- Fixtures that tests load from disk live in `internal/swarm/testdata/`; tests may also load the
  bundled `experiments/` to keep them honest.
- Docs describe how things work now, not how they got here. No changelog prose in docs.
