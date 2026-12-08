// Create a read-only investigation beam and collect a completed draft or conclusion.
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { randomUUID } from "node:crypto";
import { parseCR } from "../shared/cr";
import { fetchAlerts } from "../shared/alerts";
import { terminalText } from "../shared/text";
import { runInvestigationService } from "./investigation-service";
import {
  getProxy, REPO, beamExec, beamExecOk, beamInit, beamScpFrom, beamUsername,
  bundle, createBeam, currentUser, removeBeam, stateDir, step,
} from "./beamops";

export interface InvestigateOptions {
  alertFile: string;
  /** Remove the investigation beam after collecting its result. */
  cleanup?: boolean;
  kubeCluster?: string;
  onOutput?: (chunk: string) => void;
  /** Trusted lifecycle event; remote output must never supply a cleanup target. */
  onBeamCreated?: (beam: { id: string; uuid: string }) => void;
}

export async function investigate(o: InvestigateOptions) {
  const alert = JSON.parse(readFileSync(o.alertFile, "utf8"));
  const kubeCluster = o.kubeCluster ?? alert?.labels?.cluster ?? process.env.CR_KUBE_CLUSTER;
  if (typeof kubeCluster !== "string" || !kubeCluster.trim()) {
    throw new Error("Set kube_cluster or CR_KUBE_CLUSTER, or provide an alert with a cluster label");
  }
  if (!process.env.CR_MODEL) throw new Error("Choose an investigation model with npm run oncall -- setup or CR_MODEL");
  const runId = randomUUID();
  const owner = await currentUser();
  if (!owner) throw new Error("No active Teleport user");
  const emit = (text: string) => (o.onOutput ?? ((s: string) => process.stdout.write(s)))(terminalText(text));
  if (!process.env.ONCALL_PACKAGED) {
    step("bundle investigator and submission tools");
    await bundle("bundle:investigate");
    await bundle("bundle:submit");
    await bundle("bundle:plan-runner");
  }

  step("create investigation beam with delegated read access");
  const beam = await createBeam();
  const attach = `tsh --proxy ${getProxy()} beams ssh ${beam.uuid}`;
  let started = false;
  try {
    o.onBeamCreated?.({ id: beam.id, uuid: beam.uuid });
    const username = await beamUsername(beam.uuid);
    if (!username) throw new Error("investigator has no native Teleport identity");
    emit(`Investigation beam: ${beam.id} (${beam.uuid})\nFollow progress: tsh --proxy ${getProxy()} beams exec ${beam.uuid} -- beamctl logs investigator --follow\n`);
    // The submission helper stays on the beam so --parent preserves Beams' native
    // investigator-to-executor ownership chain after the one-shot agent exits.
    const selfFile = join(stateDir(), `self-${runId}.json`);
    writeFileSync(selfFile, JSON.stringify({
      alias: beam.id, uuid: beam.uuid, owner, username, kubeCluster, proxy: getProxy(),
      phase: process.env.CR_BEAM_PHASE, beamRoles: process.env.CR_BEAM_ROLES,
      approvalRole: process.env.CR_APPROVAL_ROLE, model: process.env.CR_MODEL,
    }), { mode: 0o600 });
    await beamInit(beam.uuid, [
      { local: join(REPO, "dist/investigate.mjs"), remote: "investigate/investigate.mjs" },
      { local: join(REPO, "investigator/bootstrap-investigate.sh"), remote: "investigate/bootstrap.sh" },
      { local: join(REPO, "investigator/run-investigate.sh"), remote: "investigate/run.sh" },
      { local: join(REPO, "runbooks"), remote: "investigate/runbooks" },
      { local: o.alertFile, remote: "investigate/alert.json" },
      { local: join(REPO, "dist/plan-runner.mjs"), remote: "investigate/dist/plan-runner.mjs" },
      { local: join(REPO, "plan-runner/bootstrap.sh"), remote: "investigate/plan-runner/bootstrap.sh" },
      { local: join(REPO, "plan-runner/invoke.sh"), remote: "investigate/plan-runner/invoke.sh" },
      { local: join(REPO, "dist/submit-beam.mjs"), remote: "investigate/submit-beam.mjs" },
      { local: join(REPO, "investigator/submit-cr.sh"), remote: "investigate/submit-cr.sh" },
      { local: selfFile, remote: "investigate/self.json" },
    ], `investigator-${runId}`);
    step("bootstrap native Kubernetes read access");
    try {
      emit(await beamExecOk(beam.uuid, ["bash", "/home/beams/investigate/bootstrap.sh", getProxy(), kubeCluster]));
    } catch (error) {
      if ((error as Error).message.includes("kubectl not found")) throw error;
      throw new Error(`Investigation could not prepare read access to Kubernetes cluster ${kubeCluster}.\n` +
        `The beam has only the roles in beam_roles (${process.env.CR_BEAM_ROLES}). One of them must allow reading this cluster, and you must hold it now: ` +
        "roles left over in a cached login are not delegated. Change beam_roles with npm run oncall -- setup.\n" +
        (error as Error).message, { cause: error });
    }
    step("run investigator as a managed Beams service");
    started = true;
    const result = await runInvestigationService(
      (argv) => beamExec(beam.uuid, argv, { echo: false, timeoutMs: 30_000 }), kubeCluster, emit,
    );
    if (result.outcome === "failed") throw new Error(result.error);
    const artifact = result.outcome === "drafted" ? "cr.yaml" : "conclusion.md";
    const path = join(stateDir(), `investigation-${runId}-${artifact}`);
    await beamScpFrom(beam.uuid, `/home/beams/investigate/${artifact}`, path);
    const content = readFileSync(path, "utf8");
    if (result.outcome === "drafted") parseCR(content);
    return { ...result, path, content, kubeCluster, beam: beam.id, uuid: beam.uuid, attach };
  } catch (error) {
    if (started && !o.cleanup) {
      // --json reports the retained beam so a script can remove it.
      throw Object.assign(new Error(`${(error as Error).message}\nInvestigation beam ${beam.id} retained for inspection: ${attach}`, { cause: error }), { investigator: beam.uuid });
    }
    throw error;
  } finally {
    // Before startup, a failed setup has no investigation state worth retaining.
    // --json reports a beam that removal left behind.
    if (o.cleanup || !started) await removeBeam(beam.uuid).catch((error) => { throw Object.assign(error, { investigator: beam.uuid }); });
  }
}

/** Save the firing alert with this fingerprint from the configured Alertmanager, for investigate. */
export async function firingAlertFile(fingerprint: string, cluster: string): Promise<string> {
  const service = process.env.CR_ALERTMANAGER_SERVICE;
  const alert = (await fetchAlerts({ proxy: getProxy(), cluster, service })).find((item) => item.fingerprint === fingerprint);
  if (!alert) throw new Error(`no firing alert with fingerprint ${fingerprint} in Alertmanager ${service} on ${cluster}`);
  const file = join(stateDir(), `alert-${randomUUID()}.json`);
  writeFileSync(file, JSON.stringify(alert), { mode: 0o600 });
  return file;
}
