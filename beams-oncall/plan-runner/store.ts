import { closeSync, existsSync, fsyncSync, mkdirSync, openSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { createHash, randomUUID } from "node:crypto";
import { z } from "zod";
import { CRState } from "./state";
import type { CR } from "../shared/cr";

const Snapshot = z.object({
  version: z.literal(1),
  binding: z.string(),
  phase: z.enum(["IN_PROGRESS", "COMPLETE", "FAILED", "ROLLING_BACK", "ROLLED_BACK", "ROLLBACK_FAILED", "ROLLBACK_PARTIAL", "ABORTED", "UNCERTAIN"]),
  steps: z.array(z.object({
    name: z.string(),
    ran: z.boolean(),
    runOk: z.boolean().optional(),
    verified: z.boolean().optional(),
    rolledBack: z.boolean().optional(),
  })),
  log: z.array(z.object({
    at: z.string(), op: z.string(), step: z.string(), kind: z.string(), caller: z.string(), code: z.number(),
  })),
  inflight: z.object({
    pid: z.number().int(),
    invocation: z.string(),
    op: z.enum(["execute", "verify", "rollback"]),
    step: z.string(), kind: z.string(), since: z.string(), caller: z.string(),
  }).nullable(),
  results: z.record(z.string(), z.object({
    op: z.string(),
    expect: z.string().optional(),
    reply: z.object({ output: z.string(), isError: z.boolean(), denied: z.boolean().optional() }),
  })),
});
type Data = z.infer<typeof Snapshot>;

/** A lock is never stolen: a dead process may have left a live Kubernetes write. */
export class ExecutionStore {
  readonly binding: string;
  constructor(readonly dir: string, binding: unknown) {
    this.binding = createHash("sha256").update(JSON.stringify(binding)).digest("hex");
  }

  lock(): () => void {
    mkdirSync(this.dir, { recursive: true, mode: 0o700 });
    const lock = join(this.dir, "lock");
    try {
      mkdirSync(lock, { mode: 0o700 });
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "EEXIST") throw error;
      throw new Error("another operation is running or was interrupted; inspect status and the SSH audit before filing a new request");
    }
    return () => rmSync(lock, { recursive: true });
  }

  isLocked(): boolean { return existsSync(join(this.dir, "lock")); }

  initialize(cr: CR): void {
    if (existsSync(join(this.dir, "state.json"))) {
      this.load(cr);
      return;
    }
    // Survives a lost state file: rerunning bootstrap must not reset a used plan.
    let marker: number;
    try {
      marker = openSync(join(this.dir, "initialized"), "wx", 0o600);
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "EEXIST") throw error;
      throw new Error("execution journal is missing after initialization; inspect the workload and file a new request");
    }
    try { fsyncSync(marker); } finally { closeSync(marker); }
    const state = new CRState(cr);
    this.save(state, { version: 1, binding: this.binding, phase: state.phase, steps: state.steps, log: [], inflight: null, results: {} });
  }

  load(cr: CR): { state: CRState; data: Data } {
    const data = Snapshot.parse(JSON.parse(readFileSync(join(this.dir, "state.json"), "utf8")));
    if (data.binding !== this.binding) throw new Error("execution state belongs to another plan or deployment");
    if (data.steps.length !== cr.steps.length || data.steps.some((s, i) => s.name !== cr.steps[i].name)) {
      throw new Error("execution state does not match plan steps");
    }
    const state = new CRState(cr);
    state.phase = data.phase;
    state.steps.splice(0, state.steps.length, ...data.steps);
    state.log.push(...data.log);
    return { state, data };
  }

  save(state: CRState, data: Data): void {
    const file = join(this.dir, `state-${randomUUID()}.tmp`);
    const fd = openSync(file, "wx", 0o600);
    try {
      writeFileSync(fd, JSON.stringify({ ...data, phase: state.phase, steps: state.steps, log: state.log }));
      fsyncSync(fd);
    } finally { closeSync(fd); }
    renameSync(file, join(this.dir, "state.json"));
    const directory = openSync(this.dir, "r");
    try { fsyncSync(directory); } finally { closeSync(directory); }
  }
}
