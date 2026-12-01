import { readFileSync, writeFileSync, existsSync } from "node:fs";
import { join } from "node:path";
import { randomBytes, randomUUID } from "node:crypto";
import { parseCR, serializeCR, validateChangeSemantics, validateCommands, type CR, type Operation } from "../shared/cr";
import { runnerArgs, parseRunnerReply } from "../shared/executor";
import { getRequest, listRequests, type AccessRequest } from "../shared/teleport";
import {
  getProxy,
  REPO,
  ambientEnv,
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

export const ALLOW: Record<string, string[]> = { kube: ["kubectl"] };

export type Emit = (line: string) => void;
const stdout: Emit = (l) => console.log(l);

export interface CRRun {
  requestId: string;
  target: "kube";
  username?: string;
  beam?: string;
  beamUuid?: string;
  phase?: string;
  /** when the executor was torn down (close) */
  closedAt?: string;
}

/** Phases after which nothing further can run (COMPLETE is not terminal: it still offers rollback). */
export const TERMINAL = ["ROLLED_BACK", "ROLLBACK_FAILED", "ABORTED"];

// ---- submit = register executor, then file the request --------------------------------

export async function submit(file: string, target: CRRun["target"], emit: Emit = stdout, parentBeam?: string, humanOwner?: string, kubeCluster = process.env.CR_KUBE_CLUSTER): Promise<CRRun> {
  if (target !== "kube") throw new Error("Native change requests currently support the Kubernetes target only");
  const approvalRole = process.env.CR_APPROVAL_ROLE;
  if (!approvalRole) throw new Error("Choose the write-access request role with npm run oncall -- setup or CR_APPROVAL_ROLE");
  const cr = parseCR(readFileSync(file, "utf8"));
  validateCommands(cr, ALLOW[target]);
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
      const result = await beamExecOk(parentBeam, ["bash", "/home/beams/investigate/submit-cr.sh", remotePlan, parentBeam, owner, approvalRole]);
      const submitted = JSON.parse(result.trim().split("\n").filter((line) => line.startsWith("{")).at(-1)!) as CRRun;
      if (!submitted.requestId || !submitted.beamUuid) throw new Error("investigator returned an invalid executor binding");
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
  const executor: CRRun = { requestId: "", target, beam: beam.id, beamUuid: beam.uuid };
  stepLog(`executor beam ${beam.id} created`);
  try {
    const username = (await requireRequestRoleNotStanding(beam.id, approvalRole)).active?.username;
    if (!username) throw new Error("executor has no native Teleport identity");
    executor.username = username;
    const withExecutor: CR = {
      ...cr,
      executor: {
        username,
        beam: beam.id,
        uuid: beam.uuid,
        owner,
        ...(parentBeam ? { parent: parentBeam, caller: investigatorCaller } : {}),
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
    const boot = await beamExecOk(beam.id, ["bash", "/home/beams/plan-runner/bootstrap.sh", getProxy(), kubeCluster, approvalRole, ...(process.env.CR_REQUEST_DURATION ? [process.env.CR_REQUEST_DURATION] : [])]);
    for (const line of boot.split("\n")) {
      if (line.trim()) emit(line);
    }
    executor.requestId = (await beamExecOk(beam.id, ["cat", "/home/beams/plan-runner/request-id"])).trim();
    if (!/^[0-9a-f-]{36}$/.test(executor.requestId)) throw new Error("bootstrap did not return an Access Request id");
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
    throw error;
  }
}

export async function requestStatus(id: string): Promise<AccessRequest | undefined> {
  return getRequest(id, { proxy: getProxy() });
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
  if (!st?.beamUuid) throw new Error(`no executor known for ${id} (locally or in Teleport)`);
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
  for (const line of reply.output.split("\n")) emit("    " + line);
  const st = loadState(id);
  if (st) { st.phase = reply.status.phase; saveState(st); }
  return reply;
}

/** Execute until complete, or unwind completed steps after failure. */
export async function runCR(id: string, emit: Emit = stdout, o: RunOptions = {}): Promise<string> {
  for (let i = 0; i < 100; i++) {
    const status = await executorStatus(id, emit, o);
    emit(`phase=${status.phase} approved=${status.approved} available=[${status.available.join(", ")}]`);
    if (status.phase === "UNCERTAIN") throw new Error("execution outcome uncertain; inspect Kubernetes and audit records and file a new request");
    if (!status.approved) {
      emit(`waiting for approval: ${status.approvalNote ?? ""}`);
      await new Promise((resolve) => setTimeout(resolve, 10_000));
      continue;
    }
    if (TERMINAL.includes(status.phase) || status.phase === "COMPLETE") {
      const st = loadState(id);
      if (st) { st.phase = status.phase; saveState(st); }
      emit(`change request ${id}: ${status.phase}`);
      return status.phase;
    }
    const next = status.available.includes("execute") ? "execute" : status.available.includes("rollback") ? "rollback" : undefined;
    if (!next) throw new Error("no operation available; check executor status before continuing");
    await callOperation(id, next, emit, o);
  }
  throw new Error("operation limit reached; check executor status before continuing");
}

// ---- teardown --------------------------------------------------------------------------

export async function teardown(id: string, emit: Emit = stdout): Promise<void> {
  const st = await stateFor(id);
  if (!st) throw new Error(`no executor known for ${id} (locally or in Teleport)`);
  if (st.beam) {
    // The exact argv plan-runner ran lives only in its own log (Teleport audits the plan and the
    // kube.request effects, not the commands). Keep it before the beam disappears.
    const logPath = join(stateDir(), `${id}.exec.log`);
    stepLog(`save executor log → ${logPath}`);
    try {
      await beamScpFrom(st.beamUuid ?? st.beam, "/home/beams/logs/plan-runner.log", logPath);
      emit(`executor log saved: ${logPath}`);
      const summaryPath = join(stateDir(), `${id}.summary.md`);
      writeFileSync(summaryPath, executionSummary(id, st, readFileSync(logPath, "utf8")));
      emit(`execution summary: ${summaryPath}`);
    } catch (e) {
      emit(`executor log not saved (${(e as Error).message})`);
    }
    try {
      const journalPath = join(stateDir(), `${id}.exec-state.json`);
      await beamScpFrom(st.beamUuid ?? st.beam, "/home/beams/plan-runner/state/state.json", journalPath);
      emit(`execution journal saved: ${journalPath}`);
    } catch (error) { emit(`execution journal not saved (${(error as Error).message})`); }
    stepLog(`remove beam ${st.beam}`);
    await removeBeam(st.beamUuid ?? st.beam);
  } else emit(`executor beam already gone (no log to save)`);
  saveState({ requestId: id, target: st.target, phase: "TORN_DOWN", closedAt: new Date().toISOString() });
  emit(`torn down ${id}`);
}

// ---- listing / recovery (Teleport is the source of truth) ------------------------------

/** Recognize bound plans independently of the currently configured request role. */
export async function listCRs(): Promise<AccessRequest[]> {
  const all = await listRequests({ proxy: getProxy() });
  return all.filter((r) => {
    try { return parseCR(r.reason).executor?.username === r.user; }
    catch { return false; }
  }).sort((a, b) => (a.created < b.created ? 1 : -1));
}

/** Recover execution endpoints from native request bindings and live beam UUIDs. */
export async function recoverExecutors(): Promise<Map<string, CRRun>> {
  const [requests, beams] = await Promise.all([listCRs(), listBeams()]);
  const byUuid = new Map(beams.map((b) => [b.uuid, b]));
  const out = new Map<string, CRRun>();
  for (const req of requests) {
    let cr: CR;
    try {
      cr = parseCR(req.reason);
    } catch {
      continue;
    }
    const binding = cr.executor;
    if (!binding || req.user !== binding.username) continue;
    const beam = byUuid.get(binding.uuid);
    const local = loadState(req.id);
    let phase = beam ? local?.phase ?? "READY" : "BEAM_GONE";
    if (local?.closedAt) phase = "TORN_DOWN";
    const recovered: CRRun = {
      requestId: req.id,
      target: "kube",
      username: binding.username,
      beamUuid: binding.uuid,
      beam: beam?.id,
      phase,
      closedAt: local?.closedAt,
    };
    out.set(req.id, recovered);
    if (!local) saveState(recovered);
  }
  return out;
}

/** Local cache first, then Teleport. */
async function stateFor(id: string): Promise<CRRun | undefined> {
  const local = loadState(id);
  if (local?.beam && local.beamUuid) return local;
  return (await recoverExecutors()).get(id) ?? local;
}

export function saveState(st: CRRun) {
  writeFileSync(join(stateDir(), `${st.requestId || st.beamUuid}.json`), JSON.stringify(st, null, 2), { mode: 0o600 });
}

export function loadState(id: string): CRRun | undefined {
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
  const denied = events.filter((e) => /RBAC denied/.test(e.msg ?? ""));
  if (denied.length) lines.push("", `## Denied by Teleport RBAC: ${denied.length}`, ...denied.map((d) => `- step ${d.step}`));
  lines.push("", "## Where to look in Teleport", "", `- audit log: kube.request by ${st.username ?? "?"} on the cluster; native SSH sessions on beam ${st.beamUuid ?? st.beam ?? "?"}; request ${id}`);
  return lines.join("\n") + "\n";
}
