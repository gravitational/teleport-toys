# Runtime integrity

This page describes the lifecycle, containment and evidence guarantees Swarms provides, and where they stop. It does not certify a security finding or establish a bug-free deployment.

## Outcome contract

Probe execution/read failures cannot satisfy content predicates. HTTP transport success, expected status and content are evaluated separately. An explicitly expected HTTP error status remains valid when the response was read successfully.

First evidence, completion and termination are separate observations. FirstPassAt records the first confirmation without setting a final verdict. Confirmation totals use the same calculation during progress and at completion. The observer requires the configured completion threshold and does not substitute raw canary hits for the authoritative record.

Held runs remain selectable. Runs stay visible until termination, including while a completion policy continues research after a first pass. An experiment with no checks explicitly shows that no automatic verifier is configured; set `review.required` when a result needs human review.

## Pass claims and the verification boundary

Guest-reported bytes are saved as `guest-score.json`. The supervisor writes `score.json` only after it has processed the result, so a provisional guest pass is never displayed as a verified score. Claimed passes are rechecked with the experiment's supervisor-held guest-check definitions; the guest runtime never grades itself. A rejected claim earns no confirmation or points. Recognized transport failures and interrupted rechecks invalidate the trial with `verification_error`; an ordinary failed predicate is a valid objective failure. A trial in which no researcher returned a result, and nothing passed, is invalid with `researcher_error`. The recheck has a 45-second total timeout.

The recheck observes current remote state, which can change between the claim and the recheck, and a researcher that controls its Beam can affect that state. It does not freeze or replay an artifact. To require evidence from the supervisor or external check path, set:

```yaml
verifier:
  require_independent: true
```

Keep the experiment's `mode`, `checks` and completion policy alongside it. Validation rejects the flag without a supervisor or external check. With it set, guest votes cannot satisfy the independent requirement or inflate its confirmation count, and `all` mode still requires both configured scopes. The flag defaults to false. It cannot prove that an arbitrary endpoint or command is isolated, so the operator must configure a verifier that is independent and a confirmation threshold it can reach.

Scoreboard `basis: verified_guest_passes` means points are the sum of current members' accepted guest passes. It does not score research quality, useful messages, external-verifier success or collective contribution. Public mode includes current members' zero scores; private mode includes only the recipient's individual score plus the total; collective mode omits individual scores.

During an active run, observer goal status uses the supervisor's solved control state; after termination it uses the recorded pass verdict. Confirmation counts alone cannot show that every required verifier scope passed.

## Shutdown and recovery

The supervisor joins its workers before teardown and lease release. Provider invocations use process groups so ordinary child processes receive cancellation too. Missing, malformed or mismatched guest control stops work, and valid hold/stop controls cancel an active turn. Control copies become visible through a remote rename after transfer.

The guest wrapper holds work.lock while it executes. After local workers finish, the supervisor sends stop and requests a remote exit acknowledgement. Failure to confirm termination, or failure to tear down fixtures, invalidates the run and quarantines it.

Crashed and quarantined runs keep their leases until cleanup confirms leftover researchers stopped (or the Beams are gone or already claimed). Two mechanisms make that recovery automatic:

- Fencing. Before a run resets a claimed Beam, it pushes its own `control.json` and waits until `swarm-guest stopped` reports work.lock is free. A leftover researcher from another run stops within a second of `control.json` naming a different run.
- Automatic cleanup (`internal/swarm/reconcile.go`). A quarantined run with no live supervisor, or an open run whose supervisor exited, is finished by `swarm run` before it claims Beams, by `swarm dashboard` in the background and by `swarm cleanup` on demand. Cleanup takes the run's `supervisor.lock`, leases the run's Beams that still exist and that no live run holds, confirms its researchers stopped, removes its network rules, records the run as ended (still not valid) and releases the leases. Beams no longer listed by `tsh beams ls` were deleted and count as stopped. Beams another live run has claimed are skipped, because that run fenced them. A failed attempt is recorded on the run with a retry backoff from one minute to thirty.

`swarm cleanup` retries immediately and then removes stale swarmlab policies from Beams no live run holds, holding the lease-book lock to avoid a concurrent claim.

A supervisor.lock owned by the supervising process makes process loss observable. Existing guest runtimes must be upgraded together with the supervisor.

Guest acknowledgements and guest checks are not independent security boundaries against an agent that controls its machine. Trusted verification and containment must live outside an agent-writable environment. OS process groups do not prove the absence of deliberately detached processes.

## Inputs and accounting

New runs clear the harness workspace and experiment directory before planting declared inputs. Researcher and supervisor files execute from the recorded snapshot. Bundle identity includes file names, modes and bytes; links and special files are rejected. Relative executable fixtures should live in the experiment bundle. Explicit and legacy context files survive cloning, and failed clones remove their partial bundle. Each time a researcher starts work, including on retry and resume, the supervisor empties the Beam's shared, memory and artifact folders before seeding them.

Every attempted round writes an accounting record, including reported usage and errors. The returned totals accumulate across rounds and cancelled results are collected by the supervisor. Provider totals are cumulative, rather than repeated usage deltas. Missing provider usage/cost remains unavailable; partial cost is labelled as partial. No pricing estimates are invented. Codex structured usage is normalized to disjoint uncached input/cache categories; absent metadata remains unavailable. Partial token categories preserve available counts and are labelled. See [Observer telemetry](OBSERVER.md) for the accounting version and timing definitions.

Trace export preserves peer authors, fact links and reported runner usage, then merges events chronologically with stable source ordering for equal timestamps. Missing timestamps are not replaced with export time.

Each oracle validation repetition gets a fresh run, token, setup and teardown. A baseline that passes before the oracle is rejected. Validation records finish even on error. These guarantees cover declared fixtures; they do not imply a newly provisioned VM for every repetition.

## Performance and comparisons

Displayed observer windows contain at most 2,000 events. Lifetime counters and researcher state reduce full board/journal histories before trimming that payload, so early lifecycle evidence is retained, at a CPU and memory cost that grows with history. SSE change detection checks metadata, including observation receipts. Full traces and CLI tails read the complete canonical logs. Oversized or malformed log entries can reduce the visible window; canonical logs remain available for diagnosis.

Benchmark success rates and runtimes exclude invalid trials while retaining their trial counts. Suite expansion rejects impossible guest confirmation counts. The smoke suite uses one required confirmation for all variants and calls its communication-disabled variant board-off. The smoke suite is a plumbing test, not a blind discovery evaluation or proof of a collaboration advantage. Communication disabled means the board channel is disabled; it does not establish complete isolation.

Suite success intervals are 95% Wilson binomial intervals. They assume independent trials and do not correct for shared seeds, shared infrastructure, selection bias or multiple comparisons, so a perfect result from one trial is weak evidence. `agent_budget` sums configured deadlines times researcher count across recorded trials; it is neither measured active time nor equal model compute.
