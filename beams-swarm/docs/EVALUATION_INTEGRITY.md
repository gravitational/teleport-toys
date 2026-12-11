# Evaluation changes and remaining work

This document describes the evaluation-integrity change, its limits, and the work
still missing from the broader researcher-improvement request. It is not a claim
that all proposed methods have been implemented, or that success is guaranteed.

## What the researchers currently receive

The `swarm` supervisor may run locally or on a controller Beam; each researcher
Beam runs `swarm-guest`, which invokes the installed Claude or Codex runner.
The preferred product direction is controller-Beam supervision. The supervisor copies the run roster,
identity, task JSON, lifecycle control, and declared researcher bundle/context.
Each round's prompt includes the shared goal. Optional population perspectives
suggest approaches; researchers choose their own work. There is no central
planner that assigns a changing task queue.

The runtime enforces the deadline, but there is no new prompt briefing about the
experiment design, remaining time, or individual and collective scoring. Suite
and variant metadata remain supervisor-side. The existing optional score modes
are `none`, `public`, `private`, and `collective`; their defaults are unchanged.
Making a score file available does not prove a researcher read or understood it.

## Requested methods: exact delivery status

| Area | Implemented | Still missing |
| --- | --- | --- |
| Researcher mission and scoring briefing | Scoreboard provenance, membership filtering, finite point validation, and removal of stale scoreboards on new runs | Explicit individual/collective scoring disclosure in prompts; acknowledgement of goal, rubric, experiment context, and scoring visibility; briefing regression tests |
| Timeline awareness | Existing runtime deadline enforcement remains | Prompt-visible deadline/time remaining, periodic reminders, phase changes, and acknowledgement; enforcement alone does not provide awareness |
| Evidence-based completion | Guest pass claims are rechecked by the supervisor using its recorded check definitions before credit; optional independent-verification requirement | Isolated artifact replay, immutable evidence capture, and a verifier outside researcher-controlled infrastructure; rechecking guest state alone is not that boundary |
| Continuity and handovers | No new automatic handover mechanism | Structured progress/attempt summaries, unresolved questions, next steps, restoration after a fresh conversation, and preservation across retry/resume |
| Individual and collective contribution incentives | Existing pass-point feedback is retained with an explicit basis | Peer validation, useful contribution credit, attribution rules, duplicate/collusive credit controls, and an evaluation showing incentives improve the objective rather than score gaming |
| Blocker reporting | Operator-created observations, resolution history, CLI/dashboard display, and trace export | Automatic researcher reports, evidence-backed detection, acknowledgement/escalation, and objective-unachievable diagnosis; operator labels are observations, not verifier decisions |
| Comparative evaluation | Achievable smoke-suite variants; success counts and 95% intervals; invalid-trial reasons; retained invalid-trial cost; recorded budget and missing-data labels; saved-result summary; population/worker/deadline overrides, paired seeds, rotating order, first-pass coverage, and optional frozen memory | Blinded representative tasks, enforced equal compute/token/cost budgets, sufficient repetitions, paired/dependence-aware analysis, and live evidence of a collaboration advantage |

New researcher incentive, persistence, and coordination mechanisms are out of
scope. Swarms focuses on evaluation safeguards and operator reporting.

## Pass claims and the verification boundary

Guest-reported bytes are saved as `guest-score.json`. The supervisor-side `score.json` is
written only after the supervisor has processed the result, so a provisional
guest pass is not displayed as a verified score. Claimed passes are checked with
the experiment's supervisor-held guest-check definitions, without asking the
guest runtime to grade itself. A rejected claim earns no confirmation or points.
Recognized transport failures and interrupted rechecks invalidate the trial with
`verification_error`; an ordinary failed predicate is a valid objective failure.
A trial in which no researcher returned a result, and nothing passed, is invalid
with `researcher_error`.
The recheck has a 45-second total timeout.

This observes current remote state, which can change between the original claim
and recheck. It does not freeze or replay an artifact. A researcher controlling
the Beam can also affect that state's trustworthiness. To require evidence from
the existing supervisor/external check path, set:

```yaml
verifier:
  require_independent: true
```

Keep the experiment's existing `mode`, `checks`, and completion policy alongside
that setting. Validation rejects it without a supervisor/external check. With
the flag enabled, guest votes cannot satisfy the independent requirement or
inflate its confirmation count; `all` mode still requires both configured scopes.
The flag defaults to false for compatibility. The operator must configure a
genuinely independent verifier and an achievable confirmation threshold. The
flag cannot establish the isolation of an arbitrary endpoint or command.

Scoreboard `basis: verified_guest_passes` means points are the sum of current
members' accepted guest passes. It is not a score for research quality, useful
messages, external-verifier success, or collective contribution. Public mode
includes current members' zero scores; private mode includes only the recipient's
individual score plus the total; collective mode omits individual scores.

Observer goal status uses the supervisor's solved control state during an active
run and the recorded pass verdict after termination. Confirmation counts alone
cannot establish that every required verifier scope passed.

## Operator blockers

```sh
swarm annotate <run-id> --blocker missing_input --researcher <alias> --note "Required dataset is absent"
swarm annotate <run-id> --resolve-blocker <observation-id> --note "Dataset supplied"
swarm trace <run-id>
```

Allowed categories are `missing_input`, `unavailable_service`,
`objective_unachievable`, and `other`. A blocker requires a note; an optional
researcher must belong to the run. A resolution must reference an unresolved
blocker from the same run. Appends and resolution validation share a lock, so
concurrent resolutions cannot both succeed. Existing plain labels/notes remain
supported. History is stored in `annotations.ndjson`; active blockers appear in
CLI and dashboard views, and a regenerated trace includes observation events.

Observations may be added during or after a run. They cannot alter verdict,
validity, deadline, control state, or score. They do not automatically pause work,
notify researchers, or prove the stated diagnosis. View text is scrubbed and
dashboard content is escaped; canonical observation/trace files retain original
evidence and should be treated accordingly.

## Reading the comparisons

```sh
swarm suite show collaboration-ablation
swarm suite run collaboration-ablation
swarm suite summary collaboration-ablation
```

`summary` reads the last saved result without provisioning Beams or invoking a
model. The suite initializes saved evidence before its first trial and checkpoints
after every completed trial. An interrupted suite is labelled as unfinished;
only recorded trials appear in its summary. Writes use unique temporary files,
sync and atomic replacement so concurrent readers see complete snapshots.
Save failures stop the suite and preserve the previous snapshot. Success rates
and runtime medians use valid trials. Invalid counts and
reasons remain visible, and reported costs/tokens include invalid trials because
failed execution still consumes resources. Zero valid trials means success is
unavailable, rather than a zero-percent result. Missing/partial provider cost and
budget metadata are labelled; no pricing estimates are invented. Cost and token
coverage are also reported per trial. A trial without accounting cannot disappear
from the coverage denominator, even when every known attempt reported a cost.
Legacy positive cost totals without coverage remain visible as partial.

The 95% intervals are Wilson binomial intervals. They assume independent trials
and do not correct for shared seeds, shared infrastructure, selection bias, or
multiple comparisons. A perfect result from one trial is not strong evidence.
`agent_budget` sums configured deadlines times researcher count across recorded
trials; it is neither measured active time nor equal model compute. Different
population sizes can still receive different budgets.

The bundled ablations use `smoke-single`, with one required confirmation for
every variant, so the solo variant can succeed on its own. The smoke objective
is visible and simple: it checks plumbing, not discovery ability or collaboration
benefit. Board-off disables the board channel; it does not prove complete
researcher isolation.

## Other known gaps and validation

Existing limitations documented in [Runtime integrity](RUNTIME_INTEGRITY.md)
remain: collective context reset on retry/resume, missing per-recipient artifact
acknowledgement/retry and deletion mirroring, incomplete provider telemetry, and
explicitly inherited live memory inputs. See [Observer telemetry](OBSERVER.md)
for CLI versions, frozen suite memory and result/usage display.
Observation files use a full history reader, so very large operator histories
also need a future bounded view implementation.

Disposable-lab integration is still required for live Teleport disconnects,
remote descendant termination, crash reconciliation, verifier isolation, and the
new recheck against actual Beam behavior. Local tests cannot establish those
deployment properties or prove that a tool is phenomenal.

Regression coverage includes forged passes, failed reads, transport errors,
provisional-score visibility, independent-verifier gating, feedback privacy and
membership, blocker immutability and concurrent resolution, invalid-trial costs,
small-sample uncertainty, partial budgets, the bundled suites, and CLI use without
cluster configuration. Validation uses mocked transports/local fixtures, with
race tests, vet, CLI builds, formatting, and diff checks. No live Beams, paid model
sessions, or third-party targets were exercised.
