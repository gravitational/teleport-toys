import { toArgv } from "../shared/cr";
import { execCommand } from "../plan-runner/exec";
import { kubectlCommand, longFlag } from "../shared/kubectl";

const READS = new Set(["get", "describe", "logs", "top", "explain", "api-resources"]);
const VALUES = new Set([
  "namespace", "request-timeout", "selector", "field-selector", "output", "sort-by", "chunk-size",
  "container", "tail", "since", "since-time", "limit-bytes", "pod-running-timeout", "timeout", "revision", "api-version", "label-columns", "max-log-requests", "verbs",
]);
const BOOLEANS = new Set([
  "all-namespaces", "show-labels", "show-managed-fields", "ignore-not-found", "watch", "watch-only",
  "output-watch-events", "allow-missing-template-keys", "server-print", "no-headers", "all-containers",
  "previous", "timestamps", "prefix", "ignore-errors", "follow", "containers", "sum", "use-protocol-buffers",
  "recursive", "namespaced", "cached", "help", "show-kind",
]);
const SHORT: Record<string, string> = { n: "namespace", L: "label-columns", l: "selector", o: "output", c: "container", A: "all-namespaces", w: "watch", p: "previous", f: "follow", h: "help" };

/** Recognize the command itself, rather than a resource name that looks like a verb. */
export function readOnlyKubectl(input: string): string[] {
  const argv = toArgv(input);
  const verb = kubectlCommand(argv);
  if (!verb || (!READS.has(verb) && !["rollout status", "rollout history"].includes(verb))) {
    throw new Error("only get, describe, logs, top, explain, api-resources, rollout status/history are allowed");
  }
  // An allowlist also excludes file/URL inputs, template files, profiling output,
  // log files and future kubectl flags that could add local or network effects.
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (!arg.startsWith("-")) continue;
    if (arg === "--") throw new Error("-- is not allowed in investigation commands");
    const long = arg.startsWith("--");
    if (!long && arg[1] === "f" && verb !== "logs") throw new Error("file and URL inputs are not allowed in investigation");
    const name = long ? longFlag(arg) : SHORT[arg[1]];
    if (!name || (!VALUES.has(name) && !BOOLEANS.has(name))) throw new Error(`kubectl flag is not allowed in investigation: ${arg}`);
    const eq = arg.indexOf("=");
    let value = long ? (eq >= 0 ? arg.slice(eq + 1) : undefined) : arg.length > 2 ? (arg[2] === "=" ? arg.slice(3) : arg.slice(2)) : undefined;
    if (VALUES.has(name)) {
      value ??= argv[++i];
      if (!value || value.startsWith("-")) throw new Error(`missing kubectl flag value: ${arg}`);
      if (name === "output" && !/^(json|yaml|wide|name|jsonpath=.+|jsonpath-as-json=.+|go-template=.+|custom-columns=.+)$/.test(value)) {
        throw new Error("only inline kubectl output formats are allowed; file templates are forbidden");
      }
    } else if (value !== undefined && !/^(true|false)$/.test(value)) {
      throw new Error(`invalid kubectl boolean flag: ${arg}`);
    }
  }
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
