#!/usr/bin/env node
// One native SSH invocation, one operation on an immutable reviewed plan.
import { parseArgs } from "node:util";
import { readFileSync, appendFileSync } from "node:fs";
import { resolve } from "node:path";
import { ApprovalGate, DevApprovalGate } from "./approval";
import { CommandNotStartedError, execCommand } from "./exec";
import { ExecutionStore } from "./store";
import { requireNativeAccess } from "./native-access";
import { parseCR, type Operation } from "../shared/cr";
import type { RunnerReply } from "../shared/executor";

const { positionals: [command], values: args } = parseArgs({
  allowPositionals: true,
  options: {
    cr: { type: "string", default: "dev" },
    "cr-file": { type: "string" },
    "insecure-cr-file": { type: "string" },
    "state-dir": { type: "string" },
    native: { type: "boolean", default: false },
    "kube-cluster": { type: "string" },
    proxy: { type: "string" },
    allow: { type: "string", default: "kubectl" },
    "approval-role": { type: "string" },
    "audit-log": { type: "string" },
    invocation: { type: "string" },
    expect: { type: "string" },
  },
});

function audit(msg: string, fields: Record<string, unknown> = {}) {
  const line = JSON.stringify({ ts: new Date().toISOString(), msg, cr: args.cr, invocation: args.invocation, ...fields }) + "\n";
  if (args["audit-log"]) appendFileSync(args["audit-log"], line, { mode: 0o600 });
  process.stderr.write(line);
}

try {
  const reply = await invoke();
  console.log(JSON.stringify(reply));
  if (reply.isError) process.exitCode = 1;
} catch (error) {
  const output = `DENIED: ${(error as Error).message}`;
  audit("denied", { reason: output });
  console.log(JSON.stringify({ output, isError: true, denied: true }));
  process.exitCode = 1;
}

async function invoke(): Promise<RunnerReply> {
  const devFile = args["insecure-cr-file"];
  const crFile = devFile ?? args["cr-file"];
  if (!crFile || !args["state-dir"] || !["init", "status", "exec", "verify", "rollback"].includes(command)) {
    throw new Error("usage: runner init|status|exec|verify|rollback --cr-file PLAN --state-dir DIR --native --cr REQUEST --proxy PROXY --kube-cluster CLUSTER (local only: --insecure-cr-file PLAN)");
  }
  if (devFile && (args.native || process.env.TELEPORT_LOGIN_AGENT_DIR)) throw new Error("insecure local plans cannot be used inside a native beam");
  const cr = parseCR(readFileSync(crFile, "utf8"));
  if (!devFile) {
    if (!args.native || !cr.executor || !args.proxy || !args["kube-cluster"] || !args["approval-role"] || args.cr === "dev") throw new Error("native executor configuration is incomplete");
    requireNativeAccess(cr.executor);
  }
  const allowed = args.allow!.split(",").map((s) => s.trim()).filter(Boolean);
  const gate = devFile ? new DevApprovalGate(devFile, allowed) : new ApprovalGate({
    requestId: args.cr!, crFile, proxy: args.proxy!, approvalRole: args["approval-role"]!, allowedExecutables: allowed,
  });
  const store = new ExecutionStore(resolve(args["state-dir"]), { cr, request: args.cr, proxy: args.proxy, kubeCluster: args["kube-cluster"], allowed, role: args["approval-role"] });
  // Status reads an atomic snapshot while a different invocation holds the lock.
  const unlock = command === "status" ? () => {} : store.lock();
  try {
    if (command === "init") {
      store.initialize(cr);
      audit("execution state initialized", { executor: cr.executor?.username });
      return { output: "execution state initialized; use status to check live approval", isError: false };
    }
    const { state, data } = store.load(cr); // Missing/corrupt state is never reset implicitly.
    const approval = await gate.status();
    function status() {
      return state.status({
        phase: data.inflight && !processAlive(data.inflight.pid) ? "UNCERTAIN" : state.phase,
        approved: approval.approved, approvalNote: approval.reason,
        request: args.cr, executor: cr.executor?.username ?? null,
        available: approval.approved && !data.inflight && !(command === "status" && store.isLocked()) ? state.availableOperations() : [],
        inflight: data.inflight, updated_at: new Date().toISOString(),
      });
    }
    if (command === "status") return { output: "", isError: false, status: status() };
    const op: Operation = command === "exec" ? "execute" : command as Operation;
    const invocation = args.invocation;
    if (!invocation || !/^[0-9a-f-]{36}$/.test(invocation)) throw new Error("operations require a unique --invocation UUID");
    const previous = data.results[invocation];
    if (previous) {
      if (previous.op !== op || previous.expect !== args.expect) throw new Error("invocation ID already used for a different operation");
      return { ...previous.reply, status: status() };
    }
    if (data.inflight) throw new Error("previous operation was interrupted; outcome uncertain, inspect Kubernetes and audit records and file a new request; never replay it");
    await gate.require();
    const commands = state.plan(op);
    if (!commands.length) throw new Error(`${op} is not valid in phase ${state.phase}`);
    if (args.expect && commands[0].step.name !== args.expect) throw new Error(`${op} would act on step "${commands[0].step.name}", not "${args.expect}"`);
    // SSH owns caller authentication. Do not manufacture an identity from a caller argument.
    const caller = devFile ? "dev" : "native SSH owner (see Teleport session audit)";
    const output: string[] = [];
    let isError = false;
    for (const [index, cmd] of commands.entries()) {
      try { await gate.require(); }
      catch (error) {
        if (index > 0) state.failOperation(op);
        audit("approval check failed", { op, step: cmd.step.name, kind: cmd.kind, error: (error as Error).message, phase: state.phase });
        output.push(`Approval check failed before ${cmd.step.name}.${cmd.kind}: ${(error as Error).message}`);
        isError = true;
        break;
      }
      data.inflight = { pid: process.pid, invocation, op, step: cmd.step.name, kind: cmd.kind, since: new Date().toISOString(), caller };
      store.save(state, data); // Durable intent before launching a command.
      let result;
      try {
        result = await execCommand(cmd.command, {
          allowedExecutables: allowed, native: args.native, proxy: args.proxy,
          kubeCluster: args["kube-cluster"],
        }, cmd.stdin);
      } catch (error) {
        if (!(error instanceof CommandNotStartedError)) throw error; // Preserve intent for unknown outcomes.
        state.record(op, cmd, caller, -1);
        store.save(state, data);
        audit("command not started", { op, step: cmd.step.name, kind: cmd.kind, caller, command: cmd.command, error: error.message, phase: state.phase });
        output.push(`${cmd.step.name}.${cmd.kind}: not started: ${error.message}`);
        isError = true;
        break;
      }
      const proceed = state.record(op, cmd, caller, result.code);
      // Persist the known result, retaining the operation reservation until its
      // reply and invocation ID commit together (including handled failures).
      store.save(state, data);
      audit("command executed", { op, step: cmd.step.name, kind: cmd.kind, caller, argv: result.argv, code: result.code, ms: result.durationMs, phase: state.phase });
      output.push(`${cmd.step.name}.${cmd.kind}: ${result.code === 0 ? "ok" : `FAILED (exit ${result.code})`}`, `$ ${result.argv.join(" ")}`, result.stdout.trimEnd(), result.stderr.trimEnd());
      if (!proceed) { isError = true; break; }
    }
    data.inflight = null;
    output.push(`phase: ${state.phase} · available: ${state.availableOperations().join(", ") || "none"}`);
    const reply = { output: output.filter(Boolean).join("\n"), isError };
    data.results[invocation] = { op, expect: args.expect, reply };
    store.save(state, data);
    return { ...reply, status: status() };
  } finally { unlock(); }
}

function processAlive(pid: number): boolean {
  try { process.kill(pid, 0); return true; } catch { return false; }
}
