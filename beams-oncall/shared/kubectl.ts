// Keep command classification and native connection policy independent of shell parsing.
const CONNECTION_FLAGS = new Set([
  "kubeconfig", "server", "token", "client-key", "client-certificate", "certificate-authority",
  "insecure-skip-tls-verify", "proxy-url", "context", "cluster", "user", "as", "as-group", "as-uid", "tls-server-name",
  "as-user-extra", "kuberc",
]);
// -f and -p take values on some commands, but are booleans on logs. Require
// their values separately rather than mistaking -fs/-ps for attached values.
const SHORT_VALUES = new Set(["n", "o", "l", "c", "k", "v"]);

export function longFlag(arg: string): string {
  return arg.slice(2).split("=", 1)[0].replaceAll("_", "-");
}

/** Reject overrides even in kubectl's normalized long names and shorthand groups. */
export function validateKubeConnectionArgs(args: readonly string[]): void {
  let verb: string | undefined;
  try { verb = args[skipGlobals(args, 0)]; } catch { /* classification will reject unsupported globals */ }
  for (let i = 0; i < args.length; i++) {
    const arg = args[i];
    if (arg === "--") {
      const previous = args[i - 1] ?? "";
      // kubectl consumes -- as the value of a preceding value-taking flag.
      // Unknown flag arity makes this ambiguous, including for boolean flags.
      if (/^--[^=]+$/.test(previous) || /^-[^-]$/.test(previous)) {
        throw new Error(`ambiguous -- after ${previous}; use ${previous}=<value> before --`);
      }
      break;
    }
    if (arg.startsWith("--")) {
      if (CONNECTION_FLAGS.has(longFlag(arg))) throw new Error("Kubernetes credential and connection overrides are not allowed");
    } else if (/^-[^-]/.test(arg)) {
      if (arg[1] === "s") throw new Error("Kubernetes credential and connection overrides are not allowed");
      // Require boolean shorthand flags separately. A value-taking shorthand
      // consumes the remainder, e.g. -nworkload and -ojson.
      if (arg.length > 2 && !SHORT_VALUES.has(arg[1]) && !(arg[1] === "p" && verb === "patch") && arg[2] !== "=") {
        throw new Error("combined Kubernetes short flags are not allowed; use separate flags (credential and connection overrides are not allowed)");
      }
    }
  }
}

const GLOBAL_VALUES = new Set(["namespace", "request-timeout", "cache-dir", "v", "vmodule"]);
const GLOBAL_BOOLEANS = new Set(["warnings-as-errors", "match-server-version", "disable-compression", "help"]);

/** Consume only known global flags before a verb; never guess an unknown flag's arity. */
function skipGlobals(args: readonly string[], start: number): number {
  let i = start;
  while (args[i]?.startsWith("-")) {
    const arg = args[i];
    if (arg === "--") throw new Error("kubectl subcommand is required before --");
    const name = arg.startsWith("--") ? longFlag(arg) : arg[1] === "n" ? "namespace" : arg[1] === "v" ? "v" : arg === "-h" ? "help" : "";
    const attached = arg.includes("=") || (!arg.startsWith("--") && arg.length > 2);
    if (GLOBAL_VALUES.has(name)) {
      if (!attached) {
        if (!args[i + 1] || args[i + 1].startsWith("-")) throw new Error(`missing kubectl flag value: ${arg}`);
        i++;
      }
    } else if (!GLOBAL_BOOLEANS.has(name)) {
      throw new Error(`unsupported flag before kubectl subcommand: ${arg}; put the subcommand first`);
    }
    i++;
  }
  return i;
}

export function kubectlCommand(args: readonly string[]): string | undefined {
  validateKubeConnectionArgs(args);
  const i = skipGlobals(args, 0);
  const verb = args[i];
  if (!verb) return undefined;
  return verb === "rollout" ? `rollout ${args[skipGlobals(args, i + 1)] ?? ""}`.trim() : verb;
}
