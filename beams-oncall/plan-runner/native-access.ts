import { readFileSync } from "node:fs";
import type { ExecutorRef } from "../shared/cr";

/** The beam's owners file as a sorted list. */
export function ownerList(owners: string): string[] {
  return owners.trimEnd().split("\n").sort();
}

/** sshd authenticates certificate key IDs against this provisioned owner list. */
export function verifyNativeOwners(executor: ExecutorRef, owners: string): void {
  const actual = ownerList(owners);
  // Plans from before executor.owners name only the submitter and the investigator.
  const expected = executor.owners ? [...executor.owners].sort() : [...new Set([executor.owner, ...(executor.caller ? [executor.caller] : [])])].sort();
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
