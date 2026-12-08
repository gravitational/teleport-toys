// Bundled with the investigator so both entry points use the same submission flow.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { applySettings, ProfileSchema } from "../shared/profile";
const [file, parent, owner, requestedRole] = process.argv.slice(2);
if (!file || !parent || !owner) throw new Error("usage: submit-beam <cr.yaml> <parent beam> <human owner>");
// A fresh SSH invocation does not inherit the investigator agent's environment.
const self = JSON.parse(readFileSync(join(process.env.ONCALL_PROJECT_DIR ?? "/home/beams/investigate", "self.json"), "utf8"));
if (typeof self.alias !== "string" || !self.alias || ![self.alias, self.uuid].includes(parent) || self.owner !== owner) throw new Error("submission does not match the deployed investigator");
if (typeof self.kubeCluster !== "string" || !self.kubeCluster.trim()) throw new Error("deployed investigator has no Kubernetes cluster");
applySettings({ proxy: self.proxy, ...ProfileSchema.parse({
  kube_cluster: self.kubeCluster, beam_phase: self.phase,
  beam_roles: self.beamRoles?.split(",").map((role: string) => role.trim()),
  approval_role: requestedRole || self.approvalRole,
}) });
const { submit } = await import("./ops");
try {
  console.log(JSON.stringify(await submit(file, (line) => process.stderr.write(line + "\n"), self.alias, owner)));
} catch (error) {
  const failed = error as Error & { run?: unknown };
  // A filed request outlives this process, so hand its executor to the caller.
  if (failed.run) console.log(JSON.stringify(failed.run));
  console.error(failed.message);
  process.exit(1);
}
