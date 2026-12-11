# Observer telemetry and suite controls

The observer reads Beam execution facts and saved evidence. Model processes run
on Beams. Current native harnesses are Codex CLI and Claude Code; harness choice
is secondary to the Beam trust boundary. The supervisor may run locally for
development or on a controller Beam. It collects observations, transports bytes,
and renders the dashboard. The supervisor's verifier remains the authority for
success.

## Focused dashboard

Experiments lists reusable definitions from the local `experiments/` catalog
and definitions represented by saved swarms. Each launch is a separate swarm
(a run in the CLI); Swarms lists active swarms and completed history. Beams
shows the live Beam pool and what each Beam is used for. Opening a swarm provides
Researchers, Board, Evidence, and Details. The Beams shell and controls are reused from Teleport;
[component provenance and development](../web/README.md) documents the sources.

Create experiment separates Provider (Claude or Codex) from the Model dropdown,
with an optional fallback provider and model. Model choices include suggested
IDs commonly seen in Beam settings and models in the shared price estimates;
they are not a live cluster availability check. Editing a budgeted experiment
uses its own resolved prices. Unbudgeted runs can select Provider default or a
model without prices. Enabling budgeting selects a
configured model for each provider whose model was previously left at default.
Models without estimates are disabled while budgeting is enabled. The default
comes from the Beam's harness settings; the application does not assume Opus.
The Claude suggestions have regional Bedrock estimates, including Sonnet 5 and
Opus 5. Claude Code's `[1m]` context selector uses the underlying model's prices;
the API request carries the model ID without that selector. Cache writes use
conservative 1-hour rates. Existing custom price files still require matching
estimates for their chosen models.
The Codex suggestions preserve the native Bedrock IDs reported by Codex:
`openai.gpt-5.6-sol`, `openai.gpt-5.6-terra`, `openai.gpt-5.6-luna`,
`openai.gpt-5.5`, and `openai.gpt-5.4`. Codex's observed default on Beams is
GPT-5.6 Sol. All five have regional Bedrock Standard tier estimates in the shared
price file, assuming no more than 272K input tokens per request. Existing priced
IDs such as `gpt-5.4` remain available separately; adding a suggestion does not
invent a budget estimate for it.
Open an experiment and choose Edit experiment to change its goal, researcher
count, deadlines, rounds, provider/model choices and optional budget allowances.
Both forms have a Set an inference budget checkbox. Leaving it unchecked uses
the Beam model endpoints directly, with no budget gateway or estimated spend.
Final summary settings show the assigned master Beam; summary spend is additional,
capped at one researcher's allowance, and the summary stops after one turn timeout. Saves affect
future launches; running swarms retain their frozen experiment snapshot.
The editor preserves other YAML settings, comments, pricing, setup and verifier
checks. A revision check rejects stale saves. Budgeted models must already have
configured pricing; custom runners and other advanced settings remain in YAML.

Pages follow the cluster resource layout: a compact product rail, full-width
search and tables, and underlined tabs. Selecting a researcher opens the native
right-hand detail panel. Closing it returns the table to the full page width. Teleport's resource skeleton
rows and shimmer components preserve the layout while lists, counts, run details
and evidence load. Badges use native status indicators and metadata tags. Theme
switching is inside the native user-menu layout.

Pool assignment is read from `.swarm/state.json` and `leases.json` without
rewriting leases, executing experiment commands or probing Beams. Available means
unassigned in the saved roster; it does not promise current remote health or a
prepared model/harness. Starting a run performs those checks. Expired Beams and
quarantined or abandoned leases stay unavailable. An idle invocation remains
Assigned until its run releases the Beam. A locally served observer uses the
saved CLI identity. A dashboard published from a controller Beam sits behind
Teleport identity and operator-role checks.

Select a researcher to inspect its report, local workers, usage, evidence files,
and activity timeline. Arrow keys move between visible researcher rows.
Selection, list scroll, and expanded worker results survive live updates.
Conversation and evidence filters apply before the displayed 120-message limit.
Board counters cover the run's lifetime; the displayed message window is labelled.

Completed swarms that need human review have a **Mark reviewed** button. It
records the operator and acknowledgement time and changes the page and history
status to a green **Reviewed** checkmark. This acknowledgement persists across
reloads and does not alter verifier results, reports, or recorded costs.

While a swarm researches, its page shows a **Live summary** card between the
stage steps and the metrics. The run's supervisor writes it with a model; see
`research.live_summary` in [Experiment YAML](EXPERIMENT.md). The card has a
headline, anything that needs attention, what changed since the last update, a
line per researcher, findings so far, and what to watch for. Researcher lines,
findings, and attention items carry evidence chips. Hovering or focusing a chip
shows the board post, run event, researcher activity, or operator blocker it
cites, with its time. The model writes the prose only: times, counts, spend,
and states come from the run, and a finding reads as confirmed only after a
check or the verifier has passed something.

The card says how fresh it is: up to date, how many newer events are waiting
and when the next update is due, or updating now. **Refresh now** asks the
supervisor for an update, served once 15 seconds have passed since its last
call. **Earlier updates** lists the previous updates. A failed, paused, or
unavailable summary says so and keeps showing the last good update. If the
supervisor is gone, a live status is shown as stopped rather than as still
updating. After the swarm ends, a collapsed **Last live summary** keeps the
closing account in the same place; the Final summary tab has the full
write-up. Active swarm tiles and the experiment page's **Live now** section
show the latest headline. Live summary spend is its own line in the budget
overview, additional to the research allowance. Experiments opt out with the
**Live summary while running** checkbox on the edit form.

Four observations have separate meanings:

| Observation | Meaning |
| --- | --- |
| Execution | A provider invocation is working, running a tool, finished, failed, cancelled, or timed out. Older logs may supply only journal evidence or an unknown phase. |
| Connection | The supervisor received a snapshot, has not received one for more than 15 seconds during an active run, or encountered a transport/persistence error. |
| New result | This browser tab has not marked the latest root/worker completion as viewed. Selecting a row or pressing “Mark viewed” acknowledges it locally. |
| Check passed / goal reached | The existing supervisor-held verification result and full experiment completion predicate. Viewing a result cannot change either. |

When a timeout or cancellation ends at the recorded experiment deadline, the
researcher shows **Time limit reached** as a normal finished state. Earlier turn
timeouts and provider failures remain errors. Raw runner events are preserved;
missing usage from an interrupted request remains an accounting warning.

The legacy `provider` field identifies the CLI harness, so the dashboard labels
it **Harness**. Configured/reported model is separate. The inference gateway
cannot be inferred from either and is not independently reported by today's API.

The page automatically reconnects its live-update stream. While it reconnects,
it refreshes the same snapshot over HTTP every five seconds. It also starts
HTTP refreshes if no stream snapshot arrives for twelve seconds. A brief stream
interruption does not show a warning if snapshots remain current. After fifteen
seconds without a successful snapshot, or when the browser goes offline, the
page labels its last snapshot as delayed. A stream silent for thirty seconds is
reopened; these browser checks do not stop or restart researchers.

A five-second
guest heartbeat means the invocation wrapper is alive; it does not prove model
progress, tool success, or a responsive provider. An observed snapshot likewise
does not prove progress. Completed-run observations do not become stale merely
because the supervisor has stopped polling.

Attention includes new results, failed/timed-out invocations, stale/unreachable
connections, and operator-reported blockers. Viewed state uses sessionStorage,
belongs to one browser tab, and never sends a control request or changes scores.

## Token, cost, context, and timing definitions

Budgeted runs additionally expose `budget` on each researcher and the run.
`estimated_usd` uses configured model rates and HTTP inference usage;
`unmeasured_requests` counts responses without complete usage and
`pending_requests` counts in-flight inference. `reserved_usd` is the worst-case
output cost those requests hold; `uncertain_usd` keeps it for requests whose usage never arrived.
The run allowance is researcher count × the configured per-researcher budget.
Run `estimated_usd` includes the final summary; `summary_estimated_usd` identifies
its additional spend. The summary snapshot's allowance is one researcher's budget;
summaries recorded before that cap set `uncapped: true`. Research remaining is the
sum of individual remaining allowances; summary spend does not consume it.
`untracked_invocations` identifies model invocations with no gateway accounting,
including older runs that bypassed the gateway. Their total spend and remaining
allowance are shown as unknown; harness-reported costs remain separate.
Best-effort inference accounting stops new research requests when the allowance is reached,
and in-flight requests can exceed the allowance. None of
these replaces provider-reported `usage.cost_usd`. Coverage counts identify
Beams whose ledgers have been collected. The broker polls ledgers through the
existing observer snapshots; per-Beam admission does not wait for laptop polls.
The Final summary tab shows the designated master, completion status, its
synthesis, and the supervisor-appended results and budget totals for every Beam.
At the research deadline, researchers finalize their saved or partial findings
and stop; the master summary follows, capped at one researcher's allowance and one turn timeout. Collection
and synthesis can extend the total elapsed time past the research deadline.
Run usage includes the master summary exactly once, separately from researcher
and local-worker accounting. See [budget and summary configuration](EXPERIMENT.md).

New usage records have `accounting_version: 2`:

| Field | Definition |
| --- | --- |
| `input_tokens` | Uncached prompt tokens. Codex's wire input includes cache reads, which the adapter subtracts once. |
| `cache_read_tokens` | Prompt tokens read from a provider cache. |
| `cache_write_tokens` | Prompt tokens written to a provider cache. |
| `output_tokens` | Provider-reported output tokens. |
| `total_tokens` | The sum of the four disjoint categories. |
| `attempts` | All attempted invocations, including failures, cancellations, and timeouts. |
| `reported_attempts` / `costed_attempts` | Attempts with token / cost metadata, including explicit zero reports. |

Repeated cumulative usage events replace an invocation's prior snapshot. They
are not added as deltas. Root totals include local-worker consumption exactly
once. Final root records already include descendants; the dashboard derives the
root-only breakdown by subtracting recorded worker usage.

Coverage is reported, partial, or unavailable. Missing input/output categories
set `partial_tokens` and preserve available counts. Missing cost is unavailable;
zero cost is shown only when the provider explicitly reports it. No prices or
cross-provider compute equivalence are inferred. Earlier records retain their
original totals and are labelled as earlier accounting; cache fields may overlap
input, so their prompt totals cannot be compared using the new definition.

Tool time is the union of matched tool-start/tool-finish intervals, so overlapping
tools do not count twice. “Response throughput” is completed attempts' reported
output tokens divided by elapsed invocation time excluding those intervals.
It includes CLI startup, network waits, and other non-tool time. It is not model
decoding speed or a quality score. Missing usage, unmatched tool events, event
sequence gaps, or a reset disable this rate. Active attempts do not contribute
to its numerator or denominator.

“Last request” is reported Claude request usage, including cache and output
categories. It is an observed request size, not a live context-occupancy gauge.
Codex does not expose that measurement through the current adapter. No context
window size, context percentage, or remaining capacity is guessed.

Native invocation mode is `fresh`: files can provide continuity, while a new CLI
conversation starts each round. Native session identifiers are metadata, not a
promise of automatic resume. Custom commands are labelled separately. Reported
model identities take precedence over configured aliases; configured effort is
displayed as configuration, not proof that a CLI accepted or used it.

## Observation transport and evidence

`swarm-guest observe --run-id <id> --offset <bytes>` reads the current run's
structured event log, worker records, and report. The guest checks the control
run ID; foreign-run events are rejected. Only complete NDJSON lines advance the
byte cursor. Stable event IDs and per-attempt sequence numbers support replay
deduplication and gap detection. The supervisor persists events/evidence before
advancing its cursor and records receipt time on its own clock.

The event batch limit is 4 MiB, the report preview limit is 4 MiB, and the encoded
snapshot limit is 16 MiB. Oversized/incomplete observations produce explicit
errors or a labelled truncated report; they do not silently establish complete
timing. On an error, the last successful worker snapshot and its receipt time
remain available. The browser receives full snapshots on reconnect and at least
every ten seconds while connected.

Worker tasks/results are retained in full rather than clipped to 240 characters.
Reports, published artifact files, and worker result files are indexed and linked
through the existing read-only API. Text is scrubbed and HTML-escaped. External
symlinks are rejected. Artifact previews exceeding 1 MiB return HTTP 413 rather
than a silently truncated successful response.

Report/worker SHA256 values identify source bytes before presentation scrubbing;
downloaded scrubbed previews can therefore have a different digest. Artifact-set
stamps and per-recipient `copied` / aggregate `distributed` journal observations
describe transport. They do not prove that a model read, used, or confirmed the
bytes. Per-recipient retries, deletion mirroring, and independent artifact replay
remain future work.

Outbox writers and rotation share an inode-independent lock. A pending drain
batch stays unchanged until canonical persistence succeeds and the supervisor
retires it. New writes go to the next outbox. Guest appends and canonical board/
journal writes are synced. Retrying a batch deduplicates board facts by message
ID; lifecycle journal entries have at-least-once semantics.

## Reproducible suite inputs

Suites accept `order: interleaved` (default) or `grouped`. Interleaving rotates
variant order within each repeat. Unless explicitly overridden by a variant,
repeat seeds are paired across variants. This reduces order effects; it does not
establish independence or provide paired statistical inference.

Variants can override `population`, `subagents`, and `deadline` alongside the
existing agent count and communication mode. Overrides use the existing provider
and worker-bound validation. Population chooses primary runners; existing
infrastructure failover can change the provider actually used. Every model
invocation, including local workers and fallback attempts, remains on a Beam.

`memory_policy` has three values:

| Policy | Inputs |
| --- | --- |
| `off` (default) | Disables experiment memory for every suite trial. Standalone runs retain their existing memory policy. |
| `frozen` | If the experiment opts into memory, captures each namespace once before the first trial. All trials use that baseline even while trial outputs accumulate in the original namespace. |
| `inherit` | Uses the experiment's existing live namespace. Later trials can inherit earlier output; this is unsuitable for a clean independent comparison. |

Frozen snapshots reject links/special files and changes observed during copying.
Seeding checks the recorded digest. Run fingerprints retain available build,
experiment/bundle, per-root memory, reported model, and observed native CLI
version metadata. Version probes run only for native Beam CLIs, are bounded by
two seconds, and cannot fail the researcher when metadata is unavailable.

Suite trial records retain policy settings, fingerprints, experiment SHA256, and
first-pass timing. Summaries show median time to first pass among successful valid
trials, with timing coverage. Failed/invalid trials still retain reported resource
use. Configured deadlines times root count are a budget proxy; local workers and
different providers can consume different compute under that proxy.

`swarm suite show runtime-ablation` validates the new Codex-primary,
Claude-primary, mixed-primary, and bounded-worker smoke fixture without running
models or creating memory snapshots. Its answer is visible in the verifier.
Running it checks plumbing; it does not measure collaboration advantage. Blinded
engineering tasks, sufficient repetitions, matched actual resource budgets, and
dependence-aware analysis are still needed for that claim.

## Scope and validation limits

These changes adapt Fusion Harness's explicit consumption/timing accounting and
controlled comparisons, and Herdr's focused selection, independent result
attention, and freshness display. They use Beam Swarm's existing structured
provider streams rather than adding another agent runtime, a PTY server, or a
central planner.

Reference revisions: [Fusion Harness](https://github.com/disler/fusion-harness/tree/01a348202482cad0e7d3c34eada180f711aaddd7)
and [Herdr](https://github.com/herdrdev/herdr/tree/d6b40d4edd550ccea081f089605a64314f8c8b27).
The implementation adds operator observability, accounting, durable transport,
and evaluation controls. It does not add new task strategies, automatic native
resume, global workspace locking, contribution rewards, or paid acknowledgement
rounds.

Lifetime reductions currently read full canonical board/journal histories before
trimming the displayed payload. Their CPU/memory cost grows with history; the
existing bounded tail helper benchmark does not measure this dashboard path.
Incremental lifetime reductions remain a performance follow-up.

Same-run collective-context reset on retry/resume remains an existing limitation.
CLI version availability, native event schemas, clock differences, and remote
failure behavior require disposable-Beam integration validation. Local fixtures,
race tests, vet, builds, and headless-browser checks cannot prove live containment,
actual model quality, or scientific benefit. No live Beams, paid model sessions,
or external targets are exercised by the regression tests.
