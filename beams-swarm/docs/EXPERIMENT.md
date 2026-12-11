# Experiment YAML

There is no JSON Schema or OpenAPI file. The contract is the Go structs and
`Experiment.validate()` in `internal/swarm/experiment.go` (plus `Check` in
`checks.go`, `Population` in `population.go`, `Perspective` in `strategies.go`).

Files live at `experiments/<id>.yaml`, or a bundle directory
`experiments/<id>/experiment.yaml`. Create a skeleton with
`swarm experiment new <id>`.

Required in practice: `id` and `goal`. Empty `verifier.checks` is allowed;
the run then needs human review rather than a machine pass.

`schema_version`, `version`, and `seed` are optional leftovers. New experiments
do not need them. `seed` still copies into `population.seed` when that is unset.

## Fields

| Key | Meaning | Values / defaults |
| --- | --- | --- |
| `id` | Short name | Required for a usable file |
| `goal` | Whole brief. Researchers see this | Required |
| `phase` | Beam Phase image for new researcher Beams | Optional Phase name, or `name@sha256:<digest>` |
| `context` | Path to a rare guest-side contract file, not a sibling `.context.md` | Optional; omit |
| `schema_version` | Unused for loading | Optional |
| `version` | Recorded on the run | Optional |
| `seed` | Copied to `population.seed` if that is 0 | Optional int |

### `phase`

Optional Teleport Beam Phase. New researcher and lab Beams are created with `tsh beams add --phase`. Existing Beams are reused only when they already use that image. A pinned `name@sha256:<64 hex>` ref is reused only when the listing reports that same ref. Omit `phase` to keep the stock image, or the phase passed to `swarm init --phase`.

Build the bundled image with `swarm phase apply` (`deploy/phase.yaml`, name `swarm-researcher`). See [Prepared Beam images](USAGE.md#prepared-beam-images).

### `limits`

| Key | Meaning | Values / defaults |
| --- | --- | --- |
| `deadline` | Research wall clock; final collection and summary follow | Go duration, e.g. `20m`, `14h`. Default 20m if omitted |
| `turn_timeout` | One provider turn | Go duration. Default 20m |
| `max_rounds` | Per-researcher turns | `0` or omit: no cap |
| `agents` | Researcher count | `1`–`32`. CLI `--agents` overrides |

### `research`

| Key | Meaning | Values / defaults |
| --- | --- | --- |
| `diversity` | Opening hint from `perspectives` | `soft` (default) gives each researcher one, `off` none. No `perspectives`, no hint |
| `communication` | Peer board | `board` (default), `off` |
| `artifacts` | Shared `/home/beams/swarm/artifacts` | `off` (default), `shared` |
| `memory` | Persist `MEMORY.md` across runs | `off` (default), `experiment` |
| `memory_namespace` | Memory key | Defaults to `id` |
| `subagents` | Local workers on one Beam | See below |
| `perspectives` | Experiment-scoped opening hints | List of `{id, hint}`; needs `diversity: soft` |
| `budget` | Optional inference spending guardrail | See below |
| `summary` | Final synthesis on a designated researcher Beam | See below |
| `live_summary` | Model-written account of the run while it researches | On by default; see below |

`research.budget` tracks **best-effort estimated inference cost**, separately from the native
harness's reported cost. Every managed Claude/Codex process on a Beam shares a
local HTTP gateway and a durable ledger, including local workers and fallbacks.
The gateway forwards to the original Teleport inference URLs; it needs no new
API keys or `tsh proxy` process.
Budgeted Claude invocations explicitly select Anthropic Messages and ignore
inherited user/project model and backend settings. In particular, a Beam's
Mantle backend flag cannot route requests around the gateway or change the
experiment's chosen model. Native fallback models are disabled; experiment
fallbacks still use the gateway.
These invocations also preserve the Beam's disabled experimental-beta setting,
so Claude does not send beta fields such as `context_management` that the
Beams inference endpoint may reject. Nonessential Claude traffic is disabled.
Claude's `HEAD /api/hello` startup probe is answered locally without inference
or a budget charge. Unsupported generation routes still stop accounting, and
their rejected HTTP method/path is retained in `denied_endpoint` (without query
strings or credentials) and in the finalized report.

| Key | Meaning / default |
| --- | --- |
| `agent_budget_usd` | Positive allowance per researcher Beam, shared with its local workers; required when budgeting is configured |
| `pricing_file` | Path to a shared YAML file of estimated model rates, relative to this experiment |
| `models` | Inline `provider/model` pricing entries, as an alternative to `pricing_file` |

Budgeting is optional. Omit `research.budget` to use the Beam's model endpoints
directly, without starting the budget gateway, reading prices, or writing budget
ledgers. Research deadlines and final summaries still apply. Native harness usage
remains available when reported; no estimated-dollar budget is invented.

The UI's create and edit forms have a **Set an inference budget** checkbox.
Checking it shows the per-researcher allowance and calculated research total.
The Model dropdowns include suggested IDs from common Beam settings and the shared
price file (or the existing experiment's prices when editing). Without budgeting,
models need no price estimate, and Provider default uses the Beam's harness settings.
The suggestions do not guarantee a model is enabled on every cluster. With budgeting,
models without a matching price estimate are disabled. Enabling budgeting selects a configured model
for each provider left at Provider default. New budgets reference the shared price
file and require priced models for all selected providers. Unchecking it removes the budget from the YAML and
keeps the final summary configuration; changes affect future runs.

The Puffin example shares the repository's `budget-estimate.yaml`:

```yaml
research:
  budget:
    agent_budget_usd: 5
    pricing_file: ../budget-estimate.yaml
```

The referenced file contains a top-level `models` map with the same rate fields
shown below. Set either `pricing_file` or inline `models`, not both. Missing or
invalid pricing prevents the experiment from starting. Each run records its
resolved rates in its JSON snapshot and sends them to the guest gateways;
editing the shared file affects future runs. UI edits preserve the reference.
Controller deployment includes referenced pricing files, which must use relative
paths within the project directory (the parent of `experiments/`).

The shared estimate file assumes Amazon Bedrock Standard tier in commercial
AWS regions: GPT-5.4 In-Region pricing for requests with up to 272K input tokens,
and Claude Sonnet 4.6 regional/geo pricing with the higher one-hour cache-write
rate. Claude global routing and five-minute cache writes cost less; GPT-5.4
long-context requests cost more. Confirm these routing assumptions against your
cluster's inference proxy. Source links are recorded beside the rates in the file.

Each model entry takes `input_usd_per_million`, `output_usd_per_million`,
`cache_read_usd_per_million`, and `cache_write_usd_per_million`. Input/output
rates must be positive. Omitted cache rates use the input rate. Configure cache
write rates to cover the longest enabled cache TTL. Prices must match your
endpoint, region, context size, and contract. They are estimates, not Teleport
billing data.

To reconcile with actual billing, first identify the upstream provider and account
used by the Beams inference proxy. A Teleport login alone does not supply billing
access. For direct provider accounts, use the account's administrative cost
reports: [OpenAI Costs API](https://developers.openai.com/api/reference/resources/admin/subresources/organization/subresources/usage/methods/costs)
or [Anthropic Cost API](https://platform.claude.com/docs/en/manage-claude/usage-cost-api).
For Bedrock, use [AWS Cost Explorer or CUR 2.0](https://docs.aws.amazon.com/bedrock/latest/userguide/cost-management.html)
in the billed AWS account. These reports aggregate costs; attributing them to a
specific experiment requires provider-side project/workspace/identity tagging or
proxy-side records connecting requests to the run and Beam. Keep real-time
guardrails based on response usage and label the result as an estimate until
reconciled with those billing records.

Each researcher receives `agent_budget_usd`, regardless of researcher count or
whether a final summary is enabled. The displayed research allowance is the
actual researcher count × `agent_budget_usd`, including CLI count overrides.
There is no separate experiment-wide dollar cap. Unused allowances are not
redistributed, and one researcher's overshoot does not reduce another's allowance.
Final summary spend is additional to the research allowance.
All native runners, including explicit fallbacks, need a model with a matching
pricing entry. Budgeted runs disable implicit fallbacks and reject custom argv.
Claude Code also makes its own Haiku calls, which budgeted runs pin to
`claude-haiku-4-5-20251001`; inline `models` need that entry too.

Before forwarding each request, the gateway checks the Beam's estimated spend.
Once it reaches or exceeds the allowance, further model requests are blocked
with `budget_exhausted`. Any positive remaining allowance permits another request.
While a request runs, the gateway holds its worst-case output cost in
`reserved_usd`: the request's `max_tokens` (Claude) or `max_output_tokens`
(Codex; 128K when unset) at the output rate. A request that arrives while
reservations fill the rest of the allowance waits for them to settle. The
gateway does not call a token-count API or estimate input or image tokens. Images
and text are forwarded normally, and complete streamed/JSON usage is charged
after the response using disjoint token/cache categories. Output and reasoning
limits are left to the model harness and provider.

Admission and charging share a durable ledger across the root, workers, and
fallbacks. A lone request is admitted whatever its reservation, and input cost is
known only after completion, so one request can still finish past the
allowance; parallel requests cannot add to that overshoot. A response that takes spending past
the allowance still finishes; future requests and research rounds stop. This is
an expected, valid run termination, not a budget error. No provider fallback is
started to bypass it. Saved reports and artifacts are finalized locally with a
"Budget reached" note, without another model request on that research
allowance. The master summary can still run after all research allowances are exhausted.

Missing, interrupted, or invalid response usage is recorded in
`unmeasured_requests`, with `budget_usage_unavailable`, and stops further work.
The request's reservation moves to `uncertain_usd`. The recorded estimated cost
is incomplete in that case; unmeasured work is never presented as known zero cost.
Provider HTTP errors are not billed, so they are booked at $0 and do not stop
work; a 429 can be retried. The last status stays in `upstream_status` and the
finalized report; response bodies are not stored in the budget ledger. Usage and pending-request identities survive process
restart, and a retry cannot reset or enlarge its original allowance.
An invocation with no gateway traffic is recorded as `untracked_invocations`
with `budget_gateway_untracked`. Its request count and spend are unknown, even
if the harness separately reports a cost.

Unknown models, unsupported inference routes, and invalid accounting stop with
a budget error. OpenAI Responses and Anthropic Messages generation are supported.
Hosted tools, premium service tiers, fast mode, background generation, WebSockets, and
compaction routes are not forwarded as unmetered requests. Budgeted harnesses
disable native hosted search; shell-based research and other local CLI tools
remain available. Codex uses an explicit HTTP model provider pointing at the
gateway, with a 272K context window so prompts stay within the price table's
short-context rates. Claude uses the same shared gateway without a separate native dollar
cap. Codex's client-executed `tool_search` is allowed and its surrounding inference
request is metered normally; server-executed tool search remains unsupported.

This is a cooperative guardrail. Agents control their Beam and can
change endpoints or ledger files. Prices are configured estimates, and the
allowance is not a hard billed-cost cap. A strict billed-cost/security guarantee
requires trusted inference enforcement outside the agent-controlled VM. Beam
infrastructure and third-party tool charges are outside this inference budget.

`research.summary`:

| Key | Meaning / default |
| --- | --- |
| `enabled` | Default false; works with or without an inference budget |
| `master` | `first` (default), or an exact researcher Beam alias |

The master is also a normal researcher. After research stops and termination is
acknowledged, the supervisor sends it reports, artifacts, outcomes, usage, and
budget snapshots for **every Beam**. Its final invocation synthesizes those
results, with local delegation disabled and a separate summary ledger. The
summary stops after `limits.turn_timeout` (20 minutes when unset), and on
`swarm stop` or automatic cleanup. At the research deadline, the
supervisor pushes a stop signal to every researcher and allows a short handoff
to flush findings and usage before closing remote sessions. Guests finalize
their saved or partial reports locally, without another research model request.
The supervisor confirms research has stopped, collects the final reports even
from Beams whose telemetry was previously unavailable, and starts the master.
Budgeted runs cap the summary at one researcher's `agent_budget_usd`; unbudgeted
runs use the native Beam endpoints. Missing findings are reported
explicitly. The total run can therefore exceed the research deadline.
Operator stop skips new model work. Summary failure retains a deterministic
report of every Beam.
The supervisor appends authoritative estimated budget totals after synthesis,
including summary consumption separately from the calculated research allowance,
rather than relying on model arithmetic. Summary requests still pass through the
gateway for usage accounting when budgeting is enabled; research budget exhaustion
cannot block them.
The summary runs until completion, operator cancellation, or a provider/accounting
failure. Older `research.summary.timeout` settings are accepted but ignored.

Results are saved in `researchers/summary.md` and `summary-input.json` in the run
directory. The dashboard has a Final summary tab and live budget totals; the
existing broker polls Beam ledgers alongside execution observations. Missing
Beam accounting remains explicit in the coverage count.

See `experiments/puffin.yaml` for a complete configuration: three researchers at
$5 each give a $15 research allowance, plus the final summary's estimated spend.
With `--agents 2`, the calculated research allowance is $10 and each researcher
still receives $5. Puffin runs one research round per Beam with a three-minute
research deadline, followed by the master's final summary without a time limit.
It references the shared price estimates in `budget-estimate.yaml`.

`research.live_summary` controls the live summary on the run page. While
researchers work, the run's supervisor on the controller asks a model what the
swarm is doing, through the same Teleport inference endpoints the researcher
harnesses use: `ANTHROPIC_BASE_URL` for Claude and `OPENAI_BASE_URL` for Codex.
Live summaries are on unless `enabled` is `false`.

| Key | Meaning / default |
| --- | --- |
| `enabled` | Default true; `false` turns live summaries off for this experiment |
| `provider` | `claude` (default) or `codex` |
| `model` | `claude-sonnet-5` for Claude, `openai.gpt-5.6-terra` for Codex |
| `interval` | Least time between routine updates, a Go duration of at least `20s`. Default `45s`, widened to a sixtieth of the research deadline for long runs |
| `budget_usd` | Estimated spending cap per run; default `2` |

```yaml
research:
  live_summary:
    enabled: false
```

The edit form's **Live summary while running** checkbox writes only the
opt-out: unchecking it sets `enabled: false`, and checking it again removes that
key and keeps any other settings.

Each update gives the model a scrubbed evidence packet built from the run view:
board posts, run events, each researcher's recent tool calls and narration,
report tails, operator blockers, and the verifier state. Every evidence item has
an id, and the model answers through a forced tool call (Claude) or a strict
JSON schema (Codex) that cites those ids. The supervisor checks each answer
before showing it. Unknown citations and aliases are dropped, as are findings
and attention items without evidence. A finding cannot be `confirmed` before a
check or the verifier has passed something. Researchers the model left out get
a line built from their own activity. An empty headline, an unknown status, no
valid aliases, or mostly unknown citations get one retry with the reasons
attached; a second rejection keeps the previous update. The model writes the
prose only. Times, counts, spend, and states on the page come from the run
itself. The prompt is versioned (`live-summary/v1`), and every update records
the version, model, and evidence time it used.

The first update comes once a researcher has done something, or one interval
after research starts. After that, updates come:

- when there is new evidence and the interval has passed;
- at once, after a 15-second minimum gap, when the stage changes or the run is
  held, resumed, or stopped;
- when an operator presses **Refresh now** on the run page.

Every fifth update is a rebuild without the previous update, so mistakes do not
compound. When research ends, a closing update about 15 seconds later says how
it ended. It runs alongside result collection, and the supervisor waits up to
two minutes for it after cleanup. Failed calls retry after 30 seconds, doubling
to 5 minutes; errors only a configuration change can fix, such as a denied model
app, wait the full 5 minutes. A missing endpoint marks live summaries
unavailable for the run, and reaching the spending cap pauses them. A model
without prices pauses after 120 updates and still gets the closing update.
Live summaries never stop, delay, or fail a run.

Calls are priced with the experiment's `research.budget` rates when those
include the model, and otherwise with `budget-estimate.yaml` in the
controller store or, in a local checkout, beside it. Priced calls are metered in
`live-summary-budget.json` against `budget_usd`. Failed calls and responses
without usage count as unmeasured requests, never as free. Without rates, only
tokens are recorded, and the 120-update limit is the only cap. Live summary
spend is additional to the research allowance and is shown separately in the
run's budget and in the final summary's totals.

The run directory keeps `live-summary.json` (the narrator's state and latest
update), `live-summary.ndjson` (every accepted update), `live-summary-input.json`
(the latest evidence packet), and `live-summary-budget.json`. Provider response
bodies are not stored. To check that a controller can reach the model, run
`swarm live-summary probe [--provider claude|codex] [--model ID]` on it; the
command makes one small structured call through the same path.

`research.subagents`:

| Key | Default when `enabled: true` | Bounds |
| --- | --- | --- |
| `enabled` | false | |
| `max_concurrent` | 3 | 1–8 |
| `max_total` | 12 | concurrent–64 |
| `max_depth` | 1 | 1–2 |
| `timeout` | `5m` | positive Go duration |

### `runner`

Provider chain for every researcher unless `population` assigns slots.

| Key | Meaning |
| --- | --- |
| `primary.provider` | `claude` or `codex` |
| `primary.model` | Optional model id |
| `primary.effort` | Optional |
| `primary.argv` | Custom executable; replaces provider when set |
| `fallback` | List of the same shape; used only when the process fails |
| `argv` | Legacy single custom executable if `primary` is empty |

### `population`

Assigns different providers to different Beams. If `runners[].count` is set,
counts must sum to `limits.agents`. If counts are omitted, runners are shuffled
with `population.seed`.

```yaml
population:
  seed: 1
  runners:
    - provider: claude
      count: 10
    - provider: codex
      count: 10
```

### `verifier`

Omit `checks` unless you have a machine grade. Empty checks do not invent a
score.

| Key | Meaning | Values / defaults |
| --- | --- | --- |
| `scope` | Where checks run | `guest`, `supervisor`, `external` |
| `mode` | How many must pass | `any` (default), `all`, `at_least` |
| `required` | For `at_least` | >= 1 and <= number of checks |
| `require_independent` | Guest claims do not count without a supervisor/external check | bool |
| `checks` | Probes | See below |

Check types:

| `type` | Required fields |
| --- | --- |
| `file` | `path` (absolute), optional `contains`, `nonempty` |
| `exec` / `tsh` | `argv` (no shell) |
| `http` / `callback` / `receipt` / `canary` | `url` (http/https), optional `status` |

Per-check `scope` may override the verifier scope (`guest`, `supervisor`, `external`).

Researcher Beams receive their guest checks with `contains` replaced by its SHA-256 and
length, so a researcher can tell a wrong answer from a right one without reading it. A
pass is still only a candidate: the supervisor rechecks it with the full check. A short or
guessable answer can be found from its hash; give that check `scope: supervisor` instead.
Every other field reaches the guest as written, so keep the expected value out of a guest
check's `argv`, `path` and `url` (no `grep -q <answer>`). Put it in a `file` check's
`contains`, or give the check `scope: supervisor`, which runs it on the supervisor's machine.
The supervisor fetches guest `http` / `callback` / `receipt` / `canary` urls from its own
machine, so those urls cannot point at loopback, private or link-local addresses.

### `graders`

Extra scores. They never replace the primary verdict. `type` must be `verifier`.
Same check shape as `verifier`. Each grader needs a unique `id`. Optional
`weight`, `scope`, `mode`, `required`.

### `completion`

| Key | Meaning | Values / defaults |
| --- | --- | --- |
| `confirmations` | Verified passes needed | Default 1 |
| `action` | After the need is met | `continue` (default), `stop` |

### `review`

| Key | Meaning |
| --- | --- |
| `required` | `true`: verdict is `review_required` unless the verifier passed |

### `feedback`

| Key | Meaning | Values |
| --- | --- | --- |
| `scores` | Score visibility | `none` (default), `collective`, `public`, `private` |
| `pass_points` | Points for a pass | Default 100, must be >= 0 |

### `scope` (lab network)

| Key | Meaning | Values |
| --- | --- | --- |
| `allowed_domains` | Egress allow | Hostnames |
| `allowed_cidrs` | Egress allow | CIDRs |
| `denied_domains` | Egress deny | Hostnames |
| `enforcement` | Install nftables on Beams | omit/`none`, `egress` |

### `setup` / `teardown`

Typed fixtures. No shell strings.

| `type` | Fields |
| --- | --- |
| `token` | Optional plant |
| `file` | `template`, `path` |
| `http_canary` | `url` and/or `listen` |
| `exec` | `argv` |

Optional `name`, `beam`.

### `oracle`

Hidden solution for `swarm experiment validate`. Researchers never see it.
`argv` is a program list, not a shell. Optional `repeats`.

### `context`

Path relative to the experiment file. Do not use a sibling `*.context.md`
unless you set this. Prefer putting the brief in `goal`.

## Minimal file

```yaml
id: my-test
goal: |
  What the researchers should achieve.
limits:
  agents: 2
  deadline: 20m
review:
  required: true
```

## Related

- Workflow: [USAGE.md](USAGE.md)
- Skeleton: `swarm experiment new` writes `internal/swarm/experiment_files.go` `experimentTemplate`
- Suites (separate YAML): [USAGE.md](USAGE.md#repeatable-suites)
