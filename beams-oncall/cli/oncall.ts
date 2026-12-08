// Run from the operator's laptop using the current Teleport profile.

import { readFileSync } from "node:fs";
import { singleLine, terminalText } from "../shared/text";
import { parseCR, serializeCR } from "../shared/cr";
import { loadConfig, resolveSettings, CONFIG_PATH } from "./config";
import { interactiveSetup, missingSettings, type RequiredSetting } from "./setup";
import { applySettings, normalizeProxy, type Settings } from "../shared/profile";
import { parseArgs } from "node:util";
import { quote } from "shell-quote";
import { getProxy } from "../shared/settings";
import { firingAlertFile, investigate } from "./investigate";
import { approvalWarning, callOperation, executorStatus, loadState, requestStatus, runCR, submit, teardown, type CRRun, type Operation } from "./ops";

const { positionals, values } = parseArgs({
  allowPositionals: true,
  options: {
    cluster: { type: "string" },
    proxy: { type: "string" },
    "alerts-file": { type: "string" },
    expect: { type: "string" },
    cleanup: { type: "boolean", default: false },
    /** submit: the investigator beam that produced the CR (recorded in the executor request) */
    parent: { type: "string" },
    /** investigate: the firing alert with this Alertmanager fingerprint, instead of an alert file */
    fingerprint: { type: "string" },
    /** investigate, submit: end stdout with one JSON line for scripts */
    json: { type: "boolean", default: false },
    help: { type: "boolean", short: "h" },
  },
});
const [cmd, arg] = positionals;
const runOpts = { expect: values.expect };

try {
  if (values.help) {
    usage();
    process.exit(0);
  }
  if (cmd && !["setup", "investigate", "submit", "status", "run", "exec", "verify", "rollback", "teardown"].includes(cmd)) {
    usage();
    process.exit(2);
  }
  if (values.proxy && cmd !== "setup") throw new Error("--proxy works only with setup");
  if (values.json && cmd !== "investigate" && cmd !== "submit") throw new Error("--json works only with investigate and submit");
  if (values.fingerprint && (cmd !== "investigate" || arg)) throw new Error("--fingerprint works only with investigate, in place of an alert file");
  const saved = loadConfig();
  let settings: Settings;
  if (cmd === "setup") {
    // Selecting a new proxy starts a fresh profile; no old role defaults carry over.
    const selected = values.proxy ?? process.env.CR_PROXY ?? process.env.TELEPORT_PROXY ?? saved.proxy;
    const proxy = selected ? normalizeProxy(selected) : undefined;
    await interactiveSetup(proxy && proxy !== saved.proxy ? { proxy } : resolveSettings(saved, process.env, values.proxy), [], "full");
    process.exit(0);
  }
  settings = resolveSettings(saved);
  if (!cmd && (!process.stdin.isTTY || !process.stdout.isTTY)) {
    usage();
    process.exit(0);
  }
  if (!cmd && !saved.proxy) settings = await interactiveSetup(settings, [], "first");
  const required: RequiredSetting[] = [];
  if (cmd === "submit") {
    need(arg, "cr.yaml path");
    required.push("approval_role");
    // With --parent the investigator beam creates the executor from its own saved settings.
    if (!values.parent) required.push("beam_roles", "beam_phase", ...(values.cluster ? [] : ["kube_cluster" as const]));
  } else if (cmd === "investigate") {
    const alert = values.fingerprint ? undefined : JSON.parse(readFileSync(need(arg, "alert.json path"), "utf8"));
    required.push("model", "beam_roles", "beam_phase", ...(values.fingerprint ? ["alertmanager_service" as const] : []));
    if (!values.cluster && !alert?.labels?.cluster) required.push("kube_cluster");
  }
  const missing = missingSettings(settings, required);
  if (missing.length) {
    if (!process.stdin.isTTY || !process.stderr.isTTY) throw new Error(`Missing settings: ${missing.join(", ")}. Run npm run oncall -- setup or set the corresponding CR_* variables (${CONFIG_PATH}).`);
    settings = await interactiveSetup(settings, required);
  }
  applySettings(settings);
  switch (cmd) {
    case undefined: {
      const { startTui } = await import("./tui");
      await startTui({ settings, alertsFile: values["alerts-file"], kubeCluster: values.cluster });
      break;
    }
    case "investigate": {
      // A live alert is investigated on the cluster its Alertmanager runs in.
      const cluster = values.fingerprint ? values.cluster ?? process.env.CR_KUBE_CLUSTER! : values.cluster;
      const alertFile = values.fingerprint ? await firingAlertFile(values.fingerprint, cluster!) : need(arg, "alert.json path");
      const r = await investigate({ alertFile, cleanup: values.cleanup, kubeCluster: cluster });
      if (values.json) {
        const drafted = r.outcome === "drafted";
        printJson({ outcome: r.outcome, summary: r.summary, draft: drafted ? r.path : null, conclusion: drafted ? null : r.path, investigator: values.cleanup ? null : r.uuid, error: null });
        break;
      }
      print(`\n${r.summary}\nSaved ${r.outcome === "drafted" ? "draft" : "conclusion"}: ${r.path}\n${r.content}`);
      if (r.outcome === "drafted") {
        const next = ["npm", "run", "oncall", "--", "submit", r.path, ...(values.cleanup ? ["--cluster", r.kubeCluster] : ["--parent", r.beam])];
        print(`next: ${quote(next)}`);
      }
      if (!values.cleanup) print(`Beam retained: ${r.attach}\nRemove when finished: tsh --proxy ${getProxy()} beams rm ${r.uuid}`);
      break;
    }
    case "submit": {
      if (values.parent && values.cluster) throw new Error("--parent uses the investigator's recorded cluster; omit --cluster");
      const st = await submit(need(arg, "cr.yaml path"), undefined, values.parent, undefined, values.cluster);
      if (values.json) {
        printJson({ requestId: st.requestId, executor: st.beamUuid });
        break;
      }
      print(`review with your authorized Teleport identity:  ${quote(["tsh", "--proxy", getProxy(), "request", "review", "--approve", st.requestId])}`);
      print(`then:                    npm run oncall -- exec ${st.requestId}   (one step at a time), or npm run oncall -- run ${st.requestId}`);
      break;
    }
    case "status": {
      const id = need(arg, "request id");
      const req = await requestStatus(id);
      if (!req) throw new Error(`request ${id} not found`);
      let reason: string;
      try { reason = serializeCR(parseCR(req.reason)); }
      catch { reason = singleLine(req.reason); }
      print(`request ${singleLine(req.id)}\n  user:    ${singleLine(req.user)}\n  roles:   ${req.roles.map(singleLine).join(",")}\n  state:   ${singleLine(req.state)}\n  expires: ${singleLine(req.accessExpiry ?? req.expires)}\n--- change request ---\n${reason}`);
      print(singleLine(approvalWarning(req)));
      const st = loadState(id);
      // A live executor reports its own steps; after teardown or a failed setup only the saved record is left.
      // Without a record on this computer, Teleport may still know the executor.
      let live;
      if (!st || (st.beam && !st.closedAt)) {
        try { live = await executorStatus(id); }
        catch (error) { if (st) print(`executor unavailable: ${singleLine((error as Error).message)}`); }
      }
      if (live) print(`--- executor ---\n${JSON.stringify(live, null, 2)}`);
      else if (st) print(`--- executor (saved record) ---\n${JSON.stringify(st, null, 2)}`);
      break;
    }
    case "run":
      await runCR(need(arg, "request id"), undefined, runOpts);
      break;
    case "exec":
    case "verify":
    case "rollback": {
      const op: Operation = cmd === "exec" ? "execute" : cmd;
      const r = await callOperation(need(arg, "request id"), op, undefined, runOpts);
      print(`phase: ${r.status.phase}; available: ${r.status.available.join(", ") || "none"}`);
      break;
    }
    case "teardown":
      await teardown(need(arg, "request id"));
      break;
    default:
      usage();
      process.exit(2);
  }
} catch (e) {
  const err = e as Error & { investigator?: string; run?: CRRun };
  if (values.json && cmd === "investigate") {
    printJson({ outcome: "failed", summary: null, draft: null, conclusion: null, investigator: err.investigator ?? null, error: err.message });
  }
  // A filed request outlives the failure: report its executor so a script can tear it down.
  if (values.json && cmd === "submit" && err.run) printJson({ requestId: err.run.requestId, executor: err.run.beamUuid, error: err.message });
  console.error(terminalText(`error: ${err.message}`));
  if (process.env.CR_DEBUG) console.error(terminalText(err.stack ?? err.message));
  process.exit(1);
}

function usage() {
  print(`usage: npm run oncall -- <command>
  (no command) [--alerts-file <alerts.json>] [--cluster <cluster>]   open the TUI
  setup [--proxy <host:port>]
  investigate <alert.json> | --fingerprint <fp> [--cleanup] [--cluster <cluster>] [--json]
  submit <cr.yaml> [--parent <investigator-beam> | --cluster <cluster>] [--json]
  status <request-id>                            request, plan and executor steps
  run <request-id>                               execute plan; roll back on failure
  exec|verify|rollback <request-id> [--expect <step-name>]
  teardown <request-id>

Settings: ${CONFIG_PATH}`);
}

function need(v: string | undefined, what: string): string {
  if (!v) throw new Error(`missing ${what}`);
  return v;
}

/** One line for scripts. Strings lose terminal controls, as in text output (tsh errors carry color codes). */
function printJson(value: object): void {
  // The log streamed before it may not end with a newline.
  console.log("\n" + JSON.stringify(value, (_key, item) => typeof item === "string" ? terminalText(item) : item));
}

function print(...values: unknown[]): void {
  console.log(...values.map(terminalText));
}
