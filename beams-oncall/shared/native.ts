import { existsSync } from "node:fs";

/** Keep Beams' signer available; never let an old exported identity replace it. */
export function nativeEnv(): NodeJS.ProcessEnv {
  const env = { ...process.env };
  if (env.TELEPORT_LOGIN_AGENT_DIR) {
    delete env.TELEPORT_IDENTITY_FILE;
    delete env.TELEPORT_KEY_AGENT_DIR;
  }
  return env;
}

/** tsh owns the short-lived kubeconfig and proxy for the lifetime of the command. */
export function kubeCommand(cluster: string, command: string, args: string[], proxy?: string): string[] {
  return ["tsh", ...(proxy ? ["--proxy", proxy] : []), "proxy", "kube", cluster,
    `--exec-cmd=${command}`, ...args.map((arg) => `--exec-arg=${arg}`)];
}

/** Human profiles must not accidentally authenticate through a workload signer. */
export function isolatedEnv(): NodeJS.ProcessEnv {
  const env = { ...process.env };
  for (const key of ["TELEPORT_PROXY", "TELEPORT_CLUSTER", "TELEPORT_IDENTITY_FILE", "TELEPORT_KEY_AGENT_DIR", "TELEPORT_LOGIN_AGENT_DIR", "TELEPORT_LOGIN"]) delete env[key];
  return env;
}

/** Request lookups and reviews. In a beam the signer is the only identity, so keep it there. */
export function requestEnv(beamOwners = "/etc/teleport-beam/owners"): NodeJS.ProcessEnv {
  return existsSync(beamOwners) ? nativeEnv() : isolatedEnv();
}
