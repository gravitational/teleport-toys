// Commands run without a shell. Native Kubernetes access uses a per-command tsh proxy.

import { spawn } from "node:child_process";
import { toArgv } from "../shared/cr";
import { nativeEnv, isolatedEnv, kubeCommand } from "../shared/native";
import { validateKubeConnectionArgs } from "../shared/kubectl";

export interface ExecConfig {
  allowedExecutables: readonly string[];
  native?: boolean;
  kubeCluster?: string;
  proxy?: string;
  timeoutMs?: number;
  /** Directories containing beam tools, prepended to PATH. */
  pathPrepend?: string[];
}

export interface ExecResult {
  argv: string[];
  code: number;
  stdout: string;
  stderr: string;
  durationMs: number;
}

/** Validation and spawn failures establish that no child command started. */
export class CommandNotStartedError extends Error {}

export async function execCommand(command: string, config: ExecConfig, stdin?: string): Promise<ExecResult> {
  let boundArgv: string[];
  try {
    const argv = toArgv(command);
    if (!config.allowedExecutables.includes(argv[0])) throw new Error(`executable ${argv[0]} is not allowed`);
    boundArgv = bindCommand(argv, config);
  } catch (error) {
    throw new CommandNotStartedError((error as Error).message, { cause: error });
  }
  const env = config.native ? nativeEnv() : isolatedEnv();
  env.KUBECTL_KUBERC = "false"; // a kuberc file can inject the connection flags blocked above
  if (config.pathPrepend?.length) env.PATH = [...config.pathPrepend, env.PATH ?? ""].join(":");

  const started = Date.now();
  return new Promise((resolve, reject) => {
    let child;
    try {
      child = spawn(boundArgv[0], boundArgv.slice(1), {
        env,
        detached: process.platform !== "win32",
        stdio: [stdin === undefined ? "ignore" : "pipe", "pipe", "pipe"],
      });
    } catch (error) {
      reject(new CommandNotStartedError((error as Error).message, { cause: error }));
      return;
    }
    if (stdin !== undefined) {
      child.stdin!.on("error", () => {}); // Early exit may close stdin; the child exit remains the verdict.
      child.stdin!.end(stdin);
    }
    let stdout = "";
    let stderr = "";
    let spawned = false;
    child.once("spawn", () => { spawned = true; });
    child.stdout!.on("data", (d) => (stdout += d));
    child.stderr!.on("data", (d) => (stderr += d));
    const timeout = setTimeout(() => {
      // tsh owns both kubectl and a local proxy. Cancel the whole command group.
      try {
        if (process.platform !== "win32" && child.pid) process.kill(-child.pid, "SIGKILL");
        else child.kill("SIGKILL");
      } catch {
        // The process group may already have exited.
      }
    }, config.timeoutMs ?? 180_000);
    child.on("error", (error) => {
      clearTimeout(timeout);
      reject(spawned ? error : new CommandNotStartedError(error.message, { cause: error }));
    });
    child.on("close", (code) => {
      clearTimeout(timeout);
      resolve({
        argv: boundArgv,
        code: code ?? -1,
        stdout: tail(stdout),
        stderr: tail(stderr),
        durationMs: Date.now() - started,
      });
    });
  });
}

// Plans must use the selected Teleport cluster and the executor's own identity.
function bindCommand(argv: string[], config: ExecConfig): string[] {
  if (argv[0] !== "kubectl" || !config.native) return argv;
  if (!config.kubeCluster) throw new Error("native Kubernetes cluster is required");

  validateKubeConnectionArgs(argv.slice(1));
  return kubeCommand(config.kubeCluster, "kubectl", argv.slice(1), config.proxy);
}

function tail(s: string, max = 16_000): string {
  return s.length > max ? `…(${s.length - max} bytes trimmed)\n` + s.slice(-max) : s;
}
