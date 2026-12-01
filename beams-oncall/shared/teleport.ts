// Shell-free wrappers around tsh/tctl, with command logging and timeouts.

import { spawn } from "node:child_process";
import { terminalText } from "./text";

export interface RunResult {
  code: number;
  stdout: string;
  stderr: string;
}

export interface RunOpts {
  env?: NodeJS.ProcessEnv;
  cwd?: string;
  timeoutMs?: number;
  /** Print the command to stderr before running. Default true. */
  echo?: boolean;
  /** Redact these substrings in the echoed command line. */
  redact?: string[];
}

/** Fields used from `tsh status --format=json`, for human and native workload profiles. */
export interface TshStatus {
  active?: {
    profile_url?: string;
    proxy_url?: string;
    username?: string;
    roles?: string[];
    active_requests?: string[];
  };
  username?: string;
}

let echoSink = (line: string) => { process.stderr.write(line + "\n"); };

/** Route subprocess narration into the TUI without writing over its frame. */
export function setEchoSink(sink: (line: string) => void): () => void {
  const previous = echoSink;
  echoSink = sink;
  return () => { echoSink = previous; };
}

export function echo(line: string): void { echoSink(terminalText(line)); }

export function run(argv: string[], opts: RunOpts = {}): Promise<RunResult> {
  const { env = process.env, cwd, timeoutMs = 120_000, echo: shouldEcho = true, redact = [] } = opts;
  if (shouldEcho) {
    let line = argv.map(quoteShellArg).join(" ");
    for (const r of redact) if (r) line = line.split(r).join("<redacted>");
    echo(`$ ${line}`);
  }
  return new Promise((resolve, reject) => {
    const child = spawn(argv[0], argv.slice(1), { env, cwd, stdio: ["ignore", "pipe", "pipe"] });
    let stdout = "";
    let stderr = "";
    child.stdout.on("data", (d) => (stdout += d));
    child.stderr.on("data", (d) => (stderr += d));
    const t = setTimeout(() => child.kill("SIGKILL"), timeoutMs);
    child.on("error", (e) => {
      clearTimeout(t);
      reject(e);
    });
    child.on("close", (code) => {
      clearTimeout(t);
      resolve({ code: code ?? -1, stdout, stderr });
    });
  });
}

export async function runOk(argv: string[], opts: RunOpts = {}): Promise<string> {
  const r = await run(argv, opts);
  if (r.code !== 0) {
    throw new Error(`${argv[0]} ${argv[1] ?? ""} failed (exit ${r.code}):\n${r.stderr || r.stdout}`);
  }
  return r.stdout;
}

export async function runJson<T = unknown>(argv: string[], opts: RunOpts = {}): Promise<T> {
  const out = await runOk(argv, opts);
  return JSON.parse(out) as T;
}

/** Preserve a literal argument when SSH sends command text to a POSIX shell. */
export function quoteShellArg(s: string): string {
  return /^[A-Za-z0-9_@%+=:,./-]+$/.test(s) ? s : `'${s.replace(/'/g, `'\\''`)}'`;
}

// ---- Access Requests -------------------------------------------------------

export type RequestState = "PENDING" | "APPROVED" | "DENIED" | "PROMOTED" | string;

export interface AccessRequest {
  id: string;
  user: string;
  roles: string[];
  state: RequestState;
  reason: string;
  created: string;
  expires: string;
  /** when the granted access expires (if approved) */
  accessExpiry?: string;
}

/** Normalize `tsh request ls --format json` output, which is the raw resource. */
export function normalizeRequests(raw: unknown): AccessRequest[] {
  const items = Array.isArray(raw) ? raw : [];
  return items.map((r: any) => {
    const spec = r.spec ?? {};
    const meta = r.metadata ?? {};
    return {
      id: meta.name ?? r.id ?? "",
      user: spec.user ?? "",
      roles: spec.roles ?? [],
      state: stateName(spec.state),
      reason: spec.request_reason ?? spec.reason ?? "",
      created: spec.created ?? "",
      expires: meta.expires ?? "",
      accessExpiry: spec.access_expiry ?? spec.expires,
    };
  });
}

function stateName(s: unknown): RequestState {
  // tsh emits either the enum name or the numeric value depending on version.
  if (typeof s === "string") return s.toUpperCase();
  const map: Record<number, RequestState> = { 1: "PENDING", 2: "APPROVED", 3: "DENIED", 4: "PROMOTED" };
  return typeof s === "number" ? map[s] ?? String(s) : "UNKNOWN";
}

export interface TshOpts {
  /** identity file for `tsh -i` (bot identity inside the beam). */
  identity?: string;
  proxy?: string;
  env?: NodeJS.ProcessEnv;
  /** Native workloads only need their own requests, including after elevation. */
  myRequests?: boolean;
}

function tshBase(o: TshOpts): string[] {
  const argv = ["tsh"];
  if (o.identity) argv.push("-i", o.identity);
  if (o.proxy) argv.push("--proxy", o.proxy);
  return argv;
}

export async function listRequests(o: TshOpts = {}): Promise<AccessRequest[]> {
  const raw = await runJson([...tshBase(o), "request", "ls", "--format", "json", ...(o.myRequests ? ["--my-requests"] : [])], { env: o.env, echo: false });
  return normalizeRequests(raw);
}

export async function getRequest(id: string, o: TshOpts = {}): Promise<AccessRequest | undefined> {
  const all = await listRequests(o);
  return all.find((r) => r.id === id);
}
