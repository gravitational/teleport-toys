# Native Beams integration

The application uses [Beams](https://www.beams.run/) for workload identity,
services, optional tools images, and agent access requests. The terminal UI and
scriptable commands use the same operations. Reviews use the operator's current
human Teleport login and the tenant's review policy; the app does not create or
switch to a demo reviewer account.

| Responsibility | Implementation |
| --- | --- |
| Identity | `tsh beams add` with optional configured `--roles`; the runtime's native login agent signs requests |
| Cluster enrollment | Kubernetes join method with an exact service-account rule; kind uses public JWKS verification |
| Kubernetes | `tsh proxy kube CLUSTER --exec-cmd=kubectl --exec-arg=...`; tsh owns the temporary kubeconfig and proxy |
| Write elevation | Executor files `tsh request create --roles=CONFIGURED_ROLE --nowait`, then assumes the approved grant with `tsh login --request-id=...` |
| Shared tools | Optional `phase.yaml` selected with `CR_BEAM_PHASE` |
| Execution transport | `tsh beams exec UUID -- bash /home/beams/plan-runner/invoke.sh OP` |
| Investigation lifecycle | One-shot `beamctl` service, native logs, and an atomic result file |
| Recovery | Immutable executor references in Access Request reasons; proxy-scoped local result files |
| Caller authorization | Native SSH certificate ownership; provisioned owners must exactly match the reviewed human and investigator |
| Execution state | Atomic disk journal, exclusive process lock, and invocation IDs retained across SSH retries |

There are no application-managed per-run bots, bound-keypair enrollment tokens,
secondary tbot processes, or shared app-access identities. Beams manages its own
workload identities. Reviews use a human's normal Teleport login outside the
workload.

The configured request role grants namespace-scoped Kubernetes write access.
Teleport must allow the executor to read its own Access Request after elevation
so it can recheck approval. The example relies on Teleport's implicit visibility
of own requests and reviewable requests; it grants no blanket `access_request`
list/read permission, which would expose every request's complete reason and
plan. Verify own-request visibility with your deployed client and tenant policy.
Do not assign the write role as standing access to the operator or include it in
beam creation roles. Before approval, the executor has only delegated read access.
Your tenant must allow delegation of standing read roles, including for the
nested investigator-to-executor path. With no explicit beam role override,
Beams uses its native delegation defaults. Role names and label selectors are
owned by your tenant; the application assumes none.

The executor pins a request ID, native requester username, full deployed plan,
and executor reference. It fails closed for pending, denied, missing, expired,
malformed, or mismatched requests. Before every command it checks the live
request and assumes its grant through the native login agent. Teleport controls
the resulting Kubernetes permissions; the runner state machine also limits
execution to approved commands in order, one operation at a time, with verification
and reverse-order rollback. A role grant alone cannot enforce those plan semantics.

Authorization changes stop future commands. A command already accepted by the
Kubernetes API may finish, and rollback also needs unexpired approval. Progress
and invocation results persist in the executor's atomic journal.
Each operation writes intent before launching a command and holds an exclusive
lock until its result is committed. A retry with the same invocation ID returns
the recorded result. Missing or corrupt state never initializes implicitly.
An interrupted process or unfinished command blocks further operations; locks
are never stolen. Inspect Kubernetes and audit records and submit a new reviewed
plan instead of replaying a command with an uncertain outcome.

Beams provisions SSH owners from the creation identity's delegation chain. For
nested executors, that is the human and investigator. Laptop submissions with
an investigator route creation through that investigator. The runner requires
the provisioned owners and native SSH principal helper to match the deployment;
legacy beams without that enforcement fail closed. The SSH audit identifies the
caller; runner records refer to that audit instead of trusting a caller string.
The runner runs on demand. Neither the investigator nor executor publishes an
app or runs an HTTP server.
The investigator exits after writing its draft or conclusion. Submission through
its beam uses a separate native SSH invocation with the request role selected
at submission time. `beamctl logs investigator` shows its output. LLM calls use
the native gateway; there is no extra SSH recording client or application-managed
transcript service.

Before execution or removal, the operator verifies the live beam's native SSH
owner chain, deployed plan and request ID. Nested executors retain the human in
their SSH owner chain after the investigator is removed. A local cache entry does
not establish that binding. When the human cannot list the executor's request,
the operator retrieves it through the owned executor's native identity, using a
local cache for the current proxy. A local snapshot is labeled when its executor
is unreachable or gone. Removing a beam on another machine with `tsh beams rm`
does not save its log or journal. A missing beam can be marked torn down locally;
an unreachable beam is retained until its records can be archived and its binding
verified.

A separate reviewer sees requests Teleport permits them to review. They may not
have SSH access to the executor, so the TUI labels the executor binding as
unverified and displays the submitted request for review. Approving grants the
requested roles directly to the requester. A human can file a request with a
plan naming themselves as executor; no runner constrains that grant. The example
read role permits this. When the requester is the application executor and its
runner handles the operation, the runner independently compares the approved
request with its immutable deployed plan before executing. A Beam identity alone
does not establish that a runner is installed or confines use of the grant. The
example reviewer policy excludes holders of the read and write roles; adapt those
exclusions and role names to keep submitters and reviewers separate.

Primary references:

- [Beams](https://goteleport.com/docs/beams/)
- [Managed services](https://goteleport.com/docs/beams/long-running-agents/)
- [Delegated identity and architecture](https://www.beams.run/how-it-works/)

The `gravitational/core` and `gravitational/cloud` source trees were consulted
only to clarify CLI and delegation behavior. Live checks should use the deployed
tenant and client, since local source snapshots can differ.
