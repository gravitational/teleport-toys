// Change request schema and parsing. Shared by the oncall CLI (submit) and
// plan-runner (load from the approved Access Request).
//
// The CR is plain YAML carried in the Access Request `reason` field, which
// Teleport caps at 4096 bytes. Each step has a `run` command and optional
// `rollback` and `verify` commands. Commands are parsed into argv with
// shell-quote and executed without a shell; argv[0] must be on the executor's
// allowlist.

import { parse as parseYaml, stringify as stringifyYaml } from "yaml";
import { parse as shellParse } from "shell-quote";
import { z } from "zod";
import { kubectlCommand, validateKubeConnectionArgs } from "./kubectl";
import { requireVisibleText, singleLine } from "./text";

export const REASON_MAX_BYTES = 4096;
/** Room a draft leaves for the executor block submit adds. From a thread beam, with three owners, it took 409 bytes.
 * shortcut: assumes owner names under about 200 bytes and at most four owners; measure again if Beams nests deeper. */
export const EXECUTOR_BLOCK_BYTES = 640;
/** Slack's access request message shows the first 400 bytes of the reason and counts a backtick twice. */
const SLACK_REASON_BYTES = 400;

/**
 * The executor's operations. Each acts on exactly one step, chosen by the runner:
 * `execute` runs the next pending step (and its verify), `verify` re-runs
 * the last completed step's verify, `rollback` undoes the last completed step.
 */
export type Operation = "execute" | "verify" | "rollback";

/** Command names exposed by the runner. */
export function runnerCommand(op: Operation | "status"): string {
  return op === "status" ? op : { execute: "exec", verify: "verify", rollback: "rollback" }[op];
}

const command = z.string().min(1).max(1024);

export const StepSchema = z.object({
  name: z
    .string()
    .regex(/^[a-z0-9][a-z0-9-]{0,40}$/, "step name: lowercase, digits, dashes"),
  run: command,
  /** Optional content piped to `run` on stdin (e.g. a resource manifest for `-f /dev/stdin`). */
  stdin: z.string().max(2000).optional(),
  rollback: command.optional(),
  verify: command.optional(),
});

/** Identity of the executor that will run the CR. Filled in at submit time, after the executor is registered. */
export const ExecutorRefSchema = z.object({
  username: z.string().min(1),
  beam: z.string().min(1),
  uuid: z.string().uuid(),
  owner: z.string().min(1),
  /** Exact native investigator allowed to drive this executor alongside the owner. */
  caller: z.string().min(1).optional(),
  parent: z.string().min(1).optional(),
  /** The executor's SSH owners as Beams listed them at creation, sorted. Beams lists everyone up the delegation chain. */
  owners: z.array(z.string().min(1)).min(1).optional(),
});

/** The alert occurrence that prompted this change, attached by the investigator. */
export const AlertRefSchema = z.object({
  name: z.string(),
  /** Alertmanager fingerprint (stable hash of the label set; identical across re-fires) */
  fingerprint: z.string().optional(),
  namespace: z.string().optional(),
  /** startsAt of the occurrence this change answers (fingerprint + since identifies one firing) */
  since: z.string().optional(),
});

export const CRSchema = z.object({
  kind: z.literal("change-request"),
  summary: z.string().min(1).max(400),
  /** Related Teleport audit evidence is advisory; it does not prove causation. */
  audit_evidence: z.string().max(2000).optional(),
  alert: AlertRefSchema.optional(),
  risk: z.enum(["low", "medium", "high"]).default("low"),
  steps: z.array(StepSchema).min(1).max(12),
  /** Present in the Access Request reason: the reviewer approves this executor, not an abstract plan. */
  executor: ExecutorRefSchema.optional(),
});

export type Step = z.infer<typeof StepSchema>;
export type CR = z.infer<typeof CRSchema>;
export type ExecutorRef = z.infer<typeof ExecutorRefSchema>;

export function parseCR(text: string): CR {
  const doc = parseYaml(text);
  const cr = CRSchema.parse(doc);
  requireVisibleText(cr);
  const names = new Set<string>();
  for (const s of cr.steps) {
    if (names.has(s.name)) throw new Error(`duplicate step name: ${s.name}`);
    names.add(s.name);
  }
  return cr;
}

/** Comment lines that fit in Slack's part of the reason: each step's run command in order, then the summary. */
export function reasonPreview(cr: CR): string {
  const comment = (line: string) => `# ${singleLine(line)}\n`;
  const fits = (text: string) => Buffer.byteLength(text) + text.split("`").length - 1 <= SLACK_REASON_BYTES;
  const n = cr.steps.length;
  const hidden = (count: number) => comment(`${count} of ${n} steps not shown: read the full request`);
  let preview = "";
  for (const [i, step] of cr.steps.entries()) {
    const next = preview + comment(`step ${i + 1}/${n}: ${step.run}`);
    // Keep room to say how many steps are hidden, so a short preview never looks complete.
    if (!fits(next + (i + 1 < n ? hidden(n - i - 1) : ""))) return preview + hidden(n - i);
    preview = next;
  }
  // The summary is free text from the model, so it comes after the commands and is labeled.
  const withSummary = preview + comment(`summary: ${cr.summary}`);
  return fits(withSummary) ? withSummary : preview;
}

/** The plan as Access Request reason text. The executor runs only a request whose reason is exactly this text. */
export function serializeCR(cr: CR): string {
  requireVisibleText(cr);
  // Schema key order, so the executor rebuilds exactly this text from the plan it parses.
  const canonical = CRSchema.parse(cr);
  const text = reasonPreview(canonical) + stringifyYaml(canonical, { lineWidth: 0 });
  const bytes = Buffer.byteLength(text, "utf8");
  if (bytes > REASON_MAX_BYTES) {
    throw new Error(
      `change request is ${bytes} bytes; Access Request reason max is ${REASON_MAX_BYTES}. Tighten the steps.`,
    );
  }
  return text;
}

/** Parse a command string into argv. Rejects shell operators, globs, env expansion. */
export function toArgv(cmd: string): string[] {
  const parts = shellParse(cmd, (name) => { throw new Error(`variable expansion is not allowed: $${name}`); });
  const argv: string[] = [];
  for (const p of parts) {
    if (typeof p !== "string") {
      throw new Error(`command contains a shell operator or glob, not allowed: ${JSON.stringify(p)}`);
    }
    argv.push(p);
  }
  if (argv.length === 0) throw new Error("empty command");
  return argv;
}

/** Validate every command in the CR against the executor's allowlist of executables. */
export function validateCommands(cr: CR, allowedExecutables: readonly string[]): void {
  for (const s of cr.steps) {
    for (const [kind, cmd] of Object.entries({ run: s.run, rollback: s.rollback, verify: s.verify })) {
      if (!cmd) continue;
      const argv = toArgv(cmd);
      if (argv[0] === "kubectl") validateKubeConnectionArgs(argv.slice(1));
      if (!allowedExecutables.includes(argv[0])) {
        throw new Error(
          `step ${s.name}.${kind}: executable ${JSON.stringify(argv[0])} not allowed (allowed: ${allowedExecutables.join(", ")})`,
        );
      }
    }
  }
}

// ---- change semantics -----------------------------------------------------------
//
// A change request must result in a change: at least one step mutates. Steps may read when a later
// step depends on the result; `rollback` is always mutating and `verify` always read-only.

const MUTATING = new Set(["set", "scale", "patch", "delete", "create", "apply", "replace", "label", "annotate", "cordon", "uncordon", "drain", "taint", "expose", "autoscale"]);
const MUTATING_ROLLOUT = new Set(["undo", "restart", "pause", "resume"]);
const READ_ONLY = new Set(["get", "describe", "logs", "top", "wait", "diff", "explain", "events"]);
const READ_ONLY_ROLLOUT = new Set(["status", "history"]);
// A verify must be able to fail: only commands whose exit code asserts a condition qualify.
// `get`/`describe`/`logs` exit 0 whatever they show, so they are reads, not verifies.
const ASSERTING = new Set(["wait", "diff"]);
const ASSERTING_ROLLOUT = new Set(["status"]);

/** The kubectl verb of a command, with rollout's subcommand folded in ("rollout undo"). */
export function kubectlVerb(cmd: string): string | undefined {
  const argv = toArgv(cmd);
  if (argv[0] !== "kubectl") return undefined;
  return kubectlCommand(argv.slice(1));
}

export function isMutating(cmd: string): boolean {
  const v = kubectlVerb(cmd);
  if (!v) return false;
  if (v.startsWith("rollout ")) return MUTATING_ROLLOUT.has(v.slice(8));
  return MUTATING.has(v);
}

/** Does this read-only command assert a condition via its exit code (so it can serve as a verify)? */
export function isAsserting(cmd: string): boolean {
  const v = kubectlVerb(cmd);
  if (!v) return false;
  if (v.startsWith("rollout ")) return ASSERTING_ROLLOUT.has(v.slice(8));
  return ASSERTING.has(v);
}

export function isReadOnly(cmd: string): boolean {
  const v = kubectlVerb(cmd);
  if (!v) return false;
  if (v.startsWith("rollout ")) return READ_ONLY_ROLLOUT.has(v.slice(8));
  return READ_ONLY.has(v);
}

/**
 * A change request must result in a change: at least one step's `run` changes state. Individual
 * steps may read (a pre-check, or information a later step depends on); such a step has no rollback.
 * `verify` is always read-only. Throws with a message the agent can act on.
 */
export function validateChangeSemantics(cr: CR): void {
  const known = (c: string) => kubectlVerb(c) ?? "unknown verb";
  if (!cr.steps.some((s) => isMutating(s.run))) {
    throw new Error(
      `no step changes the system (${cr.steps.map((s) => `${s.name}: ${known(s.run)}`).join("; ")}). A change request must result in a change: at least one step's run must be one of ${[...MUTATING].join(", ")}, rollout undo/restart/pause/resume. If nothing needs changing, conclude no change instead.`,
    );
  }
  for (const s of cr.steps) {
    if (!isMutating(s.run) && !isReadOnly(s.run)) {
      throw new Error(`step ${s.name}.run: ${known(s.run)} is neither a known change nor a known read-only operation.`);
    }
    if (s.rollback && !isMutating(s.run)) {
      throw new Error(`step ${s.name} only reads (${known(s.run)}), so it has nothing to roll back; omit its rollback.`);
    }
    if (s.rollback && !isMutating(s.rollback)) {
      throw new Error(`step ${s.name}.rollback is not a change (${known(s.rollback)}); it must return the system to the state before run.`);
    }
    if (s.verify && !isReadOnly(s.verify)) {
      throw new Error(`step ${s.name}.verify must be read-only (${[...READ_ONLY].join(", ")}, rollout status/history), got ${known(s.verify)}.`);
    }
    // A verify that cannot fail (get/describe/logs) or a missing verify is allowed: sometimes nothing
    // meaningful can be asserted. It is reported as a no-op verify (see verifyNotes) rather than rejected.
  }
}

/** Steps whose verify cannot fail (or is missing) on a state-changing step: shown to the operator and reviewer, not rejected. */
export function verifyNotes(cr: CR): string[] {
  const notes: string[] = [];
  for (const st of cr.steps) {
    if (!isMutating(st.run)) continue;
    if (!st.verify) notes.push(`${st.name}: no verify`);
    else if (!isAsserting(st.verify)) notes.push(`${st.name}: verify is a no-op (${kubectlVerb(st.verify) ?? "?"} always exits 0)`);
  }
  return notes;
}
