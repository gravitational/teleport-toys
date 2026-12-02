#!/usr/bin/env -S npx tsx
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
import { investigate } from "./investigate";
import { approvalWarning, callOperation, executorStatus, loadState, requestStatus, runCR, submit, teardown, type Operation } from "./ops";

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
  if (cmd && !["setup", "connect", "tui", "investigate", "submit", "status", "run", "exec", "execute", "verify", "rollback", "exec-status", "teardown"].includes(cmd)) {
    usage();
    process.exit(2);
  }
  const document = loadConfig();
  let settings: Settings;
  if (cmd === "setup") {
    // Selecting a new proxy starts a fresh profile; no old role defaults carry over.
    const selected = values.proxy ?? process.env.CR_PROXY ?? process.env.TELEPORT_PROXY ?? document.active_proxy;
    const proxy = selected ? normalizeProxy(selected) : undefined;
    await interactiveSetup(proxy && proxy !== document.active_proxy ? { proxy } : resolveSettings(document, process.env, values.proxy), [], "full");
    process.exit(0);
  }
  if (cmd === "connect") {
    await interactiveSetup(resolveSettings(document, process.env, values.proxy), [], "connect");
    process.exit(0);
  }
  settings = resolveSettings(document, process.env, values.proxy);
  if (!cmd && (!process.stdin.isTTY || !process.stdout.isTTY)) {
    usage();
    process.exit(0);
  }
  if (cmd === "tui" && (!process.stdin.isTTY || !process.stdout.isTTY)) throw new Error("The TUI needs an interactive terminal");
  if ((!cmd || cmd === "tui") && !document.active_proxy) settings = await interactiveSetup(settings, [], "first");
  const required: RequiredSetting[] = [];
  if (cmd === "submit") {
    need(arg, "cr.yaml path");
    required.push("approval_role");
    if (!values.parent && !values.cluster) required.push("kube_cluster");
  } else if (cmd === "investigate") {
    const alert = JSON.parse(readFileSync(need(arg, "alert.json path"), "utf8"));
    required.push("model");
    if (!values.cluster && !alert?.labels?.cluster) required.push("kube_cluster");
  }
  const missing = missingSettings(settings, required);
  if (missing.length) {
    if (!process.stdin.isTTY || !process.stderr.isTTY) throw new Error(`Missing settings: ${missing.join(", ")}. Run npm run oncall -- setup or set the corresponding CR_* variables (${CONFIG_PATH}).`);
    settings = await interactiveSetup(settings, required);
  }
  applySettings(settings);
  switch (cmd) {
    case undefined:
    case "tui": {
      const { startTui } = await import("./tui");
      await startTui({ settings, alertsFile: values["alerts-file"], kubeCluster: values.cluster });
      break;
    }
    case "investigate": {
      const r = await investigate({ alertFile: need(arg, "alert.json path"), cleanup: values.cleanup, kubeCluster: values.cluster });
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
      const st = await submit(need(arg, "cr.yaml path"), "kube", undefined, values.parent, undefined, values.cluster);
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
      if (st) print(`--- executor ---\n${JSON.stringify(st, null, 2)}`);
      break;
    }
    case "run":
      await runCR(need(arg, "request id"), undefined, runOpts);
      break;
    case "exec":
    case "execute":
    case "verify":
    case "rollback": {
      const op: Operation = cmd === "exec" ? "execute" : (cmd as Operation);
      const r = await callOperation(need(arg, "request id"), op, undefined, runOpts);
      print(`phase: ${r.status.phase}; available: ${r.status.available.join(", ") || "none"}`);
      break;
    }
    case "exec-status": {
      const s = await executorStatus(need(arg, "request id"), undefined, runOpts);
      print(JSON.stringify(s, null, 2));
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
  const err = e as Error;
  console.error(terminalText(`error: ${err.message}`));
  if (process.env.CR_DEBUG) console.error(terminalText(err.stack ?? err.message));
  process.exit(1);
}

function usage() {
  print(`usage:
  oncall [--alerts-file <alerts.json>] [--cluster <cluster>]   open the TUI
  oncall tui [--alerts-file <alerts.json>] [--cluster <cluster>]
  oncall setup [--proxy <host:port>]
  oncall connect                                 choose a cluster and alert source
  oncall investigate <alert.json> [--cleanup] [--cluster <cluster>]
  oncall submit <cr.yaml> [--parent <investigator-beam> | --cluster <cluster>]
  oncall status <request-id>
  oncall run <request-id>                        execute plan; roll back on failure
  oncall exec|verify|rollback <request-id> [--expect <step-name>]
  oncall exec-status <request-id>
  oncall teardown <request-id>

Settings: ${CONFIG_PATH}. --proxy selects the configured proxy; one proxy is supported.`);
}

function need(v: string | undefined, what: string): string {
  if (!v) throw new Error(`missing ${what}`);
  return v;
}

function print(...values: unknown[]): void {
  console.log(...values.map(terminalText));
}
