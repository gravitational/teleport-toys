import { toArgv } from "../shared/cr";
import { execCommand } from "../plan-runner/exec";

const READS = new Set(["get", "describe", "logs", "top", "explain", "api-resources"]);

/** Recognize the command itself, rather than a resource name that looks like a verb. */
export function readOnlyKubectl(input: string): string[] {
  const argv = toArgv(input);
  let i = 0;
  while (argv[i]?.startsWith("-")) {
    if (["-n", "--namespace", "--request-timeout"].includes(argv[i])) {
      if (!argv[i + 1] || argv[i + 1].startsWith("-")) throw new Error("missing kubectl flag value");
      i += 2;
    } else if (/^(--namespace|--request-timeout)=.+$/.test(argv[i]) || /^-n.+/.test(argv[i])) {
      i++;
    } else {
      throw new Error("put the read-only kubectl subcommand first, or after --namespace");
    }
  }
  const verb = argv[i];
  if (!READS.has(verb) && !(verb === "rollout" && ["status", "history"].includes(argv[i + 1]))) {
    throw new Error("only get, describe, logs, top, explain, api-resources, rollout status/history are allowed");
  }
  if (argv.some((arg) => /^--raw(=|$)/.test(arg))) throw new Error("--raw is not allowed");
  return argv;
}

export async function investigateKubernetes(input: string, cluster: string, proxy: string) {
  readOnlyKubectl(input);
  // The shared runner rejects credential overrides, preserves native identity,
  // and cancels kubectl and its proxy together on timeout.
  return execCommand(`kubectl ${input}`, {
    native: true,
    kubeCluster: cluster,
    proxy,
    allowedExecutables: ["kubectl"],
    timeoutMs: 60_000,
  });
}
