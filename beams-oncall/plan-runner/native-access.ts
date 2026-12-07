import { readFileSync } from "node:fs";
import type { ExecutorRef } from "../shared/cr";

/** sshd authenticates certificate key IDs against this provisioned owner list. */
export function verifyNativeOwners(executor: ExecutorRef, owners: string): void {
  const actual = owners.trimEnd().split("\n").sort();
  const expected = [...new Set([executor.owner, ...(executor.caller ? [executor.caller] : [])])].sort();
  if (JSON.stringify(actual) !== JSON.stringify(expected)) {
    throw new Error(`native SSH owners [${actual.join(", ")}] do not match the reviewed binding [${expected.join(", ")}]`);
  }
}

export function requireNativeAccess(executor: ExecutorRef): void {
  verifyNativeOwners(executor, readFileSync("/etc/teleport-beam/owners", "utf8"));
  const config = readFileSync("/etc/teleport-beam/sshd_config", "utf8");
  if (!/^AuthorizedPrincipalsCommand \/usr\/local\/bin\/beams-authorized-principals %u %i$/m.test(config)) {
    throw new Error("this beam does not enforce native SSH ownership; create it with current Beams");
  }
}
