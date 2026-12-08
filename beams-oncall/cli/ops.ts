import { readFileSync, writeFileSync, existsSync, chmodSync, renameSync, rmSync, readdirSync } from "node:fs";
import { join } from "node:path";
import { randomBytes, randomUUID } from "node:crypto";
import { z } from "zod";
import { parseCR, serializeCR, validateChangeSemantics, validateCommands, type CR, type ExecutorRef, type Operation } from "../shared/cr";
import { runnerArgs, parseRunnerReply } from "../shared/executor";
import { getRequest, listRequests, normalizeRequests, runJson, runOk, type AccessRequest, type TshStatus } from "../shared/teleport";
import { requestEnv } from "../shared/native";
import { terminalText } from "../shared/text";
import { ownerList, verifyNativeOwners } from "../plan-runner/native-access";
import {
  getProxy,
  REPO,
  beamExec,
  beamExecOk,
  beamInit,
  beamScpFrom,
  requireRequestRoleNotStanding,
  bundle,
  createBeam,
  currentUser,
  listBeams,
  removeBeam,
  stateDir,
  step as stepLog,
} from "./beamops";

export type { Operation } from "../shared/cr";

export type Emit = (line: string) => void;
const stdout: Emit = (l) => console.log(terminalText(l));

export interface CRRun {
  requestId: string;
  target: "kube";
  username?: string;
  beam?: string;
  beamUuid?: string;
  phase?: string;
  plan?: string;
  /** when the executor was torn down (close) */
  closedAt?: string;
}

const RunSchema = z.object({
  requestId: z.uuid(), target: z.literal("kube"), username: z.string().min(1).optional(),
  beam: z.string().min(1).optional(), beamUuid: z.uuid().optional(),
  phase: z.string().optional(), plan: z.string().optional(), closedAt: z.iso.datetime().optional(),
});

function requireId(id: string): void {
  if (!z.uuid().safeParse(id).success) throw new Error("invalid Access Request or beam UUID");
}

/** Phases after which nothing further can run (COMPLETE is not terminal: it still offers rollback). */
export const TERMINAL = ["ROLLED_BACK", "ROLLBACK_FAILED", "ROLLBACK_PARTIAL", "ABORTED"];

// ---- submit = register executor, then file the request --------------------------------

export async function submit(file: string, emit: Emit = stdout, parentBeam?: string, humanOwner?: string, kubeCluster = process.env.CR_KUBE_CLUSTER): Promise<CRRun> {
  const approvalRole = process.env.CR_APPROVAL_ROLE;
  if (!approvalRole) throw new Error("Choose the write-access request role with npm run oncall -- setup or CR_APPROVAL_ROLE");
  const cr = parseCR(readFileSync(file, "utf8"));
  validateCommands(cr, ["kubectl"]);
  validateChangeSemantics(cr);
  const caller = await currentUser();
  const owner = humanOwner ?? caller;
  if (!owner) throw new Error("No active Teleport user");
  if (parentBeam && !humanOwner) {
    // Native ownership follows creation: delegate submission through the investigator.
    await requireRequestRoleNotStanding(parentBeam, approvalRole);
    const remotePlan = `/home/beams/investigate/submit-${randomUUID()}.yaml`;
    const { beamScp } = await import("./beamops");
    await beamScp(file, parentBeam, remotePlan);
    try {
      const argv = ["bash", "/home/beams/investigate/submit-cr.sh", remotePlan, parentBeam, owner, approvalRole];
      const result = await beamExec(parentBeam, argv);
      const line = result.stdout.trim().split("\n").filter((text) => text.startsWith("{")).at(-1);
      if (result.code !== 0) {
        const error = new Error(`in beam ${parentBeam}: ${argv.join(" ")} failed (exit ${result.code}): ${result.stderr.trim() || result.stdout.trim()}`);
        // The investigator prints its executor when the request was filed before the failure.
        if (!line) throw error;
        const filed = RunSchema.parse(JSON.parse(line));
        saveState(filed);
        throw Object.assign(error, { run: filed });
      }
      const submitted = RunSchema.parse(JSON.parse(line!));
      if (!submitted.beamUuid || !submitted.beam) throw new Error("investigator returned an invalid executor binding");
      saveState(submitted);
      return submitted;
    } finally { await beamExec(parentBeam, ["rm", "-f", remotePlan]); }
  }
  if (!kubeCluster) throw new Error("Set CR_KUBE_CLUSTER or kube_cluster in ~/.oncallrc before submitting");
  const investigatorCaller = parentBeam ? caller : undefined;
  if (parentBeam && !investigatorCaller) throw new Error("Parent investigator has no native Teleport identity");
  const runId = randomBytes(3).toString("hex");
  if (!process.env.ONCALL_PACKAGED) await bundle("bundle:plan-runner");
  stepLog("create executor beam with delegated read access");
  const beam = await createBeam();
  const executor: CRRun = { requestId: "", target: "kube", beam: beam.id, beamUuid: beam.uuid };
  stepLog(`executor beam ${beam.id} created`);
  try {
    const username = (await requireRequestRoleNotStanding(beam.id, approvalRole)).active?.username;
    if (!username) throw new Error("executor has no native Teleport identity");
    executor.username = username;
    // The reviewer approves exactly who can open a shell in the executor, and every check holds the beam to that list.
    const owners = ownerList(await beamExecOk(beam.id, ["cat", "/etc/teleport-beam/owners"], { echo: false }));
    if (owners.some((name) => !name)) throw new Error("executor beam lists no SSH owners");
    const withExecutor: CR = {
      ...cr,
      executor: {
        username,
        beam: beam.id,
        uuid: beam.uuid,
        owner,
        ...(parentBeam ? { parent: parentBeam, caller: investigatorCaller } : {}),
        owners,
      },
    };
    const crFile = join(stateDir(), `cr-${runId}.yaml`);
    writeFileSync(crFile, serializeCR(withExecutor), { mode: 0o600 });
    stepLog("ship the executor's immutable plan and native bootstrap");
    await beamInit(beam.id, [
      { local: join(REPO, "dist/plan-runner.mjs"), remote: "plan-runner/plan-runner.mjs" },
      { local: join(REPO, "plan-runner/bootstrap.sh"), remote: "plan-runner/bootstrap.sh" },
      { local: join(REPO, "plan-runner/invoke.sh"), remote: "plan-runner/invoke.sh" },
      { local: crFile, remote: "plan-runner/cr.yaml" },
    ], `executor-${runId}`);
    stepLog("file the Access Request as the executor and initialize plan-runner");
    const boot = await beamExecOk(beam.id, ["bash", "/home/beams/plan-runner/bootstrap.sh", getProxy(), kubeCluster, approvalRole]);
    for (const line of boot.split("\n")) {
      if (line.trim()) emit(line);
    }
    const requestId = (await beamExecOk(beam.id, ["cat", "/home/beams/plan-runner/request-id"])).trim();
    if (!/^[0-9a-f-]{36}$/.test(requestId)) throw new Error("bootstrap did not return an Access Request id");
    executor.requestId = requestId;
    executor.plan = serializeCR(withExecutor);
    executor.phase = "PENDING_APPROVAL";
    saveState(executor);
    emit(`change request ${executor.requestId} filed (PENDING). Executor ${username} in beam ${beam.id} is waiting for approval.`);
    return executor;
  } catch (error) {
    // Bootstrap may file the request before initialization fails. Preserve that
    // reviewed binding and beam so the operator can inspect and tear it down.
    if (!executor.requestId) {
      const filed = await beamExec(beam.uuid, ["cat", "/home/beams/plan-runner/request-id"], { echo: false }).catch(() => undefined);
      if (filed?.code === 0 && /^[0-9a-f-]{36}$/.test(filed.stdout.trim())) {
        executor.requestId = filed.stdout.trim();
        executor.phase = "BOOTSTRAP_FAILED";
        saveState(executor);
        emit(`executor initialization failed; inspect request ${executor.requestId} and beam ${beam.id}`);
      }
    }
    if (!executor.requestId) await removeBeam(beam.uuid).catch(() => {});
    else Object.assign(error as Error, { run: executor });
    throw error;
  }
}

export async function requestStatus(id: string): Promise<AccessRequest | undefined> {
  requireId(id);
  return await getRequest(id, { proxy: getProxy(), env: requestEnv() }) ?? (await listCRs()).find((request) => request.id === id && request.visibility === "owned");
}

/** Everyone listed can open a shell in the executor and use its access, so none of them may review it. */
function canDrive(executor: ExecutorRef, user: string): boolean {
  return executor.owner === user || !!executor.owners?.includes(user);
}

export function approvalWarning(request: Pick<AccessRequest, "user" | "roles">): string {
  return `Approving grants ${request.user} ${request.roles.join(", ") || "the requested roles"} directly. This view cannot verify that ${request.user} is the executor beam named in the plan.`;
}

/** Teleport authorizes the independent reviewer; the reason is the plan being reviewed. */
export async function reviewCR(id: string, decision: "approve" | "deny", reason: string): Promise<string> {
  if (!reason.trim()) throw new Error("Enter a review reason");
  requireId(id);
  const [request, status] = await Promise.all([getRequest(id, { proxy: getProxy(), env: requestEnv() }), runJson<TshStatus>(["tsh", "--proxy", getProxy(), "status", "--format", "json"], { env: requestEnv(), echo: false })]);
  const reviewer = status.active?.username ?? status.username;
  if (!reviewer) throw new Error("No active human Teleport user");
  if (!request) throw new Error("request is not visible to the reviewer");
  const cr = parseCR(request.reason);
  if (!cr.executor || cr.executor.username !== request.user || canDrive(cr.executor, reviewer)) throw new Error("request is not bound to a separate submitter");
  return terminalText(await runOk(["tsh", "--proxy", getProxy(), "request", "review", `--${decision}`, "--reason", reason, id], { env: requestEnv() }));
}

// ---- operations ------------------------------------------------------------------------

/** What the executor reports about itself (the `status` command). The executor owns this state; the CLI only displays it. */
export interface ExecutorStatus {
  phase: string;
  approved: boolean;
  approvalNote?: string;
  request: string | null;
  executor: string | null;
  summary: string;
  steps: Array<{ name: string; ran: boolean; runOk?: boolean; verified?: boolean; rolledBack?: boolean; run: string; verify?: string; rollback?: string }>;
  /** operations callable right now: empty until approved, and empty while a command runs */
  available: Operation[];
  progress?: { done: number; total: number };
  next_execute: string | null;
  next_rollback: string | null;
  /** the command running at this moment, if any */
  inflight?: { op: Operation; step: string; kind: string; since: string; caller: string } | null;
  /** every command the executor ran, in order */
  log?: Array<{ at: string; op: string; step: string; kind: string; caller: string; code: number }>;
  updated_at?: string;
}

export interface RunOptions {
  expect?: string;
}

async function invokeExecutor(id: string, op: Operation | "status", o: RunOptions) {
  const st = await stateFor(id);
  if (!st?.beamUuid || !st.beam) throw new Error(`no executor known for ${id} (locally or in Teleport)`);
  const result = await beamExec(st.beamUuid, runnerArgs(op, o.expect), { echo: false, timeoutMs: 15 * 60_000 });
  let reply;
  try { reply = parseRunnerReply<ExecutorStatus>(result.stdout); }
  catch { throw new Error(`native executor response unavailable: ${result.stderr.trim() || result.stdout.trim()}. Check status before trying another operation.`); }
  if (reply.denied) throw new Error(reply.output.replace(/^DENIED:\s*/, ""));
  if (!reply.status) throw new Error("native executor did not return status");
  return { ...reply, status: reply.status };
}

export async function executorStatus(id: string, _emit: Emit = stdout, o: RunOptions = {}): Promise<ExecutorStatus> {
  return (await invokeExecutor(id, "status", o)).status;
}

/** One native invocation; command failures still return state for deliberate rollback. */
export async function callOperation(id: string, op: Operation, emit: Emit = stdout, o: RunOptions = {}): Promise<{ output: string; status: ExecutorStatus }> {
  const reply = await invokeExecutor(id, op, o);
  for (const line of terminalText(reply.output).split("\n")) emit("    " + line);
  const st = loadState(id);
  if (st) { st.phase = reply.status.phase; saveState(st); }
  return reply;
}

/** Execute until complete, or unwind completed steps after failure. */
export async function runCR(id: string, emit: Emit = stdout, o: RunOptions = {}): Promise<string> {
  // Waiting for a reviewer and running operations have separate limits.
  let operations = 0, waits = 0;
  while (true) {
    const status = await executorStatus(id, emit, o);
    emit(`phase=${status.phase} approved=${status.approved} available=[${status.available.join(", ")}]`);
    if (status.phase === "UNCERTAIN") throw new Error("execution outcome uncertain; inspect Kubernetes and audit records and file a new request");
    if (TERMINAL.includes(status.phase) || status.phase === "COMPLETE") {
      const st = loadState(id);
      if (st) { st.phase = status.phase; saveState(st); }
      emit(`change request ${id}: ${status.phase}`);
      return status.phase;
    }
    if (!status.approved) {
      const note = terminalText(status.approvalNote ?? "");
      // Only a pending request can still be approved (plan-runner/approval.ts rejectionReason).
      if (!/ is PENDING,/.test(note)) throw new Error(`request ${id} cannot run (${note}). File a new change request.`);
      if (++waits > 90) throw new Error(`stopped waiting for approval of request ${id} after 15 minutes (${note}). After a reviewer approves it, run npm run oncall -- run ${id} again.`);
      emit(`waiting for approval: ${note}`);
      await new Promise((resolve) => setTimeout(resolve, 10_000));
      continue;
    }
    if (++operations > 100) throw new Error("operation limit reached; check executor status before continuing");
    const next = status.available.includes("execute") ? "execute" : status.available.includes("rollback") ? "rollback" : undefined;
    if (!next) throw new Error("no operation available; check executor status before continuing");
    await callOperation(id, next, emit, o);
  }
}

// ---- teardown --------------------------------------------------------------------------

export async function teardown(id: string, emit: Emit = stdout): Promise<void> {
  const st = await stateFor(id);
  if (!st) throw new Error(`no executor known for ${id} (locally or in Teleport)`);
  if (st.beam) {
    const beamUuid = st.beamUuid!;
    // The exact argv plan-runner ran lives only in its own log (Teleport audits the plan and the
    // kube.request effects, not the commands). Keep it before the beam disappears.
    const logPath = join(stateDir(), `${id}.exec.log`);
    stepLog(`save executor log → ${logPath}`);
    const failures: string[] = [];
    async function archive(remote: string, local: string) {
      const temporary = `${local}.${randomUUID()}.tmp`;
      try {
        await beamScpFrom(beamUuid, remote, temporary);
        chmodSync(temporary, 0o600);
        renameSync(temporary, local);
      } finally { rmSync(temporary, { force: true }); }
    }
    try {
      await archive("/home/beams/logs/plan-runner.log", logPath);
      emit(`executor log saved: ${logPath}`);
      const summaryPath = join(stateDir(), `${id}.summary.md`);
      const summary = executionSummary(id, st, readFileSync(logPath, "utf8"));
      writeFileSync(summaryPath, summary, { mode: 0o600 });
      chmodSync(summaryPath, 0o600);
      emit(`execution summary: ${summaryPath}`);
      // A script posts this as the incident record, and the beam running the app may be removed next.
      emit(summary.trimEnd());
    } catch (e) {
      failures.push(`executor log/summary not saved (${(e as Error).message})`);
    }
    try {
      const journalPath = join(stateDir(), `${id}.exec-state.json`);
      await archive("/home/beams/plan-runner/state/state.json", journalPath);
      emit(`execution journal saved: ${journalPath}`);
    } catch (error) { failures.push(`execution journal not saved (${(error as Error).message})`); }
    if (failures.length) {
      // plan-runner writes this marker before its journal and runs nothing without one. Only exit 0
      // proves it is missing: tsh exits 1 on its own failures too.
      const neverInitialized = (await beamExec(beamUuid, ["test", "!", "-e", "/home/beams/plan-runner/state/initialized"], { echo: false })).code === 0;
      if (!neverInitialized) throw new Error(`Executor retained; retry teardown after archiving succeeds: ${failures.join("; ")}`);
      emit(`setup had failed, removing the executor anyway: ${failures.join("; ")}`);
    }
    stepLog(`remove beam ${st.beam}`);
    await removeBeam(st.beamUuid ?? st.beam);
  } else emit(`executor beam already gone (no log to save)`);
  saveState({ requestId: id, target: st.target, phase: "TORN_DOWN", closedAt: new Date().toISOString() });
  emit(`torn down ${id}`);
}

// ---- listing / recovery (Teleport is the source of truth) ------------------------------

// Read the deployment binding and provisioned SSH ownership in one native
// invocation. Neither log text nor a reason establishes this binding.
const READ_BINDING = `const fs = require('node:fs'); process.stdout.write(JSON.stringify({
  request: fs.readFileSync('/home/beams/plan-runner/request-id', 'utf8').trim(),
  plan: fs.readFileSync('/home/beams/plan-runner/cr.yaml', 'utf8'),
  owners: fs.readFileSync('/etc/teleport-beam/owners', 'utf8'),
  nativeOwnership: fs.readFileSync('/etc/teleport-beam/sshd_config', 'utf8').split('\\n').includes('AuthorizedPrincipalsCommand /usr/local/bin/beams-authorized-principals %u %i')
}));`;

/** Read and verify a live executor binding before any workload action. */
async function ownedBinding(beam: { id: string; uuid: string; owner?: string }, owner: string) {
  const result = await beamExec(beam.uuid, ["node", "-e", READ_BINDING], { echo: false });
  if (result.code !== 0) throw new Error(`binding read failed (exit ${result.code}): ${result.stderr.trim() || result.stdout.trim()}`);
  const deployed = JSON.parse(result.stdout);
  requireId(deployed.request);
  const cr = parseCR(deployed.plan), binding = cr.executor;
  if (!binding || binding.owner !== owner || binding.uuid !== beam.uuid || binding.beam !== beam.id || beam.owner !== (binding.caller ?? owner) || deployed.nativeOwnership !== true) throw new Error("executor ownership does not match the deployed plan");
  verifyNativeOwners(binding, deployed.owners);
  return { cr, requestId: deployed.request };
}

/** The executor's own view of its request. Teleport refuses lookups from an executor that has
 * assumed its request, so then read the grant from its certificate: plan-runner checked the
 * request against this deployed plan before assuming it. */
async function executorRequest(beamUuid: string, requestId: string, cr: CR): Promise<AccessRequest | undefined> {
  const listed = await beamExec(beamUuid, ["tsh", "--proxy", getProxy(), "request", "ls", "--format", "json", "--my-requests"], { echo: false });
  if (listed.code === 0) return normalizeRequests(JSON.parse(listed.stdout)).find((item) => item.id === requestId);
  const [status, config] = await Promise.all([
    beamExecOk(beamUuid, ["tsh", "--proxy", getProxy(), "status", "--format=json"], { echo: false }),
    beamExecOk(beamUuid, ["cat", "/home/beams/plan-runner/config.sh"], { echo: false }),
  ]);
  const active = (JSON.parse(status) as TshStatus).active;
  if (!active?.active_requests?.includes(requestId)) throw new Error(`executor request lookup failed (exit ${listed.code}): ${listed.stderr.trim()}`);
  // plan-runner assumed it only after checking that it requests exactly this role (bootstrap.sh writes ROLE).
  const role = /^ROLE=(.+)$/m.exec(config)?.[1];
  return { id: requestId, user: cr.executor!.username, roles: role ? [role] : [], state: "APPROVED", reason: serializeCR(cr), created: "", expires: active.valid_until ?? "", accessExpiry: active.valid_until };
}

function cachedRuns(): CRRun[] {
  return readdirSync(stateDir()).filter((name) => /^[0-9a-f-]{36}\.json$/.test(name)).flatMap((name) => {
    try { return [RunSchema.parse(JSON.parse(readFileSync(join(stateDir(), name), "utf8")))]; } catch { return []; }
  });
}

/** Owned requests are retrieved through the executor when the human cannot see them.
 * Reviewable requests are presented as submitted; Teleport authorizes review. */
export type ListedRequest = AccessRequest & { visibility: "owned" | "reviewable" | "snapshot"; planUnavailable?: boolean };

export async function listCRs(): Promise<ListedRequest[]> {
  const [all, beamList, owner] = await Promise.all([
    listRequests({ proxy: getProxy(), env: requestEnv() }),
    listBeams().catch((error: Error) => error),
    currentUser(),
  ]);
  const visibleBeams = beamList instanceof Error ? undefined : beamList;
  const beams = visibleBeams ?? [];
  if (!owner) throw new Error("No active Teleport user");
  const candidates = new Set<string>();
  for (const req of all) {
    try { const binding = parseCR(req.reason).executor; if (binding?.owner === owner) candidates.add(binding.uuid); } catch { /* unrelated request */ }
  }
  const cache = cachedRuns();
  const ownsCachedRun = cache.some((run) => { try { return !run.closedAt && parseCR(run.plan ?? "").executor?.owner === owner; } catch { return false; } });
  // A reviewer may be unable to list Beams; someone with their own executors to look up must not get a partial list.
  if (beamList instanceof Error && (candidates.size || ownsCachedRun)) throw beamList;
  for (const run of cache) if (run.beamUuid && !run.closedAt) candidates.add(run.beamUuid);
  const inspected = new Map<string, string>();
  const owned = await Promise.all(beams.filter((beam) => candidates.has(beam.uuid)).map(async (beam) => {
    try {
      const { cr, requestId } = await ownedBinding(beam, owner);
      inspected.set(beam.uuid, requestId);
      const req = all.find((item) => item.id === requestId) ?? await executorRequest(beam.uuid, requestId, cr);
      if (!req || req.user !== cr.executor!.username || JSON.stringify(parseCR(req.reason)) !== JSON.stringify(cr)) return;
      const local = loadState(requestId);
      saveState({ requestId, target: "kube", username: cr.executor!.username, beam: beam.id, beamUuid: beam.uuid, phase: local?.phase ?? "READY", closedAt: local?.closedAt, plan: serializeCR(cr) });
      return { ...req, visibility: "owned" as const };
    } catch { return; }
  }));
  const output: ListedRequest[] = owned.filter((request): request is NonNullable<typeof request> => !!request);
  for (const req of all) {
    try {
      requireId(req.id);
      const cr = parseCR(req.reason);
      if (cr.executor && !canDrive(cr.executor, owner) && cr.executor.username === req.user) output.push({ ...req, visibility: "reviewable" });
    } catch { /* unrelated request */ }
  }
  // A local snapshot is for display only. It never authorizes review or deletion.
  for (const run of cache) {
    if (run.closedAt || !run.beamUuid || output.some((req) => req.id === run.requestId)) continue;
    if (inspected.has(run.beamUuid) && inspected.get(run.beamUuid) !== run.requestId) continue;
    if (!run.plan) {
      const reason = serializeCR({ kind: "change-request", summary: "Executor unavailable (no cached plan)", risk: "low", steps: [{ name: "unavailable", run: "(plan unavailable)" }] });
      output.push({ id: run.requestId, user: run.username ?? "unknown", roles: [], visibility: "snapshot", planUnavailable: true, state: !visibleBeams || beams.some((b) => b.uuid === run.beamUuid) ? "EXECUTOR_UNAVAILABLE" : "BEAM_GONE", reason, created: "", expires: "" });
      continue;
    }
    try {
      const cr = parseCR(run.plan);
      if (!cr.executor || cr.executor.owner !== owner || cr.executor.uuid !== run.beamUuid) continue;
      output.push({ id: run.requestId, user: cr.executor.username, roles: [], visibility: "snapshot", state: !visibleBeams || beams.some((b) => b.uuid === run.beamUuid) ? "EXECUTOR_UNAVAILABLE" : "BEAM_GONE", reason: run.plan, created: "", expires: "" });
    } catch { /* invalid snapshot */ }
  }
  return output.sort((a, b) => (a.created < b.created ? 1 : -1));
}

/** Recover endpoints only after checking their live ownership and deployed plan. */
export async function recoverExecutors(): Promise<Map<string, CRRun>> {
  const requests = await listCRs();
  const out = new Map<string, CRRun>();
  for (const req of requests) {
    if (req.visibility !== "owned") continue;
    const local = loadState(req.id);
    if (local?.beamUuid && !local.closedAt) out.set(req.id, local);
  }
  return out;
}

async function stateFor(id: string): Promise<CRRun | undefined> {
  requireId(id);
  const local = loadState(id);
  if (local?.beamUuid && !local.closedAt) {
    const [beams, owner] = await Promise.all([listBeams(), currentUser()]);
    const beam = beams.find((item) => item.uuid === local.beamUuid);
    if (!beam) {
      if (local.plan) {
        const cr = parseCR(local.plan);
        if (cr.executor?.owner !== owner || cr.executor.uuid !== local.beamUuid || cr.executor.beam !== local.beam) return undefined;
      }
      return { ...local, beam: undefined, phase: "BEAM_GONE" };
    }
    let deployed: Awaited<ReturnType<typeof ownedBinding>>;
    try { deployed = await ownedBinding(beam, owner); }
    catch (error) { throw new Error(`Executor retained; could not verify its live binding: ${(error as Error).message}`); }
    if (deployed.requestId !== id) throw new Error("executor request binding does not match");
    return { ...local, beam: beam.id, username: deployed.cr.executor!.username };
  }
  return (await recoverExecutors()).get(id);
}

export function saveState(st: CRRun) {
  requireId(st.requestId || st.beamUuid || "");
  const path = join(stateDir(), `${st.requestId || st.beamUuid}.json`);
  writeFileSync(path, JSON.stringify(st, null, 2), { mode: 0o600 });
  chmodSync(path, 0o600);
}

export function loadState(id: string): CRRun | undefined {
  requireId(id);
  const p = join(stateDir(), `${id}.json`);
  return existsSync(p) ? (JSON.parse(readFileSync(p, "utf8")) as CRRun) : undefined;
}

/**
 * A human-readable summary of what the executor did, from its own JSON log: the record of the change
 * (who asked, which identity acted, each command with exit code and duration, the final phase).
 * Native SSH and Kubernetes sessions provide the corresponding Teleport audit records.
 */
function executionSummary(id: string, st: CRRun, log: string): string {
  const events = log
    .split("\n")
    .filter((l) => l.startsWith("{"))
    .flatMap((l) => {
      try {
        return [JSON.parse(l)];
      } catch {
        return [];
      }
    });
  const cmds = events.filter((e) => e.msg === "command executed");
  const phase = cmds.length ? cmds[cmds.length - 1].phase : "(no operations)";
  const first = cmds[0]?.ts ?? events[0]?.ts ?? "";
  const last = cmds[cmds.length - 1]?.ts ?? events[events.length - 1]?.ts ?? "";
  const lines = [
    `# Change request ${id}: execution summary`,
    "",
    `- executor: ${st.username ?? "?"} in beam ${st.beam ?? "?"}`,
    `- window: ${first} → ${last}`,
    `- final phase: ${phase}`,
    `- operations: ${cmds.length}`,
    "",
    "## Commands run (as the delegated executor)",
    "",
  ];
  for (const c of cmds) {
    lines.push(`- ${c.ts}  ${c.op} · step ${c.step}.${c.kind} · exit ${c.code} · ${((c.ms ?? 0) / 1000).toFixed(1)}s · requested by ${c.caller}`);
    lines.push(`  \`${(c.argv ?? []).join(" ")}\``);
  }
  const refused = events.filter((e) => e.msg === "approval check failed" || e.msg === "denied");
  if (refused.length) lines.push("", `## Refused before running: ${refused.length}`, ...refused.map((e) => `- ${e.ts}  ${e.error ?? e.reason}`));
  lines.push("", "## Where to look in Teleport", "", `- audit log: kube.request by ${st.username ?? "?"} on the cluster; native SSH sessions on beam ${st.beamUuid ?? st.beam ?? "?"}; request ${id}`);
  return lines.join("\n") + "\n";
}
